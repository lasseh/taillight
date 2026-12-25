package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lasseh/taillight/internal/model"
)

var psq = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

const (
	// metaLimit caps the number of distinct values returned by meta queries.
	metaLimit = 10000
	// metaKnownLimit is how many of the values known longest a list shows
	// even when they are not among the most recent metaLimit.
	metaKnownLimit = metaLimit / 2
	// topSourcesLimit caps the number of top hosts/services returned in summaries.
	topSourcesLimit = 20
)

// Store provides query methods backed by a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a new Store.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Ping checks database connectivity.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// RetentionConfig specifies retention periods for each hypertable.
type RetentionConfig struct {
	SrvlogDays          int
	NetlogDays          int
	AppLogDays          int
	NotificationLogDays int
	RsyslogStatsDays    int
	MetricsDays         int
}

// ApplyRetentionPolicies updates TimescaleDB retention policies to match the given config.
func (s *Store) ApplyRetentionPolicies(ctx context.Context, cfg RetentionConfig) error {
	tables := []struct {
		name string
		days int
	}{
		{"srvlog_events", cfg.SrvlogDays},
		{"netlog_events", cfg.NetlogDays},
		{"applog_events", cfg.AppLogDays},
		{"notification_log", cfg.NotificationLogDays},
		{"rsyslog_stats", cfg.RsyslogStatsDays},
		{"taillight_metrics", cfg.MetricsDays},
	}

	for _, t := range tables {
		interval := fmt.Sprintf("%d days", t.days)
		if _, err := s.pool.Exec(ctx, "SELECT remove_retention_policy($1, if_exists => true)", t.name); err != nil {
			return fmt.Errorf("remove retention policy for %s: %w", t.name, err)
		}
		if _, err := s.pool.Exec(ctx, "SELECT add_retention_policy($1, INTERVAL '1 day' * $2, if_not_exists => true)", t.name, t.days); err != nil {
			return fmt.Errorf("add retention policy for %s (%s): %w", t.name, interval, err)
		}
	}
	return nil
}

// RefreshContinuousAggregates seeds the TimescaleDB continuous aggregates
// so that real-time aggregation has a watermark to work from. This must
// run outside a transaction (CALL cannot run inside BEGIN/COMMIT), so it
// is called at application startup rather than in a SQL migration.
func (s *Store) RefreshContinuousAggregates(ctx context.Context) error {
	for _, view := range []string{"srvlog_summary_hourly", "netlog_summary_hourly", "applog_summary_hourly"} {
		//nolint:gosec // view names are hardcoded constants, not user input.
		if _, err := s.pool.Exec(ctx,
			fmt.Sprintf("CALL refresh_continuous_aggregate('%s', NULL, now())", view),
		); err != nil {
			return fmt.Errorf("refresh %s: %w", view, err)
		}
	}
	return nil
}

// metaPruneSlack is how long past a feed's retention a meta cache value is
// kept after its last_seen_at. The triggers refresh last_seen_at at most once
// an hour (migration 000028), and retention drops events in whole one-day
// chunks, so a value's last event can be up to this much newer than the
// cutoff alone suggests.
const metaPruneSlack = "1 day 1 hour"

// PruneMetaCaches deletes the meta cache values whose last event is older
// than their feed's retention, so the filter lists stop offering values that
// can no longer have events. It returns the number of values deleted.
func (s *Store) PruneMetaCaches(ctx context.Context, cfg RetentionConfig) (int64, error) {
	caches := []struct {
		table string
		days  int
	}{
		{"srvlog_meta_cache", cfg.SrvlogDays},
		{"netlog_meta_cache", cfg.NetlogDays},
		{"applog_meta_cache", cfg.AppLogDays},
	}

	var total int64
	for _, c := range caches {
		//nolint:gosec // table names and metaPruneSlack are hardcoded constants, not user input.
		// A row with no last_seen_at was cached by the trigger that ran
		// before migration 000028; it counts as stale, and logs back in on
		// its next event.
		query := "DELETE FROM " + c.table +
			" WHERE last_seen_at IS NULL OR last_seen_at < now() - make_interval(days => $1) - INTERVAL '" + metaPruneSlack + "'"
		tag, err := s.pool.Exec(ctx, query, c.days)
		if err != nil {
			return total, fmt.Errorf("prune %s: %w", c.table, err)
		}
		total += tag.RowsAffected()
	}
	return total, nil
}

// listMetaStrings reads cached string values for a whitelisted column from a
// *_meta_cache table: the ones metaPick selects, in its order. The srvlog,
// netlog and applog meta queries were identical apart from the cache table and
// the column whitelist, so the query/scan body lives here once; callers pass
// the table and their allow-list.
func (s *Store) listMetaStrings(ctx context.Context, cacheTable, column, search string, allowed map[string]struct{}) ([]string, error) {
	if _, ok := allowed[column]; !ok {
		return nil, fmt.Errorf("disallowed meta column: %s", column)
	}
	from, order, args := metaPick(cacheTable, column, search)
	//nolint:gosec // cacheTable is a hardcoded literal from callers; from and order hold only placeholders.
	rows, err := s.pool.Query(ctx, "SELECT value FROM "+from+" ORDER BY "+order, args...)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", column, err)
	}

	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", column, err)
	}
	return values, nil
}

