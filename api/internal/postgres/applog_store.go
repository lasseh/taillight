package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/lasseh/taillight/internal/model"
)

// appLogColumns is the SELECT list for all applog reads. source_ip is cast to
// text so it scans cleanly into *string (mirrors sessions.ip_address handling
// in auth_store.go).
var appLogColumns = []string{
	"id", "received_at", "timestamp", "level", "service",
	"component", "host", "msg", "source", "attrs",
	"source_ip::text", "api_key_id",
}

// allowedAppLogMetaColumns is a whitelist of columns that can be used in log meta queries.
var allowedAppLogMetaColumns = map[string]struct{}{
	"service":   {},
	"component": {},
	"host":      {},
}

const insertAppLogSQL = `INSERT INTO applog_events
		(timestamp, level, service, component, host, msg, source, attrs, source_ip, api_key_id)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::inet, $10)
	RETURNING id, received_at, timestamp, level, service, component, host, msg, source, attrs,
	          source_ip::text, api_key_id`

func insertAppLogArgs(e model.AppLogEvent) []any {
	return []any{
		e.Timestamp, e.Level, e.Service, e.Component, e.Host, e.Msg, e.Source, []byte(e.Attrs),
		e.SourceIP, e.APIKeyID,
	}
}

// InsertLogBatch inserts a batch of log events using pgx Batch API for efficiency.
// Returns the inserted events with populated ID and ReceivedAt. When Postgres
// refuses the content of an entry, only that entry is left out of the result.
func (s *Store) InsertLogBatch(ctx context.Context, events []model.AppLogEvent) ([]model.AppLogEvent, error) {
	if len(events) == 0 {
		return nil, nil
	}
	inserted, err := s.insertLogBatch(ctx, events)
	if isDataException(err) {
		// The batch is one implicit transaction, so nothing was stored.
		return s.insertLogsSingly(ctx, events)
	}
	return inserted, err
}

func (s *Store) insertLogBatch(ctx context.Context, events []model.AppLogEvent) ([]model.AppLogEvent, error) {
	batch := &pgx.Batch{}
	for _, e := range events {
		batch.Queue(insertAppLogSQL, insertAppLogArgs(e)...)
	}

	results := s.pool.SendBatch(ctx, batch)

	inserted := make([]model.AppLogEvent, 0, len(events))
	for range events {
		var e model.AppLogEvent
		if err := scanAppLog(results.QueryRow(), &e); err != nil {
			results.Close() //nolint:errcheck // error-path cleanup; scan error already returned.
			return nil, fmt.Errorf("insert log event: %w", err)
		}
		inserted = append(inserted, e)
	}

	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("close batch results: %w", err)
	}

	return inserted, nil
}

// insertLogsSingly inserts events one at a time and skips those whose content
// Postgres refuses. Any other error ends the pass.
func (s *Store) insertLogsSingly(ctx context.Context, events []model.AppLogEvent) ([]model.AppLogEvent, error) {
	inserted := make([]model.AppLogEvent, 0, len(events))
	for i := range events {
		var e model.AppLogEvent
		err := scanAppLog(s.pool.QueryRow(ctx, insertAppLogSQL, insertAppLogArgs(events[i])...), &e)
		if isDataException(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("insert log event: %w", err)
		}
		inserted = append(inserted, e)
	}
	return inserted, nil
}

// isDataException reports whether Postgres refused a value (SQLSTATE class 22).
func isDataException(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "22")
}

// GetAppLog returns a single log event by ID.
func (s *Store) GetAppLog(ctx context.Context, id int64) (model.AppLogEvent, error) {
	query, args, err := psq.
		Select(appLogColumns...).
		From("applog_events").
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return model.AppLogEvent{}, fmt.Errorf("build query: %w", err)
	}

	var e model.AppLogEvent
	err = scanAppLog(s.pool.QueryRow(ctx, query, args...), &e)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.AppLogEvent{}, err
	}
	if err != nil {
		return model.AppLogEvent{}, fmt.Errorf("get log event %d: %w", id, err)
	}
	return e, nil
}

