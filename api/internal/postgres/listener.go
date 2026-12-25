// Package postgres provides PostgreSQL storage and LISTEN/NOTIFY support.
package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lasseh/taillight/internal/metrics"
)

const (
	// monitorInterval is how often we check notification channel utilization.
	monitorInterval = 30 * time.Second

	// channelUsageWarningThreshold triggers a warning when buffer is this full (0.8 = 80%).
	channelUsageWarningThreshold = 0.8

	// reconnectInitialBackoff is the starting delay between reconnection attempts.
	reconnectInitialBackoff = time.Second

	// reconnectMaxBackoff is the maximum delay between reconnection attempts.
	reconnectMaxBackoff = 30 * time.Second

	// gapFillPageSize is how many rows one gap-fill query reads.
	gapFillPageSize = 10000

	// gapFillLookBack is how far below the highest ID already sent gap fill
	// starts. A row gets its ID at insert and is announced at commit, so a slow
	// transaction can commit an ID lower than one already sent. rsyslog inserts
	// with 4 workers in batches of 128, far within this margin.
	gapFillLookBack = 10000
)

// channelTable maps a NOTIFY channel name to its source table for gap fill queries.
var channelTable = map[string]string{
	"srvlog_ingest": "srvlog_events",
	"netlog_ingest": "netlog_events",
}

// Notification carries a row ID, the row's received_at, and the channel it
// arrived on. ReceivedAt is zero when the payload carried only the ID.
type Notification struct {
	Channel    string
	ID         int64
	ReceivedAt time.Time
}

// parsePayload reads a NOTIFY payload. The trigger sends "<id> <received_at
// in unix microseconds>", or "<id>" alone for a row whose received_at is not
// finite. The id-only form is also what the trigger sent before it carried
// received_at. The returned time is zero for the id-only form.
func parsePayload(payload string) (int64, time.Time, error) {
	idText, atText, hasAt := strings.Cut(payload, " ")
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("parse id: %w", err)
	}
	if !hasAt {
		return id, time.Time{}, nil
	}
	us, err := strconv.ParseInt(atText, 10, 64)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("parse received_at: %w", err)
	}
	return id, time.UnixMicro(us), nil
}

// Listener holds a dedicated LISTEN connection and publishes notifications.
type Listener struct {
	connStr    string
	pool       *pgxpool.Pool
	logger     *slog.Logger
	bufferSize int
	channels   []string // NOTIFY channels to LISTEN on.

	pageSize int   // gapFillPageSize (lowered in tests)
	lookBack int64 // gapFillLookBack (lowered in tests)

	// progress holds what each channel has sent. Only the listen goroutine
	// uses it.
	progress map[string]*channelProgress

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{} // closed when the listen goroutine (sole conn owner) exits
}

// NewListener creates a new Listener with the given notification buffer size.
// The pool is used to query missed events after reconnection.
// channels specifies which NOTIFY channels to LISTEN on (e.g. "srvlog_ingest", "netlog_ingest").
func NewListener(connStr string, pool *pgxpool.Pool, bufferSize int, logger *slog.Logger, channels []string) *Listener {
	return &Listener{
		connStr:    connStr,
		pool:       pool,
		bufferSize: bufferSize,
		logger:     logger,
		channels:   channels,
		pageSize:   gapFillPageSize,
		lookBack:   gapFillLookBack,
		progress:   make(map[string]*channelProgress),
	}
}

// channelProgress records the row IDs one channel has sent, so gap fill can
// start below the highest of them without sending a row twice.
type channelProgress struct {
	floor int64 // first ID sent; rows before it predate this process
	max   int64 // highest ID sent
	sent  map[int64]struct{}
}

// mark records id as sent.
func (p *channelProgress) mark(id int64) {
	if p.floor == 0 {
		p.floor = id
	}
	p.max = max(p.max, id)
	p.sent[id] = struct{}{}
}

// prune forgets the IDs that gap fill no longer reaches, so the set stays
// bounded.
func (p *channelProgress) prune(lookBack int64) {
	if int64(len(p.sent)) > 2*lookBack {
		maps.DeleteFunc(p.sent, func(id int64, _ struct{}) bool { return id <= p.max-lookBack })
	}
}