// metaPick returns a FROM item, aliased mc, with the cached values of column a
// list shows, the ORDER BY to show them in, and the query's arguments.
//
// Without a search it picks the metaLimit most recently seen values, and the
// metaKnownLimit values known longest, which a burst of new names cannot push
// out, and orders them by value. With one it picks at most metaLimit of the values containing search, case-insensitively. A
// value equal to search sorts first, then values equal to it ignoring case, so
// neither values that merely contain the name nor its case variants can push it
// past the cap.
func metaPick(cacheTable, column, search string) (from, order string, args []any) {
	args = []any{column, metaLimit}
	pick := "(SELECT value FROM " + cacheTable + " WHERE column_name = $1%s ORDER BY %s LIMIT %s)"
	if search != "" {
		args = append(args, "%"+escapeLike(search)+"%", search)
		order = "value = $4 DESC, lower(value) = lower($4) DESC, value"
		return fmt.Sprintf(pick, " AND value ILIKE $3", order, "$2") + " mc", order, args
	}
	args = append(args, metaKnownLimit)
	from = "(" + fmt.Sprintf(pick, "", "last_seen_at DESC NULLS LAST, value", "$2") +
		" UNION " + fmt.Sprintf(pick, "", "first_seen_at, value", "$3") + ") mc"
	return from, "value", args
}

