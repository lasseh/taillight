package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/textproto"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lasseh/taillight/internal/metrics"
	"github.com/lasseh/taillight/internal/model"
	"github.com/sony/gobreaker/v2"
)

// retrySchedule is the bounded backoff applied to delivery failures.
// Four attempts total: 5s, 30s, 2m, 10m. After the last delay expires and
// the final attempt still fails, the notification is abandoned.
var retrySchedule = []time.Duration{
	5 * time.Second,
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
}

// dispatchJob is a unit of work for a dispatch worker.
type dispatchJob struct {
	rule     Rule
	channels []Channel
	payload  Payload
}

// breakerEntry wraps a circuit breaker with a last-used timestamp for TTL eviction.
type breakerEntry struct {
	cb       *gobreaker.CircuitBreaker[SendResult]
	lastUsed time.Time
}

// Engine is the central notification orchestrator.
type Engine struct {
	store       Store
	backends    map[ChannelType]Notifier
	channels    []Channel
	rules       []Rule
	cacheMu     sync.RWMutex
	suppressor  *Suppressor
	rateLimiter *PerKeyLimiter
	breakers    map[int64]*breakerEntry
	breakerMu   sync.Mutex
	held        map[int64]*heldAlerts // by channel; present while a sender runs
	waiting     map[int64]int         // alerts per channel that wait for a retry
	heldMu      sync.Mutex
	dispatchCh  chan dispatchJob
	logger      *slog.Logger
	cfg         Config
	wg          sync.WaitGroup
	cancel      context.CancelFunc
}

// NewEngine creates a new notification engine.
func NewEngine(store Store, cfg Config, logger *slog.Logger) *Engine {
	e := &Engine{
		store:       store,
		backends:    make(map[ChannelType]Notifier),
		rateLimiter: NewPerKeyLimiter(),
		breakers:    make(map[int64]*breakerEntry),
		held:        make(map[int64]*heldAlerts),
		waiting:     make(map[int64]int),
		dispatchCh:  make(chan dispatchJob, cfg.DispatchBuffer),
		logger:      logger.With("component", "notification-engine"),
		cfg:         cfg,
	}

	e.suppressor = NewSuppressor(e.onFlush)
	return e
}

// RegisterBackend registers a notification backend for a channel type.
func (e *Engine) RegisterBackend(t ChannelType, n Notifier) {
	e.backends[t] = n
}

// Start launches the engine's background goroutines.
func (e *Engine) Start(ctx context.Context) {
	ctx, e.cancel = context.WithCancel(ctx)

	// Initial cache load.
	if err := e.refreshCache(ctx); err != nil {
		e.logger.Error("initial cache load failed", "err", err)
	}

	// Rule/channel refresh goroutine.
	e.wg.Go(func() {
		ticker := time.NewTicker(e.cfg.RuleRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := e.refreshCache(ctx); err != nil {
					e.logger.Warn("cache refresh failed", "err", err)
				}
			}
		}
	})

	// Breaker eviction goroutine.
	e.wg.Go(func() {
		ticker := time.NewTicker(limiterEvictInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.evictStaleBreakers()
			}
		}
	})

	// Dispatch workers.
	for range e.cfg.DispatchWorkers {
		e.wg.Go(func() {
			e.dispatchWorker(ctx)
		})
	}

	e.logger.Info("notification engine started",
		"workers", e.cfg.DispatchWorkers,
		"default_silence", e.cfg.DefaultSilence,
		"default_silence_max", e.cfg.DefaultSilenceMax,
		"default_coalesce", e.cfg.DefaultCoalesce,
	)
}

// Shutdown stops the engine and waits for in-flight dispatches to complete.
// If the context deadline is reached, shutdown returns the context error.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.suppressor.Stop()
	e.rateLimiter.Stop()
	if e.cancel != nil {
		e.cancel()
	}
	close(e.dispatchCh)

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		e.logger.Info("notification engine stopped")
		return nil
	case <-ctx.Done():
		e.logger.Warn("notification engine shutdown timed out")
		return ctx.Err()
	}
}