// send puts n on ch and reports whether it did; a row that was sent before is
// skipped. The error is non-nil only when ctx ends first.
func (l *Listener) send(ctx context.Context, ch chan<- Notification, n Notification) (bool, error) {
	p := l.progress[n.Channel]
	if p == nil {
		p = &channelProgress{sent: make(map[int64]struct{})}
		l.progress[n.Channel] = p
	}
	if _, dup := p.sent[n.ID]; dup {
		return false, nil
	}
	select {
	case ch <- n:
		p.mark(n.ID)
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// deliver sends a notification that arrived on the LISTEN connection. While gap
// fill runs, notifications for the rows it sends queue on that connection, so
// the set is pruned only here, by an ID above all of them. During a long gap it
// grows with the number of rows missed.
func (l *Listener) deliver(ctx context.Context, ch chan<- Notification, n Notification) error {
	sent, err := l.send(ctx, ch, n)
	if p := l.progress[n.Channel]; sent && n.ID == p.max {
		p.prune(l.lookBack)
	}
	return err
}

// Listen connects to PostgreSQL, runs LISTEN on configured channels,
// and sends notifications on the returned channel.
// It reconnects automatically on connection loss.
func (l *Listener) Listen(ctx context.Context) (<-chan Notification, error) {
	conn, err := l.connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("initial connection: %w", err)
	}

	// Create a cancellable context for shutdown.
	listenCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	l.mu.Lock()
	l.cancel = cancel
	l.done = done
	l.mu.Unlock()

	ch := make(chan Notification, l.bufferSize)

	// The listen goroutine is the connection's single owner: it alone calls
	// Close, so Shutdown never touches the conn (pgx.Conn is not safe for
	// concurrent use).
	go func() {
		defer close(done)
		defer close(ch)
		c := conn

		for {
			err := l.recv(listenCtx, c, ch) // returns only when it fails
			if listenCtx.Err() != nil {
				_ = c.Close(context.Background())
				return
			}
			l.logger.Error("listener connection lost", "err", err)
			_ = c.Close(context.Background())

			c = l.reconnect(listenCtx)
			if c == nil {
				return
			}

			// Fill gap: push any events missed while disconnected.
			l.fillGap(listenCtx, ch)
		}
	}()

	// Monitor channel utilization. Warn if the buffer exceeds 80% capacity,
	// which indicates event bursts are outpacing consumption.
	go func() {
		ticker := time.NewTicker(monitorInterval)
		defer ticker.Stop()
		for {
			select {
			case <-listenCtx.Done():
				return
			case <-ticker.C:
				usage := float64(len(ch)) / float64(cap(ch))
				if usage > channelUsageWarningThreshold {
					l.logger.Warn("notification channel near capacity", "usage_pct", int(usage*100), "len", len(ch), "cap", cap(ch))
				}
			}
		}
	}()

	l.logger.Info("listening for notifications", "channels", strings.Join(l.channels, ", "))
	return ch, nil
}

// Shutdown gracefully stops the listener. Cancelling the listen context
// unblocks WaitForNotification; the listen goroutine then closes its own
// connection. Shutdown waits for that goroutine to exit, bounded by ctx.
func (l *Listener) Shutdown(ctx context.Context) error {
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	l.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("wait for listen goroutine: %w", ctx.Err())
		}
	}
	l.logger.Info("listener shut down")
	return nil
}

func (l *Listener) connect(ctx context.Context) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, l.connStr)
	if err != nil {
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	for _, ch := range l.channels {
		if _, err := conn.Exec(ctx, "LISTEN "+ch); err != nil {
			_ = conn.Close(ctx)
			return nil, fmt.Errorf("listen %s: %w", ch, err)
		}
	}
	return conn, nil
}

