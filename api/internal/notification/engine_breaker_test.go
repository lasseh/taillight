package notification

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// outageBackend fails every send until the outage has lasted down.
type outageBackend struct {
	start     time.Time
	down      time.Duration
	delivered atomic.Int64
}

func (b *outageBackend) Send(context.Context, Channel, Payload) SendResult {
	if time.Since(b.start) >= b.down {
		b.delivered.Add(1)
		return SendResult{Success: true, StatusCode: 200}
	}
	return SendResult{StatusCode: 503, Error: errors.New("down")}
}

func (b *outageBackend) Validate(Channel) error { return nil }

// TestSendWithRetry_OpenBreakerKeepsWaitingAlerts runs the real retry schedule
// and breaker against a 40 second outage. Three alerts fail often enough to
// open the breaker, and all of them must still arrive afterwards.
func TestSendWithRetry_OpenBreakerKeepsWaitingAlerts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &fakeStore{}
		backend := &outageBackend{start: time.Now(), down: 40 * time.Second}
		e := newTestEngine(store, backend)
		defer e.suppressor.Stop()
		defer e.rateLimiter.Stop()

		ch := Channel{ID: 51, Name: "w-outage", Type: ChannelTypeWebhook, Enabled: true}
		for i := range int64(3) {
			go e.sendWithRetry(t.Context(), Rule{ID: i + 1, Name: "r"}, ch, Payload{Kind: EventKindSrvlog, EventCount: 1}) //nolint:errcheck // the log entries are asserted
		}
		time.Sleep(20 * time.Minute)

		if got := backend.delivered.Load(); got != 3 {
			t.Errorf("delivered %d of 3 alerts after the outage", got)
		}
		opened := false
		for _, entry := range store.snapshot() {
			opened = opened || entry.Status == "suppressed"
		}
		if !opened {
			t.Error("the breaker never opened, so the test does not cover it")
		}
	})
}

// TestAttemptSend_OpenBreakerSuppressesWithoutBackend drives a channel past the
// breaker trip threshold and asserts the next attempt short-circuits to
// attemptSuppressed without touching the backend (audit N9).
func TestAttemptSend_OpenBreakerSuppressesWithoutBackend(t *testing.T) {
	store := &fakeStore{}
	backend := &failingBackend{successAfter: 1000} // never succeeds
	e := newTestEngine(store, backend)
	defer e.rateLimiter.Stop()

	rule := Rule{ID: 1, Name: "r1"}
	ch := Channel{ID: 50, Name: "w-open", Type: ChannelTypeWebhook, Enabled: true}
	payload := Payload{Kind: EventKindSrvlog, EventCount: 1}

	// Drive failures until the breaker trips (it opens on the failure that
	// pushes ConsecutiveFailures to the threshold, so that call still hits the
	// backend and reports suppressed).
	tripped := false
	for i := 1; i <= 10; i++ {
		status, _ := e.attemptSend(context.Background(), rule, ch, payload)
		if status == attemptSuppressed {
			tripped = true
			break
		}
		if status != attemptFailed {
			t.Fatalf("attempt %d: expected attemptFailed while breaker closed, got %v", i, status)
		}
	}
	if !tripped {
		t.Fatal("breaker never opened after sustained failures")
	}

	// The breaker is now open. A further attempt must short-circuit without
	// touching the backend.
	attemptsBefore := atomic.LoadInt64(&backend.attempts)
	status, result := e.attemptSend(context.Background(), rule, ch, payload)
	if status != attemptSuppressed {
		t.Fatalf("expected attemptSuppressed with open breaker, got %v", status)
	}
	if got := atomic.LoadInt64(&backend.attempts); got != attemptsBefore {
		t.Errorf("backend was invoked while breaker open (attempts %d -> %d)", attemptsBefore, got)
	}
	if result.Error == nil {
		t.Error("expected a non-nil error describing the open breaker")
	}
}
