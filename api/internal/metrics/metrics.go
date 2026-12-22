// Package metrics provides Prometheus metrics for the taillight backend.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// HTTPRequestsTotal counts HTTP requests by method, path pattern, and status code.
	HTTPRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "http_requests_total",
		Help:      "Total number of HTTP requests.",
	}, []string{"method", "path", "status"})

	// HTTPRequestDuration tracks HTTP request latency by method and path pattern.
	HTTPRequestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "http_request_duration_seconds",
		Help:      "HTTP request latency in seconds.",
		Buckets:   prometheus.DefBuckets,
	}, []string{"method", "path"})

	// SSEClientsActive tracks the current number of connected SSE clients.
	SSEClientsActive = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "sse_clients_active",
		Help:      "Number of currently connected SSE clients.",
	})

	// EventsBroadcastTotal counts events broadcast to SSE clients.
	EventsBroadcastTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "events_broadcast_total",
		Help:      "Total number of events broadcast.",
	})

	// EventsDroppedTotal counts events dropped due to slow clients.
	EventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "events_dropped_total",
		Help:      "Total number of events dropped for slow clients.",
	})

	// ListenerReconnectsTotal counts LISTEN/NOTIFY reconnection attempts.
	ListenerReconnectsTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "listener_reconnects_total",
		Help:      "Total number of listener reconnection attempts.",
	})

	// DBQueryDuration tracks pooled query latency by SQL operation (SELECT,
	// INSERT, ...). The operation label is bounded to a fixed verb set, so it
	// gives per-query-class attribution without per-statement cardinality.
	DBQueryDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "db_query_duration_seconds",
		Help:      "Pooled database query duration in seconds by SQL operation.",
		Buckets:   []float64{0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10},
	}, []string{"operation"})

	// DBQueryErrorsTotal counts failed pooled queries by SQL operation,
	// excluding the expected no-rows sentinel.
	DBQueryErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "db_query_errors_total",
		Help:      "Pooled database query errors by SQL operation (excluding no-rows).",
	}, []string{"operation"})

	// EventFetchFailuresTotal counts notified rows that could not be loaded, so
	// they were neither shown live nor checked against notification rules.
	EventFetchFailuresTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "event_fetch_failures_total",
		Help:      "Notified rows given up on after retries: not shown live and not checked against notification rules.",
	}, []string{"channel"})

	// ListenerGapFillEventsTotal counts events recovered by gap fill per channel.
	ListenerGapFillEventsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "listener_gap_fill_events_total",
		Help:      "Total number of events recovered via LISTEN/NOTIFY gap fill after reconnect.",
	}, []string{"channel"})

	// ListenerGapFillDuration tracks gap-fill pass duration per channel.
	ListenerGapFillDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "listener_gap_fill_duration_seconds",
		Help:      "Duration of a single gap-fill pass in seconds.",
		Buckets:   []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60},
	}, []string{"channel"})

	// ListenerPayloadParseErrorsTotal counts malformed notification payloads.
	ListenerPayloadParseErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "listener_payload_parse_errors_total",
		Help:      "Total number of notification payloads that failed to parse.",
	}, []string{"channel"})

	// ListenerGapFillTruncatedTotal counts gap-fill passes that hit the row cap,
	// meaning recovery was incomplete and events were likely lost.
	ListenerGapFillTruncatedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "listener_gap_fill_truncated_total",
		Help:      "Gap-fill passes that hit the row cap (recovery incomplete, events likely missing).",
	}, []string{"channel"})

	// Netlog metrics.

	// NetlogSSEClientsActive tracks the current number of connected netlog SSE clients.
	NetlogSSEClientsActive = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "netlog_sse_clients_active",
		Help:      "Number of currently connected netlog SSE clients.",
	})

	// NetlogEventsBroadcastTotal counts netlog events broadcast to SSE clients.
	NetlogEventsBroadcastTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "netlog_events_broadcast_total",
		Help:      "Total number of netlog events broadcast.",
	})

	// NetlogEventsDroppedTotal counts netlog events dropped due to slow clients.
	NetlogEventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "netlog_events_dropped_total",
		Help:      "Total number of netlog events dropped for slow clients.",
	})

	// AppLog metrics.

	// AppLogSSEClientsActive tracks the current number of connected applog SSE clients.
	AppLogSSEClientsActive = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "applog_sse_clients_active",
		Help:      "Number of currently connected applog SSE clients.",
	})

	// AppLogEventsBroadcastTotal counts applog events broadcast to SSE clients.
	AppLogEventsBroadcastTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "applog_events_broadcast_total",
		Help:      "Total number of applog events broadcast.",
	})

	// AppLogEventsDroppedTotal counts applog events dropped due to slow clients.
	AppLogEventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "applog_events_dropped_total",
		Help:      "Total number of applog events dropped for slow clients.",
	})

	// AppLogIngestTotal counts total log entries ingested.
	AppLogIngestTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "applog_ingest_total",
		Help:      "Total number of log entries ingested.",
	})

	// AppLogIngestBatchesTotal counts ingest POST requests.
	AppLogIngestBatchesTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "applog_ingest_batches_total",
		Help:      "Total number of ingest batch requests.",
	})

	// AppLogIngestErrorsTotal counts failed ingest requests.
	AppLogIngestErrorsTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "applog_ingest_errors_total",
		Help:      "Total number of failed ingest requests.",
	})

	// MutedEventsTotal counts ingested events marked muted at dispatch, by
	// feed. Only the dispatch broadcast increments it; REST and SSE backfill
	// marking reuse the matcher and must not count.
	MutedEventsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "muted_events_total",
		Help:      "Total number of ingested events marked muted by a mute rule.",
	}, []string{"feed"})

	// NotificationsReceivedTotal counts LISTEN/NOTIFY notifications received.
	NotificationsReceivedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notifications_received_total",
		Help:      "Total number of LISTEN/NOTIFY notifications received.",
	}, []string{"channel"})

	// DB connection pool metrics.

	// DBPoolActiveConns tracks active connections in the pool.
	DBPoolActiveConns = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "db_pool_active_conns",
		Help:      "Number of active connections in the database pool.",
	})

	// DBPoolIdleConns tracks idle connections in the pool.
	DBPoolIdleConns = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "db_pool_idle_conns",
		Help:      "Number of idle connections in the database pool.",
	})

	// DBPoolTotalConns tracks total connections in the pool.
	DBPoolTotalConns = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "db_pool_total_conns",
		Help:      "Total number of connections in the database pool.",
	})

	// Analysis metrics.

	// AnalysisRunsTotal counts analysis runs by status.
	AnalysisRunsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "analysis_runs_total",
		Help:      "Total number of analysis runs by status.",
	}, []string{"status"})

	// AnalysisDurationSeconds tracks analysis run duration.
	AnalysisDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "analysis_duration_seconds",
		Help:      "Duration of analysis runs in seconds.",
		// Buckets cover everything up to the worker run timeout (60m default)
		// so weekly runs and validator-retry second-passes still land in
		// observable bins rather than +Inf.
		Buckets: []float64{30, 60, 120, 300, 600, 1200, 1800, 3600},
	})

	// AnalysisCompletionTokens tracks report completion size per run so length
	// drift shows up in dashboards — the daily brief targets a one-screen read
	// and a rising completion-token trend means the prompt's brevity rules are
	// losing their grip.
	AnalysisCompletionTokens = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "analysis_completion_tokens",
		Help:      "Completion tokens per analysis run.",
		Buckets:   []float64{250, 500, 1000, 2000, 4000, 8000, 16000},
	})

	// AnalysisStructureRetriesTotal counts structure-validation retries by outcome:
	// "fixed" when the corrective follow-up produced a valid reply, "still_invalid"
	// when the retry also failed (and we kept the first reply), "retry_error"
	// when the follow-up chat call itself errored.
	AnalysisStructureRetriesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "analysis_structure_retries_total",
		Help:      "Structure-validation retries on analysis report output, by outcome.",
	}, []string{"outcome"})

	// Notification metrics.

	// NotifRulesEvaluatedTotal counts events × rules evaluated.
	NotifRulesEvaluatedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_rules_evaluated_total",
		Help:      "Total number of rule evaluations against events.",
	})

	// NotifRulesMatchedTotal counts rule matches.
	NotifRulesMatchedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_rules_matched_total",
		Help:      "Total number of rule matches.",
	})

	// NotifDispatchedTotal counts notifications sent to the dispatch queue.
	NotifDispatchedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_dispatched_total",
		Help:      "Total number of notifications dispatched.",
	})

	// NotifSentTotal counts delivery outcomes by channel type and status.
	NotifSentTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_sent_total",
		Help:      "Total number of notification send attempts by outcome.",
	}, []string{"channel_type", "status"})

	// NotifSuppressedTotal counts suppressed notifications by reason.
	NotifSuppressedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_suppressed_total",
		Help:      "Total number of suppressed notifications by reason.",
	}, []string{"reason"})

	// NotifSendDuration tracks notification send latency.
	NotifSendDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "taillight",
		Name:      "notification_send_duration_seconds",
		Help:      "Duration of notification send operations in seconds.",
		Buckets:   prometheus.DefBuckets,
	})

	// NotifDispatchQueueLen tracks current dispatch queue depth.
	NotifDispatchQueueLen = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "notification_dispatch_queue_length",
		Help:      "Current number of notifications in the dispatch queue.",
	})

	// NotifFingerprintsDroppedTotal counts events dropped because the per-rule
	// fingerprint cap or the global fingerprint ceiling was reached (too-wide
	// group_by letting unique keys pile up).
	NotifFingerprintsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_fingerprints_dropped_total",
		Help:      "Events dropped because the per-rule fingerprint cap or global ceiling was reached.",
	})

	// NotifSendAttemptsTotal counts individual send attempts by outcome,
	// distinguishing first-try success from retry-success and retry-exhausted.
	NotifSendAttemptsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_send_attempts_total",
		Help:      "Individual notification send attempts labelled by outcome.",
	}, []string{"outcome"})

	// NotifBreakerState reports each channel's circuit-breaker state
	// (0=closed, 1=half-open, 2=open). Labels are bounded to operator-configured
	// channels, so cardinality is controlled.
	NotifBreakerState = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "taillight",
		Name:      "notification_breaker_state",
		Help:      "Per-channel circuit-breaker state (0=closed, 1=half-open, 2=open).",
	}, []string{"channel_id", "channel_name"})

	// NotifBreakerTransitionsTotal counts circuit-breaker state transitions,
	// so operators can alert on a channel's breaker opening.
	NotifBreakerTransitionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "taillight",
		Name:      "notification_breaker_transitions_total",
		Help:      "Circuit-breaker state transitions per channel and target state.",
	}, []string{"channel_id", "channel_name", "to"})
)
