package handler

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/lasseh/taillight/internal/broker"
	"github.com/lasseh/taillight/internal/model"
)

// SrvlogSSEHandler handles the SSE streaming endpoint.
type SrvlogSSEHandler struct {
	broker   *broker.SrvlogBroker
	store    SrvlogStore
	reads    *ReadLimiter
	mutes    MuteRuleSet
	logger   *slog.Logger
	lifetime time.Duration // 0 → sseMaxLifetime ± sseLifetimeJitter (overridable in tests)
}

// NewSrvlogSSEHandler creates a new SrvlogSSEHandler. reads bounds the backfill
// queries per client; nil means no limit.
func NewSrvlogSSEHandler(b *broker.SrvlogBroker, s SrvlogStore, mutes MuteRuleSet, reads *ReadLimiter, l *slog.Logger) *SrvlogSSEHandler {
	return &SrvlogSSEHandler{broker: b, store: s, mutes: mutes, reads: reads, logger: l}
}

// Stream handles GET /api/v1/srvlog/stream.
func (h *SrvlogSSEHandler) Stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	filter, err := model.ParseSrvlogFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sink := newHTTPSSESink(w, flusher)
	if err := sink.setWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	logger := LoggerFromContext(r.Context())
	connectedAt := time.Now()
	logger.Debug("srvlog sse client connected",
		"remote_addr", middleware.GetClientIP(r.Context()),
		"hostname", filter.Hostname,
		"programname", filter.Programname,
		"severity", filter.Severity,
		"facility", filter.Facility,
		"search", filter.Search,
	)
	defer func() {
		logger.Debug("srvlog sse client disconnected",
			"remote_addr", middleware.GetClientIP(r.Context()),
			"duration", time.Since(connectedAt).Round(time.Second),
		)
	}()

	streamer := sseStreamer[model.SrvlogEvent, model.SrvlogFilter]{
		broker:   h.broker,
		label:    "srvlog",
		eventID:  func(e model.SrvlogEvent) int64 { return e.ID },
		logger:   logger,
		reads:    h.reads,
		lifetime: h.lifetime,
		// Backfill is marked at connect, never excluded: live events were
		// marked at dispatch, so a reconnecting client hides backfill the
		// same way.
		since: func(ctx context.Context, f model.SrvlogFilter, sinceID int64, limit int) ([]model.SrvlogEvent, error) {
			f.From = searchBackfillFrom(f.Search, f.From, f.To)
			events, err := h.store.ListSrvlogsSince(ctx, f, sinceID, limit)
			markSrvlogs(h.mutes.Active(), events)
			return events, err
		},
		recent: func(ctx context.Context, f model.SrvlogFilter, limit int) ([]model.SrvlogEvent, error) {
			f.From = searchBackfillFrom(f.Search, f.From, f.To)
			events, _, err := h.store.ListSrvlogs(ctx, f, nil, limit)
			markSrvlogs(h.mutes.Active(), events)
			return events, err
		},
	}
	if err := streamer.run(r.Context(), sink, filter, parseLastEventID(r), sseClientKey(r)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "too_many_connections", "too many active connections, try again later")
		return
	}
}
