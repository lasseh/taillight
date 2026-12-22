package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

// statsHostCount is more hostnames than any stats response may break out.
const statsHostCount = model.VolumeGroupLimit + 1000

// seedManyHosts writes one srvlog row for each of statsHostCount hostnames
// (cap-0000 ...), an extra error row for cap-0000..cap-0009, and netlog rows
// for cap-0000 (both feeds) and net-only (netlog only). It returns the number
// of rows written.
func seedManyHosts(t *testing.T, store *Store) int {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Add(-10 * time.Minute)
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO srvlog_events (received_at, reported_at, hostname, fromhost_ip, severity, facility, message)
		 SELECT $1, $1, format('cap-%s', lpad(i::text, 4, '0')), '10.0.0.2'::inet, 6, 1, 'seeded'
		 FROM generate_series(0, $2 - 1) AS i`, at, statsHostCount); err != nil {
		t.Fatalf("seed hosts: %v", err)
	}
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO srvlog_events (received_at, reported_at, hostname, fromhost_ip, severity, facility, message)
		 SELECT $1, $1, format('cap-%s', lpad(i::text, 4, '0')), '10.0.0.2'::inet, 3, 1, 'seeded error'
		 FROM generate_series(0, 9) AS i`, at); err != nil {
		t.Fatalf("seed errors: %v", err)
	}
	for _, host := range []string{"cap-0000", "net-only"} {
		insertNetlogEvent(t, store.pool, at, host, "", 6, "seeded")
	}
	return statsHostCount + 10 + 2
}

// TestIntegration_VolumeCapsHostGroups seeds more hostnames than the group
// cap and checks the volume response breaks out at most the cap, with the
// rest counted in other and no event lost.
func TestIntegration_VolumeCapsHostGroups(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "srvlog_events", "netlog_events")
	store := NewStore(pool)
	ctx := context.Background()
	rows := seedManyHosts(t, store)
	srvlogRows := int64(rows - 2)

	p := model.VolumeParams{Interval: model.Interval1Hour, RangeDur: 24 * time.Hour}
	buckets, err := store.GetVolume(ctx, p)
	if err != nil {
		t.Fatalf("GetVolume: %v", err)
	}
	groups := map[string]bool{}
	var total, other, broken int64
	for _, b := range buckets {
		var sum int64
		for host, n := range b.ByHost {
			groups[host] = true
			sum += n
		}
		if b.Total != sum+b.Other {
			t.Errorf("bucket %s: total %d != by_host %d + other %d", b.Time, b.Total, sum, b.Other)
		}
		total += b.Total
		other += b.Other
		broken += sum
	}
	if len(groups) == 0 || len(groups) > model.VolumeGroupLimit {
		t.Errorf("by_host holds %d distinct hosts, want 1..%d", len(groups), model.VolumeGroupLimit)
	}
	if total != srvlogRows {
		t.Errorf("total = %d, want every seeded srvlog row (%d)", total, srvlogRows)
	}
	if other == 0 || other != total-broken {
		t.Errorf("other = %d, want total %d - by_host %d > 0", other, total, broken)
	}
	// The ten hosts with an extra error row have the most events.
	for _, b := range buckets {
		if _, ok := b.ByHost["cap-0009"]; !ok && len(b.ByHost) > 0 {
			t.Errorf("bucket %s: top host cap-0009 missing from by_host", b.Time)
		}
	}

	p.TotalsOnly = true
	totals, err := store.GetVolume(ctx, p)
	if err != nil {
		t.Fatalf("GetVolume totals_only: %v", err)
	}
	var totalsSum int64
	for _, b := range totals {
		if len(b.ByHost) != 0 || b.Other != 0 {
			t.Errorf("totals_only bucket %s has by_host %d keys, other %d; want neither", b.Time, len(b.ByHost), b.Other)
		}
		totalsSum += b.Total
	}
	if totalsSum != srvlogRows {
		t.Errorf("totals_only total = %d, want %d", totalsSum, srvlogRows)
	}
}