// ListAppLogs returns log events matching the filter with cursor-based pagination.
func (s *Store) ListAppLogs(ctx context.Context, f model.AppLogFilter, cursor *model.Cursor, limit int) ([]model.AppLogEvent, *model.Cursor, error) {
	qb := psq.Select(appLogColumns...).From("applog_events")
	qb = applyAppLogFilter(qb, f)

	if cursor != nil {
		qb = qb.Where("(received_at, id) < (?, ?)", cursor.ReceivedAt, cursor.ID)
	}

	qb = qb.OrderBy("received_at DESC", "id DESC").Limit(uint64(limit + 1))

	query, args, err := qb.ToSql()
	if err != nil {
		return nil, nil, fmt.Errorf("build query: %w", err)
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list log events: %w", err)
	}

	events, err := collectAppLogs(rows)
	if err != nil {
		return nil, nil, err
	}

	var nextCursor *model.Cursor
	if limit > 0 && len(events) > limit {
		// Cursor is the LAST RETURNED row; the next page queries strictly before
		// it. events[limit] is the peek row used only to detect a next page —
		// using it as the cursor would exclude it from the next query without
		// ever returning it, dropping one event per page boundary.
		last := events[limit-1]
		nextCursor = &model.Cursor{
			ReceivedAt: last.ReceivedAt,
			ID:         last.ID,
		}
		events = events[:limit]
	}

	return events, nextCursor, nil
}

// ListAppLogsSince returns log events with id > sinceID matching the filter,
// ordered chronologically (ASC). Used for SSE Last-Event-ID reconnect backfill.
func (s *Store) ListAppLogsSince(ctx context.Context, f model.AppLogFilter, sinceID int64, limit int) ([]model.AppLogEvent, error) {
	qb := psq.Select(appLogColumns...).From("applog_events")
	qb = applyAppLogFilter(qb, f)
	qb = qb.Where(sq.Gt{"id": sinceID})
	qb = qb.OrderBy("id ASC").Limit(uint64(limit))

	query, args, err := qb.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build query: %w", err)
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list log events since %d: %w", sinceID, err)
	}

	return collectAppLogs(rows)
}

// ListServices returns distinct service names ordered alphabetically,
// narrowed to those containing search when it is not empty.
func (s *Store) ListServices(ctx context.Context, search string) ([]string, error) {
	return s.listAppLogDistinctStrings(ctx, "service", search)
}

// ListComponents returns distinct component names ordered alphabetically,
// narrowed to those containing search when it is not empty.
func (s *Store) ListComponents(ctx context.Context, search string) ([]string, error) {
	return s.listAppLogDistinctStrings(ctx, "component", search)
}

// ListAppLogHosts returns distinct host names ordered alphabetically, narrowed
// to those containing search when it is not empty.
func (s *Store) ListAppLogHosts(ctx context.Context, search string) ([]string, error) {
	return s.listAppLogDistinctStrings(ctx, "host", search)
}

func (s *Store) listAppLogDistinctStrings(ctx context.Context, column, search string) ([]string, error) {
	return s.listMetaStrings(ctx, "applog_meta_cache", column, search, allowedAppLogMetaColumns)
}

// GetAppLogVolume returns time-bucketed event counts grouped by service.
func (s *Store) GetAppLogVolume(ctx context.Context, p model.VolumeParams) ([]model.VolumeBucket, error) {
	return s.getVolume(ctx, "applog_events", "service", p)
}

// GetAppLogSeverityVolume returns time-bucketed event counts grouped by applog level.
func (s *Store) GetAppLogSeverityVolume(ctx context.Context, interval model.VolumeInterval, rangeDur time.Duration) ([]model.SeverityVolumeBucket, error) {
	if !interval.IsValid() {
		return nil, fmt.Errorf("invalid volume interval: %s", interval)
	}
	since := time.Now().UTC().Add(-rangeDur)

	query := `SELECT time_bucket($1::interval, received_at) AS bucket,
	                 level, count(*) AS cnt
	          FROM applog_events
	          WHERE received_at >= $2
	          GROUP BY bucket, level
	          ORDER BY bucket ASC`

	rows, err := s.pool.Query(ctx, query, interval.String(), since)
	if err != nil {
		return nil, fmt.Errorf("applog severity volume query: %w", err)
	}
	defer rows.Close()

	type key = time.Time
	idx := make(map[key]int)
	var buckets []model.SeverityVolumeBucket

	for rows.Next() {
		var (
			bucket time.Time
			level  string
			cnt    int64
		)
		if err := rows.Scan(&bucket, &level, &cnt); err != nil {
			return nil, fmt.Errorf("scan applog severity volume row: %w", err)
		}

		i, ok := idx[bucket]
		if !ok {
			i = len(buckets)
			idx[bucket] = i
			buckets = append(buckets, model.SeverityVolumeBucket{
				Time:       bucket,
				BySeverity: make(map[string]int64),
			})
		}
		buckets[i].Total += cnt
		buckets[i].BySeverity[strings.ToUpper(level)] = cnt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("applog severity volume rows: %w", err)
	}

	return buckets, nil
}