// escapeLike escapes LIKE/ILIKE metacharacters so they are treated as literals.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// getVolume returns time-bucketed event counts of table grouped by groupCol.
// Only the model.VolumeGroupLimit groups with the most events over the range
// are broken out; the rest are summed into each bucket's Other, so the
// response size does not grow with the number of distinct groups. With
// p.TotalsOnly it skips the breakdown and returns only per-bucket totals.
func (s *Store) getVolume(ctx context.Context, table, groupCol string, p model.VolumeParams) ([]model.VolumeBucket, error) {
	if !p.Interval.IsValid() {
		return nil, fmt.Errorf("invalid volume interval: %s", p.Interval)
	}
	since := time.Now().UTC().Add(-p.RangeDur)

	query := fmt.Sprintf(
		`WITH counts AS (
		     SELECT time_bucket($1::interval, received_at) AS bucket,
		            %s AS grp, count(*) AS cnt
		     FROM %s
		     WHERE received_at >= $2
		     GROUP BY bucket, grp
		 ), top_groups AS (
		     SELECT grp FROM counts
		     GROUP BY grp
		     ORDER BY sum(cnt) DESC, grp
		     LIMIT $3
		 )
		 SELECT c.bucket, t.grp, sum(c.cnt)::bigint AS cnt
		 FROM counts c
		 LEFT JOIN top_groups t ON t.grp = c.grp
		 GROUP BY c.bucket, t.grp
		 ORDER BY c.bucket ASC`, groupCol, table)
	args := []any{p.Interval.String(), since, model.VolumeGroupLimit}
	if p.TotalsOnly {
		query = fmt.Sprintf(
			`SELECT time_bucket($1::interval, received_at) AS bucket,
			        NULL::text AS grp, count(*) AS cnt
			 FROM %s
			 WHERE received_at >= $2
			 GROUP BY bucket
			 ORDER BY bucket ASC`, table)
		args = args[:2]
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s volume query: %w", table, err)
	}
	defer rows.Close()

	type key = time.Time
	idx := make(map[key]int)
	var buckets []model.VolumeBucket

	for rows.Next() {
		var (
			bucket time.Time
			group  *string
			cnt    int64
		)
		if err := rows.Scan(&bucket, &group, &cnt); err != nil {
			return nil, fmt.Errorf("scan %s volume row: %w", table, err)
		}

		i, ok := idx[bucket]
		if !ok {
			i = len(buckets)
			idx[bucket] = i
			buckets = append(buckets, model.VolumeBucket{
				Time:   bucket,
				ByHost: make(map[string]int64),
			})
		}
		buckets[i].Total += cnt
		if p.TotalsOnly {
			continue
		}
		if group == nil {
			buckets[i].Other += cnt
		} else {
			buckets[i].ByHost[*group] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s volume rows: %w", table, err)
	}

	return buckets, nil
}

// eventCounts returns a FROM item, aliased c, with one feed's event counts for
// a period that starts at $1 and the equally long one before it, which starts
// at $2: columns bucket, cols and cnt, to be summed over bucket >= $1 or
// bucket >= $2 AND bucket < $1. The feed's *_summary_hourly view, agg, serves
// every whole hour. The hours the two periods start in are counted from the
// events table instead, with received_at as the bucket, because an hourly
// count cannot be cut at $1: comparing the hour's start with it loses up to 59
// minutes. The periods must be at least an hour long.
func eventCounts(agg, events, cols string) string {
	return fmt.Sprintf(`(
		SELECT bucket, %[3]s, cnt FROM %[1]s
		WHERE bucket > time_bucket('1 hour', $2::timestamptz)
		  AND bucket <> time_bucket('1 hour', $1::timestamptz)
		UNION ALL
		SELECT received_at, %[3]s, 1 FROM %[2]s
		WHERE received_at >= time_bucket('1 hour', $1::timestamptz)
		  AND received_at < time_bucket('1 hour', $1::timestamptz) + INTERVAL '1 hour'
		UNION ALL
		SELECT received_at, %[3]s, 1 FROM %[2]s
		WHERE received_at >= $2
		  AND received_at < time_bucket('1 hour', $2::timestamptz) + INTERVAL '1 hour'
	) c`, agg, events, cols)
}

// getSyslogSummary returns summary statistics for a syslog-plane event feed
// ("srvlog" or "netlog") over the given range. The summaries were identical
// apart from the tables, so the query/scan body lives here once (mirrors
// getVolume).
func (s *Store) getSyslogSummary(ctx context.Context, feed string, rangeDur time.Duration) (model.SyslogSummary, error) {
	since := time.Now().UTC().Add(-rangeDur)
	prevStart := since.Add(-rangeDur)
	counts := eventCounts(feed+"_summary_hourly", feed+"_events", "hostname, severity")

	// Get current totals by severity.
	query := fmt.Sprintf(
		`SELECT severity, SUM(cnt) AS cnt
		 FROM %s
		 WHERE bucket >= $1
		 GROUP BY severity
		 ORDER BY severity`, counts)

	rows, err := s.pool.Query(ctx, query, since, prevStart)
	if err != nil {
		return model.SyslogSummary{}, fmt.Errorf("%s summary query: %w", feed, err)
	}
	defer rows.Close()

	var summary model.SyslogSummary
	summary.SeverityBreakdown = make([]model.SeverityCount, 0)
	summary.TopHosts = make([]model.TopSource, 0)

	for rows.Next() {
		var sev int
		var cnt int64
		if err := rows.Scan(&sev, &cnt); err != nil {
			return model.SyslogSummary{}, fmt.Errorf("scan %s severity: %w", feed, err)
		}
		summary.Total += cnt
		if sev <= model.SeverityErr {
			summary.Errors += cnt
		}
		if sev == model.SeverityWarning {
			summary.Warnings += cnt
		}
		summary.SeverityBreakdown = append(summary.SeverityBreakdown, model.SeverityCount{
			Severity: sev,
			Label:    model.SeverityLabel(sev),
			Count:    cnt,
		})
	}
	if err := rows.Err(); err != nil {
		return model.SyslogSummary{}, fmt.Errorf("%s severity rows: %w", feed, err)
	}

	// Get previous period total for trend calculation.
	err = s.pool.QueryRow(ctx,
		fmt.Sprintf("SELECT COALESCE(SUM(cnt), 0)::bigint FROM %s WHERE bucket >= $2 AND bucket < $1", counts),
		since, prevStart).Scan(&summary.PreviousTotal)
	if err != nil {
		return model.SyslogSummary{}, fmt.Errorf("%s prev total query: %w", feed, err)
	}

	if prev := summary.PreviousTotal; prev > 0 {
		summary.Trend = float64(summary.Total-prev) / float64(prev) * 100
	}

	// Get top hosts.
	hostQuery := fmt.Sprintf(
		`SELECT hostname, SUM(cnt) AS cnt
		 FROM %s
		 WHERE bucket >= $1
		 GROUP BY hostname
		 ORDER BY cnt DESC
		 LIMIT $3`, counts)

	hostRows, err := s.pool.Query(ctx, hostQuery, since, prevStart, topSourcesLimit)
	if err != nil {
		return model.SyslogSummary{}, fmt.Errorf("%s top hosts query: %w", feed, err)
	}

	hosts, err := pgx.CollectRows(hostRows, func(row pgx.CollectableRow) (model.TopSource, error) {
		var ts model.TopSource
		err := row.Scan(&ts.Name, &ts.Count)
		return ts, err
	})
	if err != nil {
		return model.SyslogSummary{}, fmt.Errorf("scan %s host: %w", feed, err)
	}
	summary.TopHosts = append(summary.TopHosts, hosts...)

	// Calculate percentages for top hosts.
	for i := range summary.TopHosts {
		if summary.Total > 0 {
			summary.TopHosts[i].Pct = float64(summary.TopHosts[i].Count) / float64(summary.Total) * 100
		}
	}

	// Calculate percentages for severity breakdown.
	for i := range summary.SeverityBreakdown {
		if summary.Total > 0 {
			summary.SeverityBreakdown[i].Pct = float64(summary.SeverityBreakdown[i].Count) / float64(summary.Total) * 100
		}
	}

	return summary, nil
}
