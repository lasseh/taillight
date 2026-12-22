// Package ingestbridge routes a LISTEN/NOTIFY notification to the right event
// fetch and fan-out. This logic previously lived as an untested anonymous
// goroutine body in cmd/taillight/serve.go, reachable only with a live
// Postgres; here it is one function testable with a fake fetcher.
//
// Scope note: this deliberately does NOT abstract the Listener itself. The
// Listener's reconnect and gap-fill are genuinely Postgres-bound and deep;
// mocking pgx.Conn would cost more than it returns. Only the shallow,
// untested dispatch step is extracted. The worker pool stays at the call site
// (trivial plumbing).
package ingestbridge

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lasseh/taillight/internal/metrics"
	"github.com/lasseh/taillight/internal/model"
)

// NOTIFY channel names. These mirror the keys used by the Postgres listener;
// kept here so the dispatch routing owns the strings it switches on.
const (
	ChannelSrvlog = "srvlog_ingest"
	ChannelNetlog = "netlog_ingest"
)

// Notification is a row id arriving on a NOTIFY channel. ReceivedAt is the
// row's received_at, or zero when the payload carried only the id.
type Notification struct {
	Channel    string
	ID         int64
	ReceivedAt time.Time
}

// EventFetcher loads a full event by id. The At variants also match the row's
// received_at, so the lookup reads only the chunk that holds the row instead
// of all retained history; the plain variants serve id-only notifications.
// *postgres.Store satisfies this in production; tests use an in-memory fake.
type EventFetcher interface {
	GetSrvlog(ctx context.Context, id int64) (model.SrvlogEvent, error)
	GetSrvlogAt(ctx context.Context, id int64, receivedAt time.Time) (model.SrvlogEvent, error)
	GetNetlog(ctx context.Context, id int64) (model.NetlogEvent, error)
	GetNetlogAt(ctx context.Context, id int64, receivedAt time.Time) (model.NetlogEvent, error)
}

// Muter returns the id of the mute rule matching an event, or nil when no
// active rule matches. *mute.Set satisfies this in production.
type Muter interface {
	MatchSrvlog(model.SrvlogEvent) *int64
	MatchNetlog(model.NetlogEvent) *int64
}

// Sinks receive dispatched events. Broadcast fans an event out to SSE
// clients; Notify hands it to the notification engine. A nil Broadcast
// disables that feed, so its rows are not even fetched. A nil Notify means
// no engine.
type Sinks struct {
	BroadcastSrvlog, NotifySrvlog func(model.SrvlogEvent)
	BroadcastNetlog, NotifyNetlog func(model.NetlogEvent)
}

// fetchRetryDelays are the waits between attempts to load a row. The row is
// stored before its id is announced and the id arrives once, so giving up on a
// passing database fault would keep the event from browsers and alert rules.
var fetchRetryDelays = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second}

// Dispatch fetches the notified row, marks it with the mute rule that matches
// it, broadcasts it, and notifies only when it is not muted. The fetch is
// bounded by the notification's ReceivedAt when it has one. A nil Muter
// means nothing is muted. A row that cannot be fetched is logged, counted and
// skipped so it never breaks the worker loop. The caller owns worker
// concurrency.
func Dispatch(
	ctx context.Context,
	n Notification,
	f EventFetcher,
	m Muter,
	s Sinks,
	logger *slog.Logger,
	fetchTimeout time.Duration,
) {
	switch n.Channel {
	case ChannelSrvlog:
		if s.BroadcastSrvlog == nil {
			return
		}
		event, ok := fetch(ctx, n, f.GetSrvlog, f.GetSrvlogAt, logger, fetchTimeout)
		if !ok {
			return
		}
		if m != nil {
			event.MutedBy = m.MatchSrvlog(event)
		}
		s.BroadcastSrvlog(event)
		if event.MutedBy == nil && s.NotifySrvlog != nil {
			s.NotifySrvlog(event)
		}
	case ChannelNetlog:
		if s.BroadcastNetlog == nil {
			return
		}
		event, ok := fetch(ctx, n, f.GetNetlog, f.GetNetlogAt, logger, fetchTimeout)
		if !ok {
			return
		}
		if m != nil {
			event.MutedBy = m.MatchNetlog(event)
		}
		s.BroadcastNetlog(event)
		if event.MutedBy == nil && s.NotifyNetlog != nil {
			s.NotifyNetlog(event)
		}
	default:
		// Unknown channel — nothing to route. Metrics are recorded by the
		// caller before Dispatch, matching the prior behaviour.
	}
}

// fetch loads the notified row, retrying after each of fetchRetryDelays. It
// returns false when the row does not exist, when the last attempt failed, or
// when ctx is done.
func fetch[E any](
	ctx context.Context,
	n Notification,
	byID func(context.Context, int64) (E, error),
	byIDAt func(context.Context, int64, time.Time) (E, error),
	logger *slog.Logger,
	timeout time.Duration,
) (event E, ok bool) {
	for attempt := 0; ; attempt++ {
		var err error
		qctx, cancel := context.WithTimeout(ctx, timeout)
		if n.ReceivedAt.IsZero() {
			event, err = byID(qctx, n.ID)
		} else {
			event, err = byIDAt(qctx, n.ID, n.ReceivedAt)
		}
		cancel()
		if err == nil {
			return event, true
		}
		if ctx.Err() != nil {
			return event, false
		}
		if errors.Is(err, pgx.ErrNoRows) || attempt == len(fetchRetryDelays) {
			metrics.EventFetchFailuresTotal.WithLabelValues(n.Channel).Inc()
			logger.Warn("gave up fetching event for broadcast", "channel", n.Channel, "id", n.ID, "err", err)
			return event, false
		}
		select {
		case <-ctx.Done():
			return event, false
		case <-time.After(fetchRetryDelays[attempt]):
		}
	}
}