// GetAppLogSummary returns summary statistics for the given range.
// Uses applog_summary_hourly for whole hours (see eventCounts).
func (s *Store) GetAppLogSummary(ctx context.Context, rangeDur time.Duration) (model.AppLogSummary, error) {
	since := time.Now().UTC().Add(-rangeDur)
	prevStart := since.Add(-rangeDur)
	counts := eventCounts("applog_summary_hourly", "applog_events", "service, level")

	// Get current totals by level.
	query := `SELECT level, SUM(cnt) AS cnt
	          FROM ` + counts + `
	          WHERE bucket >= $1
	          GROUP BY level
	          ORDER BY level`

	rows, err := s.pool.Query(ctx, query, since, prevStart)
	if err != nil {
		return model.AppLogSummary{}, fmt.Errorf("applog summary query: %w", err)
	}
	defer rows.Close()

	var summary model.AppLogSummary
	summary.LevelBreakdown = make([]model.LevelCount, 0)
	summary.TopServices = make([]model.TopSource, 0)

	for rows.Next() {
		var level string
		var cnt int64
		if err := rows.Scan(&level, &cnt); err != nil {
			return model.AppLogSummary{}, fmt.Errorf("scan level: %w", err)
		}
		summary.Total += cnt
		switch canon, _ := model.NormalizeLevel(level); canon {
		case appLevelError, appLevelFatal:
			summary.Errors += cnt
		case appLevelWarn:
			summary.Warnings += cnt
		}
		summary.LevelBreakdown = append(summary.LevelBreakdown, model.LevelCount{
			Level: level,
			Count: cnt,
		})
	}
	if err := rows.Err(); err != nil {
		return model.AppLogSummary{}, fmt.Errorf("level rows: %w", err)
	}

	// Get previous period total for trend calculation.
	var prevTotal int64
	err = s.pool.QueryRow(ctx,
		`SELECT COALESCE(SUM(cnt), 0)::bigint FROM `+counts+` WHERE bucket >= $2 AND bucket < $1`,
		since, prevStart).Scan(&prevTotal)
	if err != nil {
		return model.AppLogSummary{}, fmt.Errorf("prev total query: %w", err)
	}

	if prevTotal > 0 {
		summary.Trend = float64(summary.Total-prevTotal) / float64(prevTotal) * 100
	}

	// Get top services.
	svcQuery := `SELECT service, SUM(cnt) AS cnt
	             FROM ` + counts + `
	             WHERE bucket >= $1
	             GROUP BY service
	             ORDER BY cnt DESC
	             LIMIT $3`

	svcRows, err := s.pool.Query(ctx, svcQuery, since, prevStart, topSourcesLimit)
	if err != nil {
		return model.AppLogSummary{}, fmt.Errorf("top services query: %w", err)
	}

	services, err := pgx.CollectRows(svcRows, func(row pgx.CollectableRow) (model.TopSource, error) {
		var ts model.TopSource
		err := row.Scan(&ts.Name, &ts.Count)
		return ts, err
	})
	if err != nil {
		return model.AppLogSummary{}, fmt.Errorf("scan service: %w", err)
	}
	summary.TopServices = append(summary.TopServices, services...)

	// Calculate percentages for top services.
	for i := range summary.TopServices {
		if summary.Total > 0 {
			summary.TopServices[i].Pct = float64(summary.TopServices[i].Count) / float64(summary.Total) * 100
		}
	}

	// Calculate percentages for level breakdown.
	for i := range summary.LevelBreakdown {
		if summary.Total > 0 {
			summary.LevelBreakdown[i].Pct = float64(summary.LevelBreakdown[i].Count) / float64(summary.Total) * 100
		}
	}

	return summary, nil
}

