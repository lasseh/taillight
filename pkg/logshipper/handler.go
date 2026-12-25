// Package logshipper provides an slog.Handler that batches and ships log entries
// to a taillight JSON log ingest endpoint.
package logshipper

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// LevelFatal is a custom slog level for fatal/critical log entries.
// Use this when logging events that should be stored as FATAL severity.
const LevelFatal = slog.Level(12) // slog.LevelError + 4

const (
	// defaultBatchSize is the default number of log entries per HTTP request.
	defaultBatchSize = 100

	// maxBatchEntries is the ingest API's cap on entries per request. A larger
	// BatchSize is clamped to it.
	maxBatchEntries = 1000

	// defaultFlushPeriod is the default interval at which logs are flushed.
	defaultFlushPeriod = time.Second

	// defaultBufferSize is the default capacity of the buffered channel.
	defaultBufferSize = 1024

	// defaultSendTimeout is the default per-request HTTP timeout.
	defaultSendTimeout = 30 * time.Second

	// maxMsgBytes is the taillight ingest API's per-entry cap on the msg
	// field (64 KB). Messages longer than this are truncated client-side so
	// one oversized entry cannot make the server reject the whole batch.
	maxMsgBytes = 64 * 1024

	// maxAttrsBytes is the ingest API's per-entry cap on the encoded attrs
	// (64 KB). Attrs over it are replaced by a stub for the same reason.
	maxAttrsBytes = 64 * 1024

	// maxServiceBytes, maxComponentBytes and maxHostBytes are the ingest
	// API's caps on those fields. The values are fixed per Handler, so New
	// rejects a config over a cap instead of having every batch rejected.
	maxServiceBytes   = 128
	maxComponentBytes = 128
	maxHostBytes      = 256

	// maxSourceBytes is the ingest API's cap on the source field. A longer
	// file:line source is shortened from the front.
	maxSourceBytes = 256

	// sourceCutPrefix marks a source shortened from the front.
	sourceCutPrefix = "…"

	// emptyMsgPlaceholder is shipped in place of an empty message, which the
	// ingest API rejects.
	emptyMsgPlaceholder = "(empty)"

	// truncationSuffix marks string values truncated to fit a byte cap.
	truncationSuffix = "…[truncated]"

	// requestPrefix and requestSuffix wrap the comma-separated encoded
	// entries of a request body.
	requestPrefix = `{"logs":[`
	requestSuffix = `]}`

	// emptyRequestBytes is the size of a request body with no entries.
	emptyRequestBytes = len(requestPrefix) + len(requestSuffix)
)

// requestByteLimit caps the encoded size of one request, leaving 1 MB of
// headroom below the ingest API's 5 MB body cap (it answers 413 above it). A
// var so tests can lower it; New copies it into the Handler.
var requestByteLimit = 4 * 1024 * 1024

// Secret is a redacting string type for sensitive values like API keys.
// Its String, GoString, and MarshalJSON methods all return "[REDACTED]",
// so accidental logging via %v/%+v/%#v or JSON encoding cannot leak the value.
// Cast to string explicitly at the point of use (e.g. the Authorization header).
type Secret string

// String returns a redacted placeholder so %v/%s never leak the value.
func (Secret) String() string { return "[REDACTED]" }

// GoString returns a redacted placeholder so %#v never leaks the value.
func (Secret) GoString() string { return "[REDACTED]" }

// MarshalJSON returns a redacted placeholder so JSON encoding never leaks the value.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