func (l *Listener) reconnect(ctx context.Context) *pgx.Conn {
	backoff := reconnectInitialBackoff
	maxBackoff := reconnectMaxBackoff

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}

		metrics.ListenerReconnectsTotal.Inc()
		conn, err := l.connect(ctx)
		if err != nil {
			l.logger.Warn("reconnect failed", "err", err, "retry_in", backoff)
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			// Add jitter to avoid thundering herd on simultaneous reconnects.
			jitter := time.Duration(rand.Int64N(int64(backoff / 2)))
			backoff += jitter
			continue
		}

		l.logger.Info("listener reconnected")
		return conn
	}
}

func (l *Listener) recv(ctx context.Context, conn *pgx.Conn, ch chan<- Notification) error {
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}

		id, receivedAt, err := parsePayload(notification.Payload)
		if err != nil {
			metrics.ListenerPayloadParseErrorsTotal.WithLabelValues(notification.Channel).Inc()
			l.logger.Warn("invalid notification payload", "channel", notification.Channel, "payload", notification.Payload)
			continue
		}

		if err := l.deliver(ctx, ch, Notification{Channel: notification.Channel, ID: id, ReceivedAt: receivedAt}); err != nil {
			return err
		}
	}
}

// fillGap queries for events inserted while the listener was disconnected
// and pushes them into the notification channel so the brokers don't miss any.
// Runs per-channel gap fill for each configured channel.
func (l *Listener) fillGap(ctx context.Context, ch chan<- Notification) {
	for _, notifyCh := range l.channels {
		l.fillGapForChannel(ctx, ch, notifyCh)
	}
}

// fillGapForChannel sends every row of one channel that committed while the
// connection was down, page by page. It starts lookBack IDs below the highest
// one sent, but never below the first this process sent: older rows would go
// out as new events and fire alerts. Still missed are a row that commits more
// than lookBack IDs late, one below the first ID sent, and rows stored while
// the API itself was down.
func (l *Listener) fillGapForChannel(ctx context.Context, ch chan<- Notification, notifyCh string) {
	p := l.progress[notifyCh]
	if p == nil {
		return // no baseline — nothing to fill
	}

	table, ok := channelTable[notifyCh]
	if !ok {
		l.logger.Warn("no table mapping for channel", "channel", notifyCh)
		return
	}

	start := time.Now()
	defer func() {
		metrics.ListenerGapFillDuration.WithLabelValues(notifyCh).Observe(time.Since(start).Seconds())
	}()

	//nolint:gosec // table name comes from a hardcoded map, not user input
	query := fmt.Sprintf("SELECT id, received_at FROM %s WHERE id > $1 ORDER BY id LIMIT $2", table)
	from := max(p.floor, p.max-l.lookBack)
	sent := 0
	defer func() {
		if sent > 0 {
			metrics.ListenerGapFillEventsTotal.WithLabelValues(notifyCh).Add(float64(sent))
			l.logger.Info("gap fill sent missed events", "channel", notifyCh, "events", sent, "from_id", from)
		}
	}()
	for cursor := from; ; {
		page, err := l.gapFillPage(ctx, query, cursor, notifyCh)
		if err != nil {
			if ctx.Err() == nil {
				l.logger.Error("gap fill query failed", "channel", notifyCh, "table", table, "after_id", cursor, "err", err)
			}
			return
		}
		for _, n := range page {
			ok, err := l.send(ctx, ch, n)
			if err != nil {
				return // shutting down
			}
			if ok {
				sent++
			}
			cursor = n.ID
		}
		if len(page) < l.pageSize {
			return
		}
	}
}

// gapFillPage reads one page before any of it is sent, so a full notification
// channel does not hold a pool connection the workers need to drain it.
func (l *Listener) gapFillPage(ctx context.Context, query string, after int64, notifyCh string) ([]Notification, error) {
	rows, err := l.pool.Query(ctx, query, after, l.pageSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Notification, error) {
		n := Notification{Channel: notifyCh}
		var receivedAt pgtype.Timestamptz
		if err := row.Scan(&n.ID, &receivedAt); err != nil {
			return n, err
		}
		// A received_at that is not finite cannot bound the fetch; the row
		// goes out id-only, as the trigger sends it.
		if receivedAt.InfinityModifier == pgtype.Finite {
			n.ReceivedAt = receivedAt.Time
		}
		return n, nil
	})
}