func applyAppLogFilter(qb sq.SelectBuilder, f model.AppLogFilter) sq.SelectBuilder {
	if f.Service != "" {
		qb = qb.Where(sq.Eq{"service": f.Service})
	}
	if f.Component != "" {
		qb = qb.Where(sq.Eq{"component": f.Component})
	}
	if f.Host != "" {
		if strings.Contains(f.Host, "*") {
			pattern := strings.ReplaceAll(escapeLike(f.Host), "*", "%")
			qb = qb.Where("host ILIKE ?", pattern)
		} else {
			qb = qb.Where(sq.Eq{"host": f.Host})
		}
	}
	if f.LevelExact != "" {
		qb = qb.Where(sq.Eq{"level": f.LevelExact})
	}
	if f.Level != "" {
		// Level filter means "at or above this level".
		rank := model.AppLogLevelRank(f.Level)
		levels := appLogLevelsAtOrAbove(rank)
		if len(levels) > 0 {
			qb = qb.Where(sq.Eq{"level": levels})
		}
	}
	if f.Search != "" {
		// The same meaning as AppLogFilter.Matches and the browser's filter.
		pattern := "%" + escapeLike(f.Search) + "%"
		qb = qb.Where("(msg ILIKE ? OR attrs::text ILIKE ?)", pattern, pattern)
	}
	if f.From != nil {
		qb = qb.Where(sq.GtOrEq{"received_at": *f.From})
	}
	if f.To != nil {
		qb = qb.Where(sq.LtOrEq{"received_at": *f.To})
	}
	return qb
}

// appLogLevelsAtOrAbove returns all level strings with rank >= minRank.
func appLogLevelsAtOrAbove(minRank int) []string {
	var levels []string
	for level, rank := range model.ValidAppLogLevels {
		if rank >= minRank {
			levels = append(levels, level)
		}
	}
	return levels
}

func collectAppLogs(rows pgx.Rows) ([]model.AppLogEvent, error) {
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.AppLogEvent, error) {
		var e model.AppLogEvent
		err := scanAppLog(row, &e)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan log event: %w", err)
	}
	return events, nil
}

func scanAppLog(row pgx.Row, e *model.AppLogEvent) error {
	var attrs []byte
	err := row.Scan(
		&e.ID, &e.ReceivedAt, &e.Timestamp, &e.Level, &e.Service,
		&e.Component, &e.Host, &e.Msg, &e.Source, &attrs,
		&e.SourceIP, &e.APIKeyID,
	)
	if err != nil {
		return err
	}
	if attrs != nil {
		e.Attrs = json.RawMessage(attrs)
	}
	return nil
}