// TestIntegration_SummariesCountTheWholeRange puts events a minute inside and
// a minute outside each edge of the current and the previous period, and
// checks that the summaries and the hosts list count to the minute, whatever
// the time of the hour is.
func TestIntegration_SummariesCountTheWholeRange(t *testing.T) {
	pool := testPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	for _, rangeDur := range []time.Duration{time.Hour, 24 * time.Hour} {
		t.Run(rangeDur.String(), func(t *testing.T) {
			tables := []string{"srvlog_events", "netlog_events", "applog_events"}
			truncate(t, pool, tables...)
			t.Cleanup(func() { truncate(t, pool, tables...) })
			now := time.Now().UTC()
			for _, age := range []time.Duration{
				time.Minute, rangeDur - time.Minute, // current period
				rangeDur + time.Minute, 2*rangeDur - time.Minute, // previous period
				2*rangeDur + time.Minute, // before both
			} {
				at := now.Add(-age)
				insertSrvlogEvent(t, pool, at, "edge-1", "", 3, "tick")
				insertNetlogEvent(t, pool, at, "edge-1", "", 6, "tick")
				insertAppLogEvent(t, pool, at, "api", "", "edge-1", "INFO", "tick", "")
			}
			check := func(name string, total int64, trend float64, want int64) {
				if total != want || trend != 0 {
					t.Errorf("%s = %d events, trend %+.0f%%; want %d and 0%%", name, total, trend, want)
				}
			}
			for name, get := range map[string]func(context.Context, time.Duration) (model.SyslogSummary, error){
				"srvlog": store.GetSrvlogSummary, "netlog": store.GetNetlogSummary,
			} {
				s, err := get(ctx, rangeDur)
				if err != nil {
					t.Fatalf("%s summary: %v", name, err)
				}
				check(name+" summary", s.Total, s.Trend, 2)
				if len(s.TopHosts) != 1 || s.TopHosts[0].Count != 2 {
					t.Errorf("%s top hosts = %+v, want edge-1 with 2", name, s.TopHosts)
				}
			}
			a, err := store.GetAppLogSummary(ctx, rangeDur)
			if err != nil {
				t.Fatalf("applog summary: %v", err)
			}
			check("applog summary", a.Total, a.Trend, 2)
			if len(a.TopServices) != 1 || a.TopServices[0].Count != 2 {
				t.Errorf("top services = %+v, want api with 2", a.TopServices)
			}

			page, err := store.ListHosts(ctx, model.HostQuery{RangeDur: rangeDur, Sort: "hostname", Limit: 10})
			if err != nil {
				t.Fatalf("ListHosts: %v", err)
			}
			if len(page.Hosts) != 1 {
				t.Fatalf("hosts = %+v, want edge-1 only", page.Hosts)
			}
			h := page.Hosts[0]
			check("host", h.TotalCount, h.Trend, 4)
			if h.ErrorCount != 2 || len(h.SeverityBreakdown) != 2 || h.SeverityBreakdown[0].Count != 2 {
				t.Errorf("host errors = %d, breakdown %+v; want 2 errors", h.ErrorCount, h.SeverityBreakdown)
			}
		})
	}
}

