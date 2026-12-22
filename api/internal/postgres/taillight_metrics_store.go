package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lasseh/taillight/internal/model"
)

// allowedMetricsFields is a whitelist of columns that can be queried for time series.
var allowedMetricsFields = map[string]struct{}{
	"sse_clients_srvlog":      {},
	"sse_clients_netlog":      {},
	"sse_clients_applog":      {},
	"db_pool_active":          {},
	"db_pool_idle":            {},
	"db_pool_total":           {},
	"events_broadcast":        {},
	"events_dropped":          {},
	"netlog_events_broadcast": {},
	"netlog_events_dropped":   {},
	"applog_events_broadcast": {},
	"applog_events_dropped":   {},
	"applog_ingest_total":     {},
	"applog_ingest_errors":    {},
	"listener_reconnects":     {},
}

// counterMetricsFields are cumulative counters, summed with counterDelta.
var counterMetricsFields = map[string]struct{}{
	"events_broadcast":        {},
	"events_dropped":          {},
	"netlog_events_broadcast": {},
	"netlog_events_dropped":   {},
	"applog_events_broadcast": {},
	"applog_events_dropped":   {},
	"applog_ingest_total":     {},
	"applog_ingest_errors":    {},
	"listener_reconnects":     {},
}

// counterDelta is what a cumulative counter grew by since the snapshot before.
// A lower value means the process restarted and counted from zero.
func counterDelta(field string) string {
	return fmt.Sprintf("CASE WHEN %[1]s < lag(%[1]s) OVER w THEN %[1]s ELSE %[1]s - lag(%[1]s) OVER w END AS %[1]s", field)
}

// metricsFrom reads the snapshots since the parameter, plus the one before it,
// which the first delta needs.
func metricsFrom(param string) string {
	return fmt.Sprintf(`FROM taillight_metrics
	WHERE collected_at >= COALESCE((SELECT max(collected_at) FROM taillight_metrics WHERE collected_at < %[1]s), %[1]s)
	WINDOW w AS (ORDER BY collected_at)`, param)
}

// InsertMetricsSnapshot writes a single metrics snapshot to the hypertable.
func (s *Store) InsertMetricsSnapshot(ctx context.Context, snap model.MetricsSnapshot) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO taillight_metrics (
			sse_clients_srvlog, sse_clients_netlog, sse_clients_applog,
			db_pool_active, db_pool_idle, db_pool_total,
			events_broadcast, events_dropped,
			netlog_events_broadcast, netlog_events_dropped,
			applog_events_broadcast, applog_events_dropped,
			applog_ingest_total, applog_ingest_errors,
			listener_reconnects
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		snap.SSEClientsSrvlog, snap.SSEClientsNetlog, snap.SSEClientsAppLog,
		snap.DBPoolActive, snap.DBPoolIdle, snap.DBPoolTotal,
		snap.EventsBroadcast, snap.EventsDropped,
		snap.NetlogEventsBroadcast, snap.NetlogEventsDropped,
		snap.AppLogEventsBroadcast, snap.AppLogEventsDropped,
		snap.AppLogIngestTotal, snap.AppLogIngestErrors,
		snap.ListenerReconnects,
	)
	if err != nil {
		return fmt.Errorf("insert metrics snapshot: %w", err)
	}
	return nil
}