// handleEvent is the shared rule fan-in: it walks the rule cache, evaluates
// the rule's match for this event kind, and records matches with the
// suppressor. The three Handle*Event methods differ only in the bits passed
// here — match/groupKey functions, the payload timestamp source (applog uses
// the event's own Timestamp, srvlog/netlog use ReceivedAt), and which Payload
// event field to attach — so the orchestration lives in exactly one place and
// is testable through one path.
func handleEvent[E any](
	e *Engine,
	kind EventKind,
	event E,
	matches func(Rule, E) bool,
	groupKey func(Rule, E) string,
	timestamp time.Time,
	attach func(*Payload, E),
) {
	e.cacheMu.RLock()
	rules := e.rules
	e.cacheMu.RUnlock()

	for _, r := range rules {
		if !r.Enabled || r.EventKind != kind {
			continue
		}
		metrics.NotifRulesEvaluatedTotal.Inc()

		if !matches(r, event) {
			continue
		}
		metrics.NotifRulesMatchedTotal.Inc()

		payload := Payload{
			Kind:       kind,
			RuleName:   r.Name,
			Timestamp:  timestamp,
			EventCount: 1,
		}
		attach(&payload, event)

		silence, silenceMax, coalesce := e.windowsFor(r)
		e.suppressor.Record(r.ID, groupKey(r, event), silence, silenceMax, coalesce, payload)
	}
}

// HandleSrvlogEvent evaluates all srvlog rules against the event.
func (e *Engine) HandleSrvlogEvent(event model.SrvlogEvent) {
	handleEvent(e, EventKindSrvlog, event,
		Rule.MatchesSrvlog, Rule.GroupKeyFromSrvlog, event.ReceivedAt,
		func(p *Payload, ev model.SrvlogEvent) { p.SrvlogEvent = &ev })
}

// HandleNetlogEvent evaluates all netlog rules against the event.
func (e *Engine) HandleNetlogEvent(event model.NetlogEvent) {
	handleEvent(e, EventKindNetlog, event,
		Rule.MatchesNetlog, Rule.GroupKeyFromNetlog, event.ReceivedAt,
		func(p *Payload, ev model.NetlogEvent) { p.NetlogEvent = &ev })
}

// HandleAppLogEvent evaluates all applog rules against the event.
func (e *Engine) HandleAppLogEvent(event model.AppLogEvent) {
	handleEvent(e, EventKindAppLog, event,
		Rule.MatchesAppLog, Rule.GroupKeyFromAppLog, event.Timestamp,
		func(p *Payload, ev model.AppLogEvent) { p.AppLogEvent = &ev })
}

// windowsFor resolves the silence/silenceMax/coalesce durations for a rule,
// falling back to engine defaults when the rule leaves a field unset.
func (e *Engine) windowsFor(r Rule) (silence, silenceMax, coalesce time.Duration) {
	silence = r.Silence()
	if silence <= 0 {
		silence = e.cfg.DefaultSilence
	}
	silenceMax = r.SilenceMax()
	if silenceMax <= 0 {
		silenceMax = e.cfg.DefaultSilenceMax
	}
	coalesce = r.Coalesce()
	if coalesce <= 0 {
		coalesce = e.cfg.DefaultCoalesce
	}
	return silence, silenceMax, coalesce
}

// SendTestNotification sends a test notification to a channel, bypassing suppression.
func (e *Engine) SendTestNotification(ctx context.Context, ch Channel) (SendResult, error) {
	backend, ok := e.backends[ch.Type]
	if !ok {
		return SendResult{}, fmt.Errorf("no backend registered for channel type %q", ch.Type)
	}

	payload := Payload{
		Kind:       EventKindSrvlog,
		RuleName:   "test",
		Timestamp:  time.Now(),
		EventCount: 1,
		SrvlogEvent: &model.SrvlogEvent{
			ReceivedAt:    time.Now(),
			Hostname:      "test.example.com",
			Programname:   "taillight",
			Severity:      6,
			SeverityLabel: "info",
			Facility:      1,
			FacilityLabel: "user",
			Message:       "This is a test notification from Taillight",
		},
	}

	result := backend.Send(ctx, ch, payload)
	return result, nil
}

