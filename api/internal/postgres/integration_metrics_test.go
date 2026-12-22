package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

// TestIntegration_MetricsCounters checks that growth between two buckets is
// counted, that growth since the snapshot before the range is counted, and
// that a restart, which starts the counters over, is not a huge jump.
func TestIntegration_MetricsCounters(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "taillight_metrics")
	store := NewStore(pool)
	ctx := context.Background()

	// 100 events per second, a snapshot every 30 seconds from 90 minutes ago
	// until 10 minutes ago, with a restart half an hour ago.
	start := time.Now().UTC().Truncate(time.Minute).Add(-90 * time.Minute)
	total := int64(5_000_000)
	for i := range 160 {
		if i == 120 {
			total = 3000
		}
		if _, err := pool.Exec(ctx, `INSERT INTO taillight_metrics (collected_at, events_broadcast, db_pool_active) VALUES ($1, $2, 7)`,
			start.Add(time.Duration(i)*30*time.Second), total); err != nil {
			t.Fatal(err)
		}
		total += 3000
	}

	series, err := store.GetMetricsTimeSeries(ctx, "events_broadcast", model.Interval1Min, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) < 48 {
		t.Fatalf("got %d buckets, want about 50", len(series))
	}
	for _, p := range series[1:] { // the range can start inside the first bucket
		if p.Value != 6000 {
			t.Errorf("%s = %.0f events, want 6000", p.Time.Format("15:04"), p.Value)
		}
	}

	summary, err := store.GetMetricsSummary(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// 50 minutes of snapshots at 6000 a minute; the edge depends on the clock.
	if summary.EventsBroadcast < 294_000 || summary.EventsBroadcast > 300_000 {
		t.Errorf("events in the last hour = %d, want about 300000", summary.EventsBroadcast)
	}
	if summary.DBPoolActive != 7 {
		t.Errorf("DBPoolActive = %d, want 7", summary.DBPoolActive)
	}

	gauge, err := store.GetMetricsTimeSeries(ctx, "db_pool_active", model.Interval5Min, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(gauge) == 0 || gauge[0].Value != 7 {
		t.Errorf("gauge series = %v, want an average of 7", gauge)
	}
}

func TestIntegration_MetricsSingleSnapshot(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "taillight_metrics")
	store := NewStore(pool)
	if _, err := pool.Exec(context.Background(), `INSERT INTO taillight_metrics (events_broadcast) VALUES (5)`); err != nil {
		t.Fatal(err)
	}
	// A single snapshot has nothing to compare with.
	summary, err := store.GetMetricsSummary(context.Background(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if summary.EventsBroadcast != 0 {
		t.Errorf("EventsBroadcast = %d, want 0", summary.EventsBroadcast)
	}
}

// A steady queue must read the same whatever the bucket size, while message
// counts add up. The summary tells when rsyslog last reported.
func TestIntegration_RsyslogStatsQueueIsAGauge(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "rsyslog_stats")
	store := NewStore(pool)
	ctx := context.Background()

	empty, err := store.GetRsyslogStatsSummary(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if empty.LatestAt != nil {
		t.Errorf("latest_at without records = %v, want nil", empty.LatestAt)
	}

	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	for i := range 15 {
		if _, err := pool.Exec(ctx, `INSERT INTO rsyslog_stats (collected_at, origin, name, stats)
			VALUES ($1, 'core.queue', 'main Q', '{"msg": "{\"name\":\"main Q\",\"origin\":\"core.queue\",\"size\":100,\"enqueued\":10}"}')`,
			start.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for field, want := range map[string]float64{"size": 100, "enqueued": 150} {
		series, err := store.GetRsyslogStatsTimeSeries(ctx, field, model.Interval15Min, 6*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || series[0].Value != want {
			t.Errorf("%s over 15 minutes = %+v, want one bucket of %v", field, series, want)
		}
	}
	summary, err := store.GetRsyslogStatsSummary(ctx, 6*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if want := start.Add(14 * time.Minute); summary.LatestAt == nil || !summary.LatestAt.Equal(want) {
		t.Errorf("latest_at = %v, want %v", summary.LatestAt, want)
	}
}