// GetAppLogDeviceSummary returns aggregated applog information for the given host.
// It fetches last-seen time, level breakdown (7d), top normalized messages (7d),
// and recent error/fatal logs using a single pgx.Batch round-trip.
func (s *Store) GetAppLogDeviceSummary(ctx context.Context, host string) (model.AppLogDeviceSummary, error) {
	summary := model.AppLogDeviceSummary{
		Host:           host,
		LevelBreakdown: make([]model.LevelCount, 0),
		TopMessages:    make([]model.AppLogTopMessage, 0),
		ErrorLogs:      make([]model.AppLogEvent, 0),
		Activity:       make([]model.ActivityBucket, 0),
	}

	since := time.Now().UTC().Add(-7 * 24 * time.Hour)

	// Build error logs query via squirrel for column list consistency.
	errQuery, errArgs, err := psq.
		Select(appLogColumns...).
		From("applog_events").
		Where(sq.Eq{"host": host}).
		Where(sq.GtOrEq{"received_at": since}).
		Where(sq.Eq{"level": []string{"ERROR", "FATAL"}}).
		OrderBy("received_at DESC", "id DESC").
		Limit(50).
		ToSql()
	if err != nil {
		return summary, fmt.Errorf("build error logs query: %w", err)
	}

	// Send all 4 queries in a single round-trip.
	batch := &pgx.Batch{}

	// Q1: last seen (most recent event for this host).
	// Use received_at (not timestamp) so the idx_applog_host_received index
	// can serve this as an index-only scan.
	batch.Queue(
		"SELECT MAX(received_at) FROM applog_events WHERE host = $1",
		host,
	)

	// Q2: level breakdown (7 days).
	batch.Queue(
		`SELECT level, count(*) AS cnt
		 FROM applog_events
		 WHERE host = $1 AND received_at >= $2
		 GROUP BY level
		 ORDER BY level`,
		host, since,
	)

	// Q3: top normalized messages (24h).
	// Uses the pre-computed msg_pattern column (populated by trigger on INSERT)
	// so no regex runs at query time. Rows with empty msg_pattern (pre-migration
	// data) are excluded — fully populated within 24h of deploying migration 000012.
	// CTE aggregates per pattern, then joins back to get level from the
	// actual latest event (max id) — avoids max-severity / max-id mismatch.
	msgSince := time.Now().UTC().Add(-24 * time.Hour)
	batch.Queue(
		`WITH agg AS (
		     SELECT msg_pattern AS pattern,
		         min(msg) AS sample,
		         count(*) AS cnt,
		         max(id) AS latest_id,
		         max(received_at) AS latest_at
		     FROM applog_events
		     WHERE host = $1 AND received_at >= $2 AND msg_pattern != ''
		     GROUP BY msg_pattern
		     ORDER BY cnt DESC, msg_pattern
		     LIMIT 10
		 )
		 SELECT a.pattern, a.sample, a.cnt, a.latest_id, a.latest_at, e.level
		 FROM agg a
		 JOIN applog_events e ON e.id = a.latest_id`,
		host, msgSince,
	)

	// Q4: recent error logs.
	batch.Queue(errQuery, errArgs...)

	// Q5: log activity time series (24h, 15-minute buckets). Powers the activity
	// chart in the device detail Level Breakdown box. time_bucket only emits
	// buckets that have rows, so sparse hosts render gaps (matches /volume).
	batch.Queue(
		`SELECT time_bucket('15 minutes', received_at) AS bucket, count(*) AS cnt
		 FROM applog_events
		 WHERE host = $1 AND received_at >= $2
		 GROUP BY bucket
		 ORDER BY bucket ASC`,
		host, msgSince,
	)

	results := s.pool.SendBatch(ctx, batch)
	defer results.Close() //nolint:errcheck // best-effort close

	// R1: last seen.
	var lastSeen *time.Time
	if err := results.QueryRow().Scan(&lastSeen); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return summary, fmt.Errorf("applog device last seen: %w", err)
	}
	summary.LastSeenAt = lastSeen

	// R2: level breakdown.
	levelRows, err := results.Query()
	if err != nil {
		return summary, fmt.Errorf("applog device level breakdown: %w", err)
	}

	var total int64
	for levelRows.Next() {
		var level string
		var cnt int64
		if err := levelRows.Scan(&level, &cnt); err != nil {
			return summary, fmt.Errorf("scan level: %w", err)
		}
		total += cnt
		switch canon, _ := model.NormalizeLevel(level); canon {
		case appLevelError, appLevelFatal:
			summary.ErrorCount += cnt
		}
		summary.LevelBreakdown = append(summary.LevelBreakdown, model.LevelCount{
			Level: level,
			Count: cnt,
		})
	}
	levelRows.Close()
	if err := levelRows.Err(); err != nil {
		return summary, fmt.Errorf("applog device level rows: %w", err)
	}

	summary.TotalCount = total
	for i := range summary.LevelBreakdown {
		if total > 0 {
			summary.LevelBreakdown[i].Pct = float64(summary.LevelBreakdown[i].Count) / float64(total) * 100
		}
	}

	// R3: top messages.
	msgRows, err := results.Query()
	if err != nil {
		return summary, fmt.Errorf("applog device top messages: %w", err)
	}

	messages, err := pgx.CollectRows(msgRows, func(row pgx.CollectableRow) (model.AppLogTopMessage, error) {
		var tm model.AppLogTopMessage
		err := row.Scan(&tm.Pattern, &tm.Sample, &tm.Count, &tm.LatestID, &tm.LatestAt, &tm.Level)
		return tm, err
	})
	if err != nil {
		return summary, fmt.Errorf("scan top message: %w", err)
	}
	summary.TopMessages = append(summary.TopMessages, messages...)

	// R4: error logs.
	errRows, err := results.Query()
	if err != nil {
		return summary, fmt.Errorf("applog device error logs: %w", err)
	}

	errEvents, err := collectAppLogs(errRows)
	if err != nil {
		return summary, fmt.Errorf("collect error logs: %w", err)
	}
	if errEvents != nil {
		summary.ErrorLogs = errEvents
	}

	// R5: log activity time series.
	actRows, err := results.Query()
	if err != nil {
		return summary, fmt.Errorf("applog device activity: %w", err)
	}

	activity, err := pgx.CollectRows(actRows, func(row pgx.CollectableRow) (model.ActivityBucket, error) {
		var ab model.ActivityBucket
		err := row.Scan(&ab.Time, &ab.Count)
		return ab, err
	})
	if err != nil {
		return summary, fmt.Errorf("scan applog activity bucket: %w", err)
	}
	summary.Activity = append(summary.Activity, activity...)

	return summary, nil
}