// SendAnalysisReport dispatches a completed analysis report to one or more
// channels. Unlike SrvlogEvent / NetlogEvent / AppLogEvent (which fan out via
// rule matching), an analysis report's audience is decided by the caller —
// either a config-driven recipient list (tracer scope today) or a future
// rule-engine pass on the report's feed/prompt_mode. The engine just
// dispatches; suppression/coalescing doesn't apply since reports already
// arrive at human-meaningful cadences.
func (e *Engine) SendAnalysisReport(ctx context.Context, report model.AnalysisReport, channels []Channel) {
	if len(channels) == 0 {
		return
	}
	payload := Payload{
		Kind:           EventKindAnalysis,
		RuleName:       report.Slug,
		Timestamp:      time.Now(),
		EventCount:     1,
		AnalysisReport: &report,
	}
	rule := Rule{Name: report.Slug}
	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}
		e.safeSendToChannel(ctx, rule, ch, payload) //nolint:errcheck // sendWithRetry logs every attempt
	}
}

// SendSummary dispatches a summary report to the specified channels.
func (e *Engine) SendSummary(ctx context.Context, report SummaryReport, channelIDs []int64) error {
	e.cacheMu.RLock()
	channels := e.resolveChannels(channelIDs)
	e.cacheMu.RUnlock()

	channels = slices.DeleteFunc(channels, func(ch Channel) bool { return !ch.Enabled })
	if len(channels) == 0 {
		return errors.New("no enabled channel")
	}

	payload := Payload{
		Kind:          "summary",
		RuleName:      report.Schedule.Name,
		Timestamp:     time.Now(),
		SummaryReport: &report,
	}

	// Send to the channels side by side: one that is down retries for minutes.
	rule := Rule{Name: report.Schedule.Name}
	errs := make([]error, len(channels))
	var wg sync.WaitGroup
	for i, ch := range channels {
		wg.Go(func() {
			if err := e.safeSendToChannel(ctx, rule, ch, payload); err != nil {
				errs[i] = fmt.Errorf("channel %q: %w", ch.Name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// ValidateChannel validates a channel's config against its backend.
func (e *Engine) ValidateChannel(ch Channel) error {
	backend, ok := e.backends[ch.Type]
	if !ok {
		return fmt.Errorf("unknown channel type %q (registered types: %s)", ch.Type, e.registeredTypes())
	}
	return backend.Validate(ch)
}

// registeredTypes returns a sorted, comma-separated list of registered channel
// types. Used for friendlier error messages.
func (e *Engine) registeredTypes() string {
	types := make([]string, 0, len(e.backends))
	for t := range e.backends {
		types = append(types, string(t))
	}
	sort.Strings(types)
	return strings.Join(types, ", ")
}

// onFlush is the callback from the Suppressor when a fingerprint decides
// to emit a notification. The payload's IsDigest and EventCount are already set.
func (e *Engine) onFlush(ruleID int64, groupKey string, payload Payload) {
	e.cacheMu.RLock()
	var rule Rule
	for _, r := range e.rules {
		if r.ID == ruleID {
			rule = r
			break
		}
	}
	channels := e.resolveChannels(rule.ChannelIDs)
	e.cacheMu.RUnlock()

	if len(channels) == 0 {
		e.logger.Warn("no channels for rule", "rule_id", ruleID, "group_key", groupKey)
		return
	}

	kind := "alert"
	if payload.IsDigest {
		kind = "digest"
	}
	e.logger.Debug("notification flush",
		"rule_id", ruleID,
		"group_key", groupKey,
		"kind", kind,
		"count", payload.EventCount,
	)

	select {
	case e.dispatchCh <- dispatchJob{rule: rule, channels: channels, payload: payload}:
		metrics.NotifDispatchedTotal.Inc()
		metrics.NotifDispatchQueueLen.Set(float64(len(e.dispatchCh)))
	default:
		metrics.NotifSuppressedTotal.WithLabelValues("queue_full").Inc()
		e.logger.Warn("dispatch queue full, dropping notification", "rule_id", ruleID)
	}
}

// dispatchWorker processes jobs from the dispatch channel. Each channel's
// delivery (including its multi-minute retry backoff) runs on its own tracked
// goroutine rather than inline, so a slow or failing channel cannot occupy the
// worker, delay sibling channels in the same job, or — by holding the worker —
// cause onFlush to drop new alerts at the queue-full arm. The number of these
// goroutines is bounded per channel by maxWaitingAlerts; on shutdown
// e.cancel() aborts their backoff and Shutdown's wg.Wait() drains them.
func (e *Engine) dispatchWorker(ctx context.Context) {
	for job := range e.dispatchCh {
		for _, ch := range job.channels {
			if !ch.Enabled {
				continue
			}
			e.wg.Go(func() {
				e.safeSendToChannel(ctx, job.rule, ch, job.payload) //nolint:errcheck // sendWithRetry logs every attempt
			})
		}
	}
}

// safeSendToChannel wraps sendWithRetry with panic recovery so that a
// malformed template or nil-pointer dereference cannot kill a dispatch worker.
func (e *Engine) safeSendToChannel(ctx context.Context, rule Rule, ch Channel, payload Payload) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e.logger.Error("dispatch worker recovered from panic",
				"channel_id", ch.ID,
				"rule_id", rule.ID,
				"panic", fmt.Sprintf("%v", r),
			)
			err = errors.New("send panicked")
		}
	}()
	return e.sendWithRetry(ctx, rule, ch, payload)
}

// sendWithRetry attempts delivery, and on failure retries per retrySchedule.
// Every attempt is logged to notification_log so operators can see the full
// retry chain. The final outcome is counted in NotifSendAttemptsTotal, and the
// error is nil once the notification is delivered.
func (e *Engine) sendWithRetry(ctx context.Context, rule Rule, ch Channel, payload Payload) error {
	// Gate the rate limiter once per notification — not per retry attempt — so a
	// transient backend outage keeps its full retry budget and the circuit
	// breaker can accumulate the consecutive failures it needs to trip. Charging
	// a token per attempt would abandon alerts on low-burst channels (e.g. email,
	// burst 2) after only two real failures (audit M3).
	//
	// Summaries and analysis reports come on a schedule, not from a sender, so
	// alerts must not use up their budget.
	isAlert := payload.SummaryReport == nil && payload.AnalysisReport == nil
	if isAlert && !e.rateLimiter.Allow(ch.ID, ch.Type) {
		reason := "rate limited"
		e.recordLog(ctx, rule, ch, payload, "suppressed", &reason, SendResult{}, 1)
		e.hold(ctx, rule, ch, payload, "rate_limit")
		return errors.New(reason)
	}

	maxAttempts := len(retrySchedule) + 1
	waiting := false // in one of the channel's places for alerts that retry
	defer func() {
		if waiting {
			e.stopWaiting(ch.ID)
		}
	}()

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		status, result := e.attemptSend(ctx, rule, ch, payload)

		switch status {
		case attemptSuccess:
			outcome := "first_try"
			if attempt > 1 {
				outcome = "retry_success"
			}
			metrics.NotifSendAttemptsTotal.WithLabelValues(outcome).Inc()
			e.recordLog(ctx, rule, ch, payload, "sent", nil, result, attempt)
			return nil

		case attemptFailed, attemptSuppressed:
			// Log this attempt, then either retry or give up. An open breaker
			// uses up a retry step like a failure does: the schedule outlasts
			// the time the breaker stays open, so an alert that waits is
			// delivered once the channel is back.
			e.recordFailure(ctx, rule, ch, payload, status, result, attempt)

			// The destination refused this payload; resending it would get
			// the same answer.
			if errors.Is(result.Error, ErrPayloadRejected) {
				metrics.NotifSendAttemptsTotal.WithLabelValues("retry_exhausted").Inc()
				e.logger.Warn("notification payload rejected by channel",
					"channel_id", ch.ID,
					"rule_id", rule.ID,
					"err", result.Error,
				)
				return result.Error
			}

			if attempt >= maxAttempts {
				outcome := "retry_exhausted"
				if status == attemptSuppressed {
					outcome = "suppressed"
					metrics.NotifSuppressedTotal.WithLabelValues("circuit_breaker").Inc()
				}
				metrics.NotifSendAttemptsTotal.WithLabelValues(outcome).Inc()
				e.logger.Warn("notification send exhausted retries",
					"channel_id", ch.ID,
					"rule_id", rule.ID,
					"attempts", attempt,
					"err", result.Error,
				)
				return result.Error
			}

			if isAlert && attempt == 1 {
				if waiting = e.startWaiting(ch.ID); !waiting {
					e.hold(ctx, rule, ch, payload, "retry_queue_full")
					return result.Error
				}
			}

			delay := retrySchedule[attempt-1]
			e.logger.Debug("notification send failed, scheduling retry",
				"channel_id", ch.ID,
				"rule_id", rule.ID,
				"attempt", attempt,
				"delay", delay,
				"err", result.Error,
			)
			select {
			case <-ctx.Done():
				return result.Error
			case <-time.After(delay):
			}
		}
	}
	return nil // not reached: the last attempt returns above
}

type attemptStatus int

const (
	attemptSuccess attemptStatus = iota
	attemptFailed
	attemptSuppressed
)

// attemptSend does one delivery attempt through the rate limiter + circuit
// breaker + backend. The caller decides whether to retry.
func (e *Engine) attemptSend(ctx context.Context, rule Rule, ch Channel, payload Payload) (attemptStatus, SendResult) {
	backend, ok := e.backends[ch.Type]
	if !ok {
		e.logger.Error("no backend for channel type", "type", ch.Type)
		return attemptFailed, SendResult{Error: fmt.Errorf("no backend for type %q", ch.Type)}
	}

	cb := e.getOrCreateBreaker(ch.ID, ch.Name)
	sendCtx, cancel := context.WithTimeout(ctx, e.cfg.SendTimeout)
	defer cancel()

	result, cbErr := cb.Execute(func() (SendResult, error) {
		r := backend.Send(sendCtx, ch, payload)
		if !r.Success {
			return r, r.Error
		}
		return r, nil
	})

	if cbErr != nil {
		if cb.State() == gobreaker.StateOpen {
			metrics.NotifSentTotal.WithLabelValues(string(ch.Type), "failed").Inc()
			e.logger.Warn("circuit breaker open",
				"channel_id", ch.ID, "rule_id", rule.ID)
			return attemptSuppressed, SendResult{
				Error:      fmt.Errorf("circuit breaker open: %w", cbErr),
				StatusCode: result.StatusCode,
				Duration:   result.Duration,
			}
		}
		metrics.NotifSentTotal.WithLabelValues(string(ch.Type), "failed").Inc()
		result.Error = cbErr
		return attemptFailed, result
	}

	metrics.NotifSentTotal.WithLabelValues(string(ch.Type), "success").Inc()
	metrics.NotifSendDuration.Observe(result.Duration.Seconds())
	return attemptSuccess, result
}

// recordFailure writes the notification_log row for a failed attempt, and the
// full error to the server log: every read user can see the row, and the error
// can name internal hosts and addresses.
func (e *Engine) recordFailure(ctx context.Context, rule Rule, ch Channel, payload Payload, status attemptStatus, result SendResult, attempt int) {
	logStatus := "failed"
	if status == attemptSuppressed {
		logStatus = "suppressed"
	}
	reason := failureReason(result)
	e.logger.Warn("notification attempt failed",
		"channel_id", ch.ID, "rule_id", rule.ID, "attempt", attempt, "reason", reason, "err", result.Error)
	e.recordLog(ctx, rule, ch, payload, logStatus, &reason, result, attempt)
}

// failureReason describes a failed attempt without naming hosts or addresses.
func failureReason(result SendResult) string {
	var (
		smtpErr *textproto.Error
		dnsErr  *net.DNSError
		netErr  net.Error
		opErr   *net.OpError
	)
	err := result.Error
	switch {
	case errors.Is(err, gobreaker.ErrOpenState), errors.Is(err, gobreaker.ErrTooManyRequests):
		return "circuit breaker open"
	case errors.As(err, &smtpErr):
		return fmt.Sprintf("mail server answered %d", smtpErr.Code)
	case result.StatusCode != 0:
		return fmt.Sprintf("destination answered %d", result.StatusCode)
	case errors.Is(err, ErrPayloadRejected):
		return "the template failed on this event"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	case errors.As(err, &dnsErr):
		return "host name could not be resolved"
	case errors.As(err, &opErr):
		return "connection failed"
	default:
		return "delivery failed, see the server log"
	}
}

// recordLog writes one notification_log row for a single attempt.
func (e *Engine) recordLog(
	ctx context.Context,
	rule Rule, ch Channel, payload Payload,
	status string, reason *string,
	result SendResult,
	_ int,
) {
	logPayload, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		e.logger.Warn("failed to marshal notification payload", "rule_id", rule.ID, "err", marshalErr)
	}

	var eventID int64
	switch {
	case payload.SrvlogEvent != nil:
		eventID = payload.SrvlogEvent.ID
	case payload.NetlogEvent != nil:
		eventID = payload.NetlogEvent.ID
	case payload.AppLogEvent != nil:
		eventID = payload.AppLogEvent.ID
	case payload.AnalysisReport != nil:
		eventID = payload.AnalysisReport.ID
	}

	// The audit row must survive shutdown: a send that completes after the
	// engine context is cancelled (e.g. an SMTP conversation that ignores ctx
	// post-dial) would otherwise lose its log row to context.Canceled. Detach
	// from cancellation with a short bounded timeout, mirroring the durability
	// pattern in worker/analysis.go (audit N7).
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.store.InsertNotificationLog(logCtx, LogEntry{
		RuleID:     rule.ID,
		ChannelID:  ch.ID,
		EventKind:  string(payload.Kind),
		EventID:    eventID,
		Status:     status,
		Reason:     reason,
		EventCount: payload.EventCount,
		StatusCode: optionalInt(result.StatusCode),
		DurationMS: int(result.Duration.Milliseconds()),
		Payload:    logPayload,
	}); err != nil {
		e.logger.Warn("failed to insert notification log",
			"rule_id", rule.ID, "channel_id", ch.ID, "err", err)
	}
}

// refreshCache reloads rules and channels from the store.
func (e *Engine) refreshCache(ctx context.Context) error {
	rules, err := e.store.ListNotificationRules(ctx)
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}

	channels, err := e.store.ListNotificationChannels(ctx)
	if err != nil {
		return fmt.Errorf("load channels: %w", err)
	}

	e.cacheMu.Lock()
	e.rules = rules
	e.channels = channels
	e.cacheMu.Unlock()

	return nil
}