// levelString maps any slog.Level to one of the five canonical taillight
// severity strings: DEBUG, INFO, WARN, ERROR, FATAL.
func levelString(l slog.Level) string {
	switch {
	case l >= LevelFatal:
		return "FATAL"
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// Config configures the logshipper Handler.
type Config struct {
	Endpoint  string // POST URL, http:// or https:// only.
	APIKey    Secret // Bearer token. Redacted in all string/JSON formatting.
	Service   string // Required. Populates the service field for all entries; the ingest API rejects entries without one.
	Component string // Optional component field.
	Host      string // Host/instance identifier. Defaults to os.Hostname(); the ingest API rejects entries without one.
	AddSource bool   // Include source file:line from the calling function.

	// MinLevel is the minimum level to ship. The zero value is slog.LevelInfo
	// (0), so Debug-level records are filtered out by default. Set this
	// explicitly to slog.LevelDebug to ship everything, or slog.LevelWarn /
	// slog.LevelError to reduce volume.
	MinLevel    slog.Level
	BatchSize   int           // Flush when batch reaches this size. Clamped to 1000, the ingest API's cap per request.
	FlushPeriod time.Duration // Flush at least this often.
	BufferSize  int           // Buffered channel capacity.

	// BlockWhenFull makes a log call wait for room in a full buffer instead
	// of dropping the entry, until the context of that call is done. The wait
	// ends even while the endpoint is down, because a batch is given up after
	// one retry, but each attempt can take SendTimeout. Meant for programs
	// that ship other programs' logs; in a service it lets a slow endpoint
	// stall the code that logs.
	BlockWhenFull bool

	// SendTimeout bounds each HTTP POST (including TLS handshake). Default 30s.
	// Applied as Client.Timeout when Client is nil, and as a per-send context
	// deadline in all cases so a hung endpoint cannot stall the drain loop.
	SendTimeout time.Duration

	// Client is an optional HTTP client. If set, InsecureSkipVerify is ignored
	// and the caller is responsible for TLS config, redirect policy, and the
	// client-level timeout. SendTimeout is still enforced via context.
	Client *http.Client

	// InsecureSkipVerify disables TLS certificate verification for the ingest
	// endpoint. Only honored when Client is nil. Do not enable in production
	// unless you understand the risk (MITM exposure).
	InsecureSkipVerify bool

	// Redact, if non-nil, is called for every attr value before it is written
	// into the outgoing JSON payload. It receives the attr key and the resolved
	// value, and must return the value to ship. Return nil to drop the attr
	// entirely. Use this to scrub PII, tokens, session IDs, etc.
	Redact func(key string, value any) any

	// MaxAttrBytes caps the length of any string attr value (in bytes).
	// Values longer than this are truncated with a "…[truncated]" suffix to
	// protect buffer memory and keep HTTP payloads bounded. The zero value
	// disables truncation (compatible with earlier releases). A recommended
	// production setting is 8192–16384.
	//
	// Only string values are truncated; other types (numbers, bools, nested
	// groups, json.Marshaler) are unaffected. The truncation is measured in
	// bytes on the UTF-8 representation and cuts at a byte boundary; it may
	// therefore split a multi-byte character — acceptable for a safety
	// backstop, not intended as a general-purpose string limiter.
	MaxAttrBytes int
}

// osHostname is os.Hostname, replaced in tests to exercise lookup failures.
var osHostname = os.Hostname

func (c *Config) setDefaults() error {
	if c.BatchSize <= 0 {
		c.BatchSize = defaultBatchSize
	}
	// Clamped, not rejected: a large BatchSize works for a low-volume service
	// whose timed flushes stay small.
	if c.BatchSize > maxBatchEntries {
		c.BatchSize = maxBatchEntries
	}
	if c.FlushPeriod <= 0 {
		c.FlushPeriod = defaultFlushPeriod
	}
	if c.BufferSize <= 0 {
		c.BufferSize = defaultBufferSize
	}
	if c.SendTimeout <= 0 {
		c.SendTimeout = defaultSendTimeout
	}

	// Invalid bytes are replaced before the length checks: JSON encoding would
	// otherwise turn each one into a 3-byte U+FFFD after them, and the server
	// measures the decoded field.
	c.Service = strings.ToValidUTF8(c.Service, string(utf8.RuneError))
	c.Component = strings.ToValidUTF8(c.Component, string(utf8.RuneError))

	if c.Service == "" {
		return errors.New("service is required: the ingest API rejects entries with an empty service")
	}
	if len(c.Service) > maxServiceBytes {
		return fmt.Errorf("service is %d bytes: the ingest API rejects entries over %d", len(c.Service), maxServiceBytes)
	}
	if len(c.Component) > maxComponentBytes {
		return fmt.Errorf("component is %d bytes: the ingest API rejects entries over %d", len(c.Component), maxComponentBytes)
	}

	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return fmt.Errorf("parse endpoint %q: %w", c.Endpoint, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("endpoint %q: scheme must be http or https", c.Endpoint)
	}
	if u.Host == "" {
		return fmt.Errorf("endpoint %q: missing host", c.Endpoint)
	}

	// Resolved after the static checks so a lookup failure cannot mask them.
	if c.Host == "" {
		// os.Hostname can also return an empty name without an error.
		host, err := osHostname()
		if err != nil {
			return fmt.Errorf("host is required: resolve hostname: %w", err)
		}
		if host == "" {
			return errors.New("host is required: the ingest API rejects entries with an empty host, and the system hostname is empty")
		}
		c.Host = host
	}
	c.Host = strings.ToValidUTF8(c.Host, string(utf8.RuneError))
	if len(c.Host) > maxHostBytes {
		return fmt.Errorf("host is %d bytes: the ingest API rejects entries over %d", len(c.Host), maxHostBytes)
	}

	if c.Client == nil {
		c.Client = buildClient(c.InsecureSkipVerify, c.SendTimeout)
	}
	return nil
}

// buildClient returns an http.Client with sensible defaults for a log shipper:
// TLS 1.2+, optional skip-verify, bounded timeouts, and CheckRedirect set to
// ErrUseLastResponse so the Bearer token is never replayed to a redirect target.
func buildClient(insecureSkipVerify bool, timeout time.Duration) *http.Client {
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: insecureSkipVerify, //nolint:gosec // Opt-in per Config.InsecureSkipVerify.
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          10,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// state holds fields shared by all Handler instances derived from a single
// New call (via WithAttrs/WithGroup). Counters live here so that metrics
// aggregate across child loggers rather than each With() call starting fresh.
type state struct {
	dropped      atomic.Int64
	sendFailed   atomic.Int64
	encodeFailed atomic.Int64
	closing      atomic.Bool

	// mu serializes Shutdown against in-flight Handle calls.
	// Handle holds a read lock (taken with TryRLock, so it never queues
	// behind Shutdown) for the duration of its closing-check + channel push.
	// Shutdown takes Lock as a barrier to wait for those calls to finish, so
	// no entry can be added to h.ch after close(h.done). This fixes a
	// lost-entry race where a concurrent Handle could push an entry after
	// the drain loop had already emptied the channel.
	mu sync.RWMutex

	// shutdownCtx is written by Shutdown before it starts the barrier
	// goroutine that closes done, and read by the drain branch in loop after
	// receiving from done. The go statement and the close/receive pair
	// provide the happens-before, so no atomic is required for the field.
	shutdownCtx context.Context
}

// Handler implements slog.Handler. It buffers log entries and ships them in
// batches via HTTP POST to the configured ingest endpoint.
type Handler struct {
	cfg       Config
	state     *state
	ch        chan logEntry
	done      chan struct{}
	wg        *sync.WaitGroup
	closeOnce *sync.Once

	// maxRequestBytes is requestByteLimit as it was when New ran.
	maxRequestBytes int

	// withAttrs holds the WithAttrs calls in order, each with the groups open
	// at that call, so its attrs land under those groups and not later ones.
	withAttrs     []attrsInGroups
	withAttrCount int

	// groups is the WithGroup path that record attrs go under.
	groups []string

	// intLogger emits internal diagnostics (send failures) to stderr. It is
	// deliberately NOT slog.Default(), to avoid a feedback loop if callers
	// later replace the default with a logger routed through this shipper.
	intLogger *slog.Logger
}

// attrsInGroups is one WithAttrs call and the groups open when it was made.
type attrsInGroups struct {
	groups []string
	attrs  []slog.Attr
}

type logEntry struct {
	Timestamp time.Time       `json:"timestamp"`
	Level     string          `json:"level"`
	Msg       string          `json:"msg"`
	Service   string          `json:"service"`
	Component string          `json:"component,omitempty"`
	Host      string          `json:"host,omitempty"`
	Source    string          `json:"source,omitempty"`
	Attrs     json.RawMessage `json:"attrs,omitempty"`
}

// New creates and starts a Handler that batches and sends logs in the background.
// It returns an error if Config.Service is empty, if Config.Host is empty and
// the system hostname cannot be resolved, if Service, Component or Host is
// over the ingest API's length limit, or if Config.Endpoint is missing or has
// an unsupported scheme.
func New(cfg Config) (*Handler, error) {
	if err := cfg.setDefaults(); err != nil {
		return nil, err
	}

	h := &Handler{
		cfg:             cfg,
		state:           &state{},
		ch:              make(chan logEntry, cfg.BufferSize),
		done:            make(chan struct{}),
		wg:              &sync.WaitGroup{},
		closeOnce:       &sync.Once{},
		maxRequestBytes: requestByteLimit,
		intLogger:       slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
	h.wg.Add(1)
	go h.loop()
	return h, nil
}

// Enabled returns true if the level is at or above the configured minimum.
func (h *Handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.cfg.MinLevel
}

// Handle converts the slog.Record to a logEntry and pushes it to the channel.
// Entries submitted after Shutdown begins are dropped and counted.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	// Hold the read side of the shutdown barrier for the entire call. This
	// guarantees that either (a) we observe closing=true and drop, or
	// (b) we complete our channel push before Shutdown's Lock can return.
	// Either way, no entry is lost silently after shutdown.
	//
	// Only Shutdown takes the write side, after setting closing, so a failed
	// TryRLock means Shutdown is waiting on the barrier: drop instead of
	// queueing behind it. That keeps Handle from blocking during Shutdown,
	// including a call made from inside a Redact or LogValuer callback.
	if !h.state.mu.TryRLock() {
		h.state.dropped.Add(1)
		return nil
	}
	defer h.state.mu.RUnlock()

	if h.state.closing.Load() {
		h.state.dropped.Add(1)
		return nil
	}

	// slog allows any time and an empty message, but the ingest API rejects
	// the whole batch for an empty message, a zero time and a time outside
	// UTC years 1 to 9998.
	ts := r.Time
	if y := ts.UTC().Year(); ts.IsZero() || y < 1 || y > 9998 {
		ts = time.Now()
	}
	msg := r.Message
	if msg == "" {
		msg = emptyMsgPlaceholder
	}

	entry := logEntry{
		Timestamp: ts,
		Level:     levelString(r.Level),
		Msg:       truncateMsg(msg),
		Service:   h.cfg.Service,
		Component: h.cfg.Component,
		Host:      h.cfg.Host,
	}

	attrs := make(map[string]any, h.withAttrCount+r.NumAttrs())

	// Attrs from WithAttrs, each under the groups open when it was added.
	for _, w := range h.withAttrs {
		for _, a := range w.attrs {
			h.setAttr(attrs, w.groups, a)
		}
	}

	// Record attrs go under every group.
	r.Attrs(func(a slog.Attr) bool {
		h.setAttr(attrs, h.groups, a)
		return true
	})

	// Resolve source from the record's program counter when AddSource is set.
	// (The historical fallback of scraping a *slog.Source from attrs never
	// fires in practice — slog resolves Source via LogValuer into a Group —
	// so it has been removed.)
	if h.cfg.AddSource && r.PC != 0 {
		fs := runtime.CallersFrames([]uintptr{r.PC})
		f, _ := fs.Next()
		entry.Source = shortenSource(fmt.Sprintf("%s:%d", f.File, f.Line))
	}

	if len(attrs) > 0 {
		raw, err := json.Marshal(attrs)
		switch {
		case err != nil:
			// Don't lose the record — ship a stub payload and count the
			// encode failure so it shows up in EncodeFailed(). slog
			// discards Handle errors, so returning one here would be a
			// silent drop.
			h.state.encodeFailed.Add(1)
			entry.Attrs = encodeErrorPayload(err)
		case len(raw) > maxAttrsBytes:
			// The server measures these same bytes and would reject the
			// whole batch; ship the record with a stub instead.
			h.state.encodeFailed.Add(1)
			entry.Attrs = attrsDroppedPayload(len(raw))
		default:
			entry.Attrs = raw
		}
	}

	select {
	case h.ch <- entry:
		return nil
	default:
	}
	if h.cfg.BlockWhenFull {
		// The loop keeps receiving until Shutdown's barrier has passed, which
		// waits for this call, so a push during Shutdown completes too.
		select {
		case h.ch <- entry:
			return nil
		case <-ctx.Done():
		}
	}
	h.state.dropped.Add(1)
	return nil
}

// truncateMsg makes msg valid UTF-8 and caps it at maxMsgBytes (the ingest
// API's per-entry limit), so an oversized message is truncated instead of the
// server rejecting the whole batch. Invalid bytes are replaced before the
// length check: JSON encoding would otherwise turn each one into a 3-byte
// U+FFFD after it, and the server measures the decoded message. The cut backs
// up to a rune boundary so the result stays valid UTF-8.
func truncateMsg(msg string) string {
	msg = strings.ToValidUTF8(msg, string(utf8.RuneError))
	if len(msg) <= maxMsgBytes {
		return msg
	}
	cut := maxMsgBytes - len(truncationSuffix)
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + truncationSuffix
}

// shortenSource makes a file:line source valid UTF-8 and caps it at
// maxSourceBytes, keeping the tail (file name and line), which is the useful
// part of a long build path. The cut moves forward to a rune boundary.
func shortenSource(source string) string {
	source = strings.ToValidUTF8(source, string(utf8.RuneError))
	if len(source) <= maxSourceBytes {
		return source
	}
	cut := len(source) - (maxSourceBytes - len(sourceCutPrefix))
	for cut < len(source) && !utf8.RuneStart(source[cut]) {
		cut++
	}
	return sourceCutPrefix + source[cut:]
}

// encodeErrorPayload builds a JSON object recording that the original attrs
// failed to marshal. Kept as a helper so the format is consistent and the
// error string is safely escaped.
func encodeErrorPayload(err error) json.RawMessage {
	b, mErr := json.Marshal(map[string]string{"_encode_error": err.Error()})
	if mErr != nil {
		// Last resort: a static payload that always encodes cleanly.
		return json.RawMessage(`{"_encode_error":"unrepresentable"}`)
	}
	return b
}

// attrsDroppedPayload builds the stub shipped in place of attrs over
// maxAttrsBytes. It records their encoded size.
func attrsDroppedPayload(size int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"_attrs_dropped_bytes":%d}`, size))
}

// WithAttrs returns a new Handler with the given pre-resolved attributes.
// The returned handler shares the parent's state (counters, channel, goroutine)
// so Dropped/SendFailed/EncodeFailed aggregate across all derived loggers.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	h2 := *h
	h2.withAttrs = append(slices.Clip(h.withAttrs), attrsInGroups{groups: h.groups, attrs: attrs})
	h2.withAttrCount += len(attrs)
	return &h2
}

// WithGroup returns a new Handler with the given group prefix.
// The returned handler shares the parent's state (see WithAttrs).
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	h2 := *h
	h2.groups = append(slices.Clip(h.groups), name)
	return &h2
}

// Dropped returns the number of log entries dropped due to a full buffer or
// submission after shutdown began.
func (h *Handler) Dropped() int64 {
	return h.state.dropped.Load()
}

// SendFailed returns the number of log entries that failed to send due to
// HTTP errors or timeouts. A batch the server rejects with a 4xx (other than
// 401, 408 or 429) is counted here at once; any other failure gets one retry
// on the following flush tick. Entries are counted here and dropped once that
// policy is exhausted, to keep memory bounded. It also counts entries the
// shutdown drain could not send before its context expired, and an entry dropped
// because it would not fit in a request on its own or could not be encoded.
func (h *Handler) SendFailed() int64 {
	return h.state.sendFailed.Load()
}

// EncodeFailed returns the number of log entries whose attrs could not be
// shipped: they failed to JSON-marshal, or their encoded size was over the
// ingest API's 64 KB cap. Those entries still ship, with an "_encode_error"
// or "_attrs_dropped_bytes" stub attr, so the record itself is not lost —
// only the attrs payload is replaced.
func (h *Handler) EncodeFailed() int64 {
	return h.state.encodeFailed.Load()
}

// Shutdown flushes remaining buffered logs and stops the background goroutine.
// It marks the handler as closing (so concurrent Handle calls drop fast),
// records the caller's context for the final drain flush, waits for in-flight
// Handle calls to finish their push, and waits for the drain goroutine to
// finish or the context to expire.
//
// If ctx expires first, Shutdown returns ctx.Err(). That covers a send still
// in flight (bounded by Config.SendTimeout) and a Handle call stuck in user
// code such as Redact or a LogValuer. The drain still runs once that call
// returns, under the first caller's context, so entries it cannot send are
// counted in SendFailed.
//
// Shutdown is safe to call multiple times and from multiple goroutines — only
// the first call performs the close; every call waits for the drain or its
// own context, whichever ends first.
func (h *Handler) Shutdown(ctx context.Context) error {
	h.closeOnce.Do(func() {
		// Flip the fast-path flag first so new Handle callers drop.
		h.state.closing.Store(true)
		h.state.shutdownCtx = ctx

		// Write-lock the barrier: Lock blocks until every in-flight Handle
		// call has released its read lock, so close(h.done) cannot race with
		// an enqueue that the drain loop would never see. It runs in its own
		// goroutine because a Handle call can stay in user code indefinitely,
		// and every caller must be able to return when its context expires.
		go func() {
			h.state.mu.Lock()
			h.state.mu.Unlock() //nolint:staticcheck,gocritic // Intentional Lock+Unlock used as a barrier.
			close(h.done)
		}()
	})

	finished := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(finished)
	}()

	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Handler) loop() {
	defer h.wg.Done()

	// batch holds entries encoded once, when received; batchBytes is the size
	// of the request body they would make now.
	batch := make([]json.RawMessage, 0, h.cfg.BatchSize)
	batchBytes := emptyRequestBytes
	// retry holds a single previous batch that failed with a retryable error.
	// It is resent on its own at the next flush, never combined with new
	// entries, so no request holds more than BatchSize entries or
	// maxRequestBytes. If the resend fails too, it is counted as SendFailed
	// and dropped, keeping retained memory bounded to ~2 × BatchSize.
	var retry []json.RawMessage
	ticker := time.NewTicker(h.cfg.FlushPeriod)
	defer ticker.Stop()

	warn := func(err error, n int, wasRetry, willRetry bool) {
		h.intLogger.Warn("logshipper send failed",
			"error", err,
			"batch_size", n,
			"retry", wasRetry,
			"will_retry", willRetry,
		)
	}

	// draining is set for the final flushes, which have no later flush to
	// retry in.
	draining := false

	flush := func(ctx context.Context) {
		endpointFailing := false
		if len(retry) > 0 {
			if err := h.send(ctx, retry); err != nil {
				warn(err, len(retry), true, false)
				h.state.sendFailed.Add(int64(len(retry)))
				endpointFailing = retryable(err)
			}
			retry = nil
		}
		if len(batch) == 0 {
			return
		}
		if endpointFailing && !draining {
			// A second send would hold the loop for another SendTimeout
			// while h.ch fills, so batch waits for the next flush instead.
			retry = append([]json.RawMessage(nil), batch...)
		} else if err := h.send(ctx, batch); err != nil {
			willRetry := retryable(err)
			warn(err, len(batch), false, willRetry)
			if willRetry {
				// Copy so the backing array of batch can be reused.
				retry = append([]json.RawMessage(nil), batch...)
			} else {
				// A rejection that a resend would get again.
				h.state.sendFailed.Add(int64(len(batch)))
			}
		}
		batch = batch[:0]
		batchBytes = emptyRequestBytes
	}

	// add encodes entry and appends it to batch. It flushes first if the
	// entry would take the request past maxRequestBytes, and after if the
	// batch has reached BatchSize.
	add := func(ctx context.Context, entry logEntry) {
		raw, err := json.Marshal(entry)
		if err != nil {
			// Not expected: Handle leaves nothing in an entry that fails.
			h.state.sendFailed.Add(1)
			h.intLogger.Warn("logshipper dropped an entry it could not encode", "error", err)
			return
		}
		if emptyRequestBytes+len(raw) > h.maxRequestBytes {
			h.state.sendFailed.Add(1)
			h.intLogger.Warn("logshipper dropped an entry too large for one request",
				"entry_bytes", len(raw),
				"limit_bytes", h.maxRequestBytes,
			)
			return
		}
		if len(batch) > 0 && batchBytes+1+len(raw) > h.maxRequestBytes {
			flush(ctx)
		}
		if len(batch) > 0 {
			batchBytes++ // The comma before this entry.
		}
		batch = append(batch, raw)
		batchBytes += len(raw)
		if len(batch) >= h.cfg.BatchSize {
			flush(ctx)
		}
	}

	// drain sends what is left after Shutdown in chunks of at most BatchSize,
	// under the Shutdown context. Once that context expires nothing more is
	// sent, and every unsent entry is counted in SendFailed. No Handle call
	// can push after done is closed, so len(h.ch) is final here.
	drain := func() {
		draining = true
		ctx := h.state.shutdownCtx
		if ctx == nil {
			ctx = context.Background()
		}
		for {
			if ctx.Err() != nil {
				unsent := len(batch) + len(retry) + len(h.ch)
				h.state.sendFailed.Add(int64(unsent))
				h.intLogger.Warn("logshipper shutdown context expired before the drain finished",
					"error", ctx.Err(),
					"unsent", unsent,
				)
				return
			}
			select {
			case entry := <-h.ch:
				add(ctx, entry)
			default:
				flush(ctx)
				// A batch that failed in the final flush has no later
				// flush to be retried in. Count it as failed so the
				// caller's SendFailed() reflects reality.
				h.state.sendFailed.Add(int64(len(retry)))
				return
			}
		}
	}

	for {
		// Once done is closed, drain under the Shutdown context instead of
		// taking more entries on the normal path, whose sends that context
		// does not bound.
		select {
		case <-h.done:
			drain()
			return
		default:
		}

		select {
		case entry := <-h.ch:
			add(context.Background(), entry)
		case <-ticker.C:
			flush(context.Background())
		case <-h.done:
			// Handled at the top of the loop.
		}
	}
}

// send posts entries, each already encoded, as one ingest request.
func (h *Handler) send(ctx context.Context, entries []json.RawMessage) error {
	ctx, cancel := context.WithTimeout(ctx, h.cfg.SendTimeout)
	defer cancel()

	size := emptyRequestBytes + len(entries) - 1
	for _, e := range entries {
		size += len(e)
	}
	body := bytes.NewBuffer(make([]byte, 0, size))
	body.WriteString(requestPrefix)
	for i, e := range entries {
		if i > 0 {
			body.WriteByte(',')
		}
		body.Write(e)
	}
	body.WriteString(requestSuffix)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.cfg.Endpoint, body)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(h.cfg.APIKey))

	resp, err := h.cfg.Client.Do(req)
	if err != nil {
		return fmt.Errorf("send batch: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // Response body close error is not actionable.

	// Only 2xx is a delivery. The built-in client does not follow redirects,
	// so a 3xx means the entries never reached the ingest API.
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &statusError{code: resp.StatusCode, body: body}
	}
	_, _ = io.Copy(io.Discard, resp.Body) // Drain body to allow connection reuse.
	return nil
}

// statusError is a non-2xx answer from the ingest API.
type statusError struct {
	code int
	body []byte
}

func (e *statusError) Error() string {
	return fmt.Sprintf("ingest API returned %d: %s", e.code, e.body)
}

// retryable reports whether a failed send is worth its one retry. A 4xx other
// than 401, 408 and 429 means the server rejected this payload, and a resend
// gets the same answer. A 401 is retried because the ingest auth middleware
// also answers 401 when the API key lookup itself fails, as it does during a
// database failover. Network errors, timeouts and every other status are
// retried.
func retryable(err error) bool {
	var se *statusError
	if !errors.As(err, &se) {
		return true
	}
	switch se.code {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return se.code < http.StatusBadRequest || se.code >= http.StatusInternalServerError
}

func (h *Handler) setAttr(m map[string]any, groups []string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}

	// The group maps along the path are created only once there is a value
	// to store, so a group with no attrs is not emitted.
	if a.Value.Kind() == slog.KindGroup {
		// An inline group's attrs belong to the enclosing level.
		if a.Key != "" {
			// Clip so the append never writes into the caller's slice.
			groups = append(groups[:len(groups):len(groups)], a.Key)
		}
		for _, ga := range a.Value.Group() {
			h.setAttr(m, groups, ga)
		}
		return
	}

	var v any
	if a.Value.Kind() == slog.KindDuration {
		v = a.Value.Duration().String()
	} else {
		v = a.Value.Any()
		// fmt.Sprint calls Error()/String() and recovers when the method
		// panics on a nil receiver, so a nil *url.URL cannot crash the caller.
		if _, ok := v.(error); ok {
			v = fmt.Sprint(v)
		} else if _, ok := v.(json.Marshaler); !ok {
			// Use String() for fmt.Stringer types that don't implement
			// json.Marshaler, so *url.URL, *regexp.Regexp etc. serialize readably.
			if _, ok := v.(fmt.Stringer); ok {
				v = fmt.Sprint(v)
			}
		}
	}

	if h.cfg.Redact != nil {
		v = h.cfg.Redact(a.Key, v)
		if v == nil {
			return
		}
	}

	if h.cfg.MaxAttrBytes > 0 {
		if s, ok := v.(string); ok && len(s) > h.cfg.MaxAttrBytes {
			v = s[:h.cfg.MaxAttrBytes] + truncationSuffix
		}
	}
	target := groupMap(m, groups)
	if sub, ok := target[a.Key].(attrGroup); ok {
		sub[groupValueKey] = v
		return
	}
	target[a.Key] = v
}

// attrGroup is a group's attrs. Its own type keeps it apart from a
// map[string]any attr value, which belongs to the caller and must not be
// written to.
type attrGroup map[string]any

// groupValueKey holds a value whose key is also a group, inside that group:
// one JSON key cannot be both.
const groupValueKey = "_value"

// groupMap returns the map at the group path below m, creating the maps on
// the path as needed. A value already at a key on the path moves into the new
// group under groupValueKey.
func groupMap(m map[string]any, groups []string) map[string]any {
	for _, g := range groups {
		sub, ok := m[g].(attrGroup)
		if !ok {
			sub = make(attrGroup)
			if v, exists := m[g]; exists {
				sub[groupValueKey] = v
			}
			m[g] = sub
		}
		m = sub
	}
	return m
}