// TestIntegration_ListHostsPaginatesAndFilters seeds more hostnames than one
// page and checks the hosts index pages, counts, searches, filters and sorts
// in SQL.
func TestIntegration_ListHostsPaginatesAndFilters(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "srvlog_events", "netlog_events")
	store := NewStore(pool)
	ctx := context.Background()
	seedManyHosts(t, store)
	allHosts := statsHostCount + 1 // plus net-only

	base := model.HostQuery{RangeDur: 24 * time.Hour, Sort: "errors", Limit: model.HostsDefaultLimit}
	list := func(t *testing.T, mod func(*model.HostQuery)) model.HostPage {
		t.Helper()
		q := base
		mod(&q)
		page, err := store.ListHosts(ctx, q)
		if err != nil {
			t.Fatalf("ListHosts(%+v): %v", q, err)
		}
		return page
	}

	t.Run("first page is one page of all hosts", func(t *testing.T) {
		page := list(t, func(*model.HostQuery) {})
		if len(page.Hosts) != model.HostsDefaultLimit || page.Total != allHosts {
			t.Fatalf("got %d hosts, total %d; want %d, total %d", len(page.Hosts), page.Total, model.HostsDefaultLimit, allHosts)
		}
		// Sorted by errors: the ten hosts with an error row come first.
		for i, h := range page.Hosts[:10] {
			if h.ErrorCount != 1 || h.Status != model.HostStatusCritical {
				t.Errorf("host %d %s: errors %d status %s, want 1 critical", i, h.Hostname, h.ErrorCount, h.Status)
			}
		}
		h := page.Hosts[0]
		if h.Hostname != "cap-0000" || h.Feed != "both" || h.TotalCount != 3 || h.LastSeenAt == nil ||
			len(h.SeverityBreakdown) != 2 || len(h.HourlyBuckets) == 0 {
			t.Errorf("first host = %+v, want cap-0000 on both feeds with 3 events and details", h)
		}
	})

	t.Run("pages do not overlap and the last page is short", func(t *testing.T) {
		seen := map[string]bool{}
		for offset := 0; offset < allHosts; offset += model.HostsMaxLimit {
			page := list(t, func(q *model.HostQuery) { q.Sort = "hostname"; q.Limit = model.HostsMaxLimit; q.Offset = offset })
			for _, h := range page.Hosts {
				if seen[h.Hostname] {
					t.Fatalf("host %s returned on two pages", h.Hostname)
				}
				seen[h.Hostname] = true
			}
		}
		if len(seen) != allHosts {
			t.Errorf("paged through %d hosts, want %d", len(seen), allHosts)
		}
	})

	t.Run("offset past the end keeps the total", func(t *testing.T) {
		page := list(t, func(q *model.HostQuery) { q.Offset = allHosts })
		if len(page.Hosts) != 0 || page.Total != allHosts {
			t.Errorf("got %d hosts, total %d; want 0, total %d", len(page.Hosts), page.Total, allHosts)
		}
	})

	filters := []struct {
		name  string
		mod   func(*model.HostQuery)
		total int
		first string
	}{
		{"search is a case-insensitive substring", func(q *model.HostQuery) { q.Search = "CAP-001"; q.Sort = "hostname" }, 10, "cap-0010"},
		{"search treats LIKE metacharacters literally", func(q *model.HostQuery) { q.Search = "cap_" }, 0, ""},
		{"status filter", func(q *model.HostQuery) { q.Status = model.HostStatusCritical; q.Sort = "hostname" }, 10, "cap-0000"},
		{"feed both", func(q *model.HostQuery) { q.Feed = "both" }, 1, "cap-0000"},
		{"feed netlog", func(q *model.HostQuery) { q.Feed = "netlog" }, 1, "net-only"},
		{"sort by total", func(q *model.HostQuery) { q.Sort = "total" }, allHosts, "cap-0000"},
		// Every host was last seen at the same instant and has no previous
		// period, so these tie and fall back to hostname.
		{"sort by last seen", func(q *model.HostQuery) { q.Sort = "last_seen" }, allHosts, "cap-0000"},
		{"sort by trend", func(q *model.HostQuery) { q.Sort = "trend" }, allHosts, "cap-0000"},
	}
	for _, tt := range filters {
		t.Run(tt.name, func(t *testing.T) {
			page := list(t, tt.mod)
			if page.Total != tt.total {
				t.Fatalf("total = %d, want %d", page.Total, tt.total)
			}
			if tt.first != "" && (len(page.Hosts) == 0 || page.Hosts[0].Hostname != tt.first) {
				t.Errorf("first host = %v, want %s", page.Hosts, tt.first)
			}
		})
	}
}

// The severity of a top message is that of the newest event in the group, not
// of any event in it.
func TestIntegration_DeviceTopMessages(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "srvlog_events", "netlog_events", "applog_events")
	store := NewStore(pool)
	ctx := context.Background()

	at := time.Now().UTC().Add(-time.Hour)
	for i, sev := range []int{2, 6, 4} {
		at, msg := at.Add(time.Duration(i)*time.Minute), fmt.Sprintf("link %d down", i)
		insertSrvlogEvent(t, pool, at, "h", "", sev, msg)
		insertNetlogEvent(t, pool, at, "h", "", sev, msg)
		insertAppLogEvent(t, pool, at, "svc", "", "h", []string{"FATAL", "INFO", "WARN"}[i], msg, "")
	}

	srvlog, err := store.GetSrvlogDeviceSummary(ctx, "h")
	if err != nil {
		t.Fatal(err)
	}
	netlog, err := store.GetNetlogDeviceSummary(ctx, "h")
	if err != nil {
		t.Fatal(err)
	}
	for feed, top := range map[string][]model.TopMessage{"srvlog": srvlog.TopMessages, "netlog": netlog.TopMessages} {
		if len(top) != 1 || top[0].Count != 3 || top[0].Severity != 4 {
			t.Errorf("%s top messages = %+v, want one group of 3 with severity 4", feed, top)
		}
	}
	applog, err := store.GetAppLogDeviceSummary(ctx, "h")
	if err != nil {
		t.Fatal(err)
	}
	if top := applog.TopMessages; len(top) != 1 || top[0].Count != 3 || top[0].Level != "WARN" {
		t.Errorf("applog top messages = %+v, want one group of 3 with level WARN", top)
	}

	unknown, err := store.GetSrvlogDeviceSummary(ctx, "no-such-host")
	if err != nil {
		t.Fatal(err)
	}
	if unknown.FromhostIP != "" {
		t.Errorf("address of an unknown host = %q, want none", unknown.FromhostIP)
	}
}