// resolveChannels maps channel IDs to Channel objects from the cache.
func (e *Engine) resolveChannels(ids []int64) []Channel {
	idSet := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		idSet[id] = struct{}{}
	}

	var result []Channel
	for _, ch := range e.channels {
		if _, ok := idSet[ch.ID]; ok {
			result = append(result, ch)
		}
	}
	return result
}

// getOrCreateBreaker returns the circuit breaker for a channel, creating one if needed.
func (e *Engine) getOrCreateBreaker(channelID int64, channelName string) *gobreaker.CircuitBreaker[SendResult] {
	now := time.Now()

	e.breakerMu.Lock()
	defer e.breakerMu.Unlock()

	if entry, ok := e.breakers[channelID]; ok {
		entry.lastUsed = now
		return entry.cb
	}

	idLabel := strconv.FormatInt(channelID, 10)
	cb := gobreaker.NewCircuitBreaker[SendResult](gobreaker.Settings{
		Name:        fmt.Sprintf("notif-channel-%d-%s", channelID, channelName),
		MaxRequests: 2,
		Interval:    60 * time.Second,
		Timeout:     60 * time.Second,
		ReadyToTrip: func(counts gobreaker.Counts) bool {
			return counts.ConsecutiveFailures >= 5
		},
		// A refused payload says nothing about the channel's health, so it
		// must not open the breaker for every other alert on the channel.
		IsExcluded: func(err error) bool {
			return errors.Is(err, ErrPayloadRejected)
		},
		OnStateChange: func(_ string, _, to gobreaker.State) {
			metrics.NotifBreakerState.WithLabelValues(idLabel, channelName).Set(breakerStateValue(to))
			metrics.NotifBreakerTransitionsTotal.WithLabelValues(idLabel, channelName, to.String()).Inc()
		},
	})
	e.breakers[channelID] = &breakerEntry{cb: cb, lastUsed: now}
	return cb
}

// evictStaleBreakers removes circuit breakers that haven't been used recently.
func (e *Engine) evictStaleBreakers() {
	e.evictStaleBreakersAsOf(time.Now(), limiterTTL)
}

// evictStaleBreakersAsOf is the pure eviction step behind the breaker-eviction
// timer — an internal seam so the policy is testable without a real ticker.
func (e *Engine) evictStaleBreakersAsOf(now time.Time, ttl time.Duration) {
	e.breakerMu.Lock()
	defer e.breakerMu.Unlock()
	for id, entry := range e.breakers {
		if now.Sub(entry.lastUsed) > ttl {
			delete(e.breakers, id)
		}
	}
}

func optionalInt(v int) *int {
	if v == 0 {
		return nil
	}
	return &v
}

// breakerStateValue maps a circuit-breaker state to its gauge value.
func breakerStateValue(s gobreaker.State) float64 {
	switch s {
	case gobreaker.StateHalfOpen:
		return 1
	case gobreaker.StateOpen:
		return 2
	case gobreaker.StateClosed:
		return 0
	default:
		return 0
	}
}