// GetMetricsSummary returns aggregated KPIs for the given time range.
// Gauges use the latest snapshot; counters add up their deltas.
func (s *Store) GetMetricsSummary(ctx context.Context, rangeDur time.Duration) (model.MetricsSummary, error) {
	since := time.Now().UTC().Add(-rangeDur)

	deltas := make([]string, 0, len(counterMetricsFields))
	for field := range counterMetricsFields {
		deltas = append(deltas, counterDelta(field))
	}

	query := `SELECT
		-- Latest gauge values (from most recent snapshot).
		(SELECT sse_clients_srvlog FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		(SELECT sse_clients_netlog FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		(SELECT sse_clients_applog FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		(SELECT db_pool_active FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		(SELECT db_pool_idle FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		(SELECT db_pool_total FROM taillight_metrics WHERE collected_at >= $1 ORDER BY collected_at DESC LIMIT 1),
		-- Counter growth over the range.
		COALESCE(SUM(events_broadcast), 0)::bigint,
		COALESCE(SUM(events_dropped), 0)::bigint,
		COALESCE(SUM(netlog_events_broadcast), 0)::bigint,
		COALESCE(SUM(netlog_events_dropped), 0)::bigint,
		COALESCE(SUM(applog_events_broadcast), 0)::bigint,
		COALESCE(SUM(applog_events_dropped), 0)::bigint,
		COALESCE(SUM(applog_ingest_total), 0)::bigint,
		COALESCE(SUM(applog_ingest_errors), 0)::bigint,
		COALESCE(SUM(listener_reconnects), 0)::bigint
	FROM (SELECT collected_at, ` + strings.Join(deltas, ", ") + ` ` + metricsFrom("$1") + `) d
	WHERE collected_at >= $1`

	var summary model.MetricsSummary
	err := s.pool.QueryRow(ctx, query, since).Scan(
		&summary.SSEClientsSrvlog,
		&summary.SSEClientsNetlog,
		&summary.SSEClientsAppLog,
		&summary.DBPoolActive,
		&summary.DBPoolIdle,
		&summary.DBPoolTotal,
		&summary.EventsBroadcast,
		&summary.EventsDropped,
		&summary.NetlogEventsBroadcast,
		&summary.NetlogEventsDropped,
		&summary.AppLogEventsBroadcast,
		&summary.AppLogEventsDropped,
		&summary.AppLogIngestTotal,
		&summary.AppLogIngestErrors,
		&summary.ListenerReconnects,
	)
	if err != nil {
		return model.MetricsSummary{}, fmt.Errorf("metrics summary query: %w", err)
	}

	// Compute rates (per minute).
	minutes := rangeDur.Minutes()
	if minutes > 0 {
		if summary.EventsBroadcast > 0 {
			summary.EventsRate = float64(summary.EventsBroadcast) / minutes
		}
		if summary.AppLogIngestTotal > 0 {
			summary.IngestRate = float64(summary.AppLogIngestTotal) / minutes
		}
	}

	return summary, nil
}

// GetMetricsTimeSeries returns time-bucketed values for a single metric field.
// Gauge fields return the average per bucket, counter fields their growth.
func (s *Store) GetMetricsTimeSeries(ctx context.Context, field string, interval model.VolumeInterval, rangeDur time.Duration) ([]model.MetricsTimeSeries, error) {
	if _, ok := allowedMetricsFields[field]; !ok {
		return nil, fmt.Errorf("disallowed metrics field: %s", field)
	}
	if !interval.IsValid() {
		return nil, fmt.Errorf("invalid volume interval: %s", interval)
	}

	since := time.Now().UTC().Add(-rangeDur)

	agg, from := "AVG", "taillight_metrics"
	if _, isCounter := counterMetricsFields[field]; isCounter {
		agg, from = "SUM", "(SELECT collected_at, "+counterDelta(field)+" "+metricsFrom("$2")+") d"
	}

	query := fmt.Sprintf(
		`SELECT time_bucket($1::interval, collected_at) AS bucket,
		        COALESCE(%s(%s), 0)::float8 AS val
		 FROM %s
		 WHERE collected_at >= $2
		 GROUP BY bucket
		 ORDER BY bucket ASC`, agg, field, from)

	rows, err := s.pool.Query(ctx, query, interval.String(), since)
	if err != nil {
		return nil, fmt.Errorf("metrics time series query: %w", err)
	}

	series, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.MetricsTimeSeries, error) {
		var ts model.MetricsTimeSeries
		err := row.Scan(&ts.Time, &ts.Value)
		return ts, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan metrics time series: %w", err)
	}

	return series, nil
}
