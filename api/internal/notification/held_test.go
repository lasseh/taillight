package notification

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/lasseh/taillight/internal/model"
)

// inboxBackend keeps what it delivered. While down it answers 503.
type inboxBackend struct {
	mu    sync.Mutex
	down  bool
	inbox []Payload
}

func (b *inboxBackend) Send(_ context.Context, _ Channel, p Payload) SendResult {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		return SendResult{StatusCode: 503, Error: errors.New("down")}
	}
	b.inbox = append(b.inbox, p)
	return SendResult{Success: true, StatusCode: 200}
}

func (b *inboxBackend) Validate(Channel) error { return nil }

func (b *inboxBackend) setDown(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = down
}

func (b *inboxBackend) delivered() []Payload {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Payload(nil), b.inbox...)
}

func hostAlert(host string) Payload {
	return Payload{
		Kind: EventKindSrvlog, EventCount: 1, GroupKey: host,
		SrvlogEvent: &model.SrvlogEvent{Hostname: host, Message: "disk full on " + host},
	}
}

// heldTestEngine has one channel of the given type, which it returns.
func heldTestEngine(t *testing.T, channelType ChannelType, backend Notifier) (*Engine, *fakeStore, Channel) {
	t.Helper()
	store := &fakeStore{}
	e := newTestEngine(store, backend)
	e.RegisterBackend(channelType, backend)
	ch := Channel{ID: 7, Name: "c", Type: channelType, Enabled: true}
	e.channels = []Channel{ch}
	return e, store, ch
}

// heldState returns how many channels have a sender and how many alerts wait
// for a retry.
func heldState(e *Engine) (senders, waiting int) {
	e.heldMu.Lock()
	defer e.heldMu.Unlock()
	for _, n := range e.waiting {
		waiting += n
	}
	return len(e.held), waiting
}

// TestHeld_RateLimitedAlertsArriveTogether: alerts over the limit arrive in one
// message a minute later, and a scheduled summary is sent even when alerts have
// used up the limit.
func TestHeld_RateLimitedAlertsArriveTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &inboxBackend{}
		e, store, ch := heldTestEngine(t, ChannelTypeEmail, backend) // burst 2
		defer e.rateLimiter.Stop()
		send := func(p Payload) {
			go e.sendWithRetry(t.Context(), Rule{ID: 1, Name: "r"}, ch, p) //nolint:errcheck // deliveries are asserted
			synctest.Wait()
		}

		for i := range 5 {
			send(hostAlert(fmt.Sprintf("edge-%d", i)))
		}
		if got := len(backend.delivered()); got != 2 {
			t.Fatalf("%d alerts delivered at once, want the burst of 2", got)
		}
		send(Payload{Kind: "summary", SummaryReport: &SummaryReport{}})
		if got := len(backend.delivered()); got != 3 {
			t.Fatal("the summary was not sent while the alerts were over the limit")
		}

		time.Sleep(heldInterval)
		synctest.Wait()
		inbox := backend.delivered()
		if len(inbox) != 4 {
			t.Fatalf("%d messages after a minute, want 4", len(inbox))
		}
		got := inbox[3]
		msg := got.SrvlogEvent.Message
		if got.EventCount != 3 || !strings.Contains(msg, "3 alerts were held back") ||
			!strings.Contains(msg, "edge-2, edge-3, edge-4") || !strings.HasSuffix(msg, "disk full on edge-4") {
			t.Errorf("held message with %d events = %q", got.EventCount, msg)
		}
		if senders, _ := heldState(e); senders != 0 {
			t.Error("the channel still has a sender with nothing held")
		}
		suppressed := 0
		for _, entry := range store.snapshot() {
			if entry.Status == "suppressed" {
				suppressed++
			}
		}
		if suppressed != 3 {
			t.Errorf("%d suppressed log rows, want one per held alert", suppressed)
		}
	})
}

// TestHeld_FloodDuringOutage: only maxWaitingAlerts retry on their own, the
// rest arrive together, and an alert raised after the outage is not stuck
// behind them.
func TestHeld_FloodDuringOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &inboxBackend{down: true}
		e, _, ch := heldTestEngine(t, ChannelTypeWebhook, backend)
		defer e.rateLimiter.Stop()
		send := func(host string) {
			go e.sendWithRetry(t.Context(), Rule{ID: 1, Name: "r"}, ch, hostAlert(host)) //nolint:errcheck // deliveries are asserted
		}

		const flood = 600 // for 5 minutes
		for i := range flood {
			send(fmt.Sprintf("made-up-%d", i))
			time.Sleep(500 * time.Millisecond)
		}
		if _, got := heldState(e); got != maxWaitingAlerts {
			t.Errorf("%d alerts wait for a retry, want %d", got, maxWaitingAlerts)
		}

		backend.setDown(false)
		send("core-1")
		time.Sleep(3 * time.Minute) // breaker closes, then the next held message
		alerts, seen := 0, false
		for _, p := range backend.delivered() {
			n := 1
			if p.RuleName == heldRuleName {
				n = p.EventCount
			}
			alerts += n
			seen = seen || strings.Contains(p.SrvlogEvent.Message, "core-1")
		}
		if !seen {
			t.Error("the alert raised after the outage has not arrived")
		}
		if alerts < flood-maxWaitingAlerts {
			t.Errorf("%d of %d alerts arrived after the outage", alerts, flood)
		}
		time.Sleep(20 * time.Minute)
		if senders, waiting := heldState(e); senders != 0 || waiting != 0 {
			t.Errorf("left over: %d senders, %d waiting alerts", senders, waiting)
		}
	})
}

// TestHeld_ChannelRemoved: held alerts are dropped with their channel.
func TestHeld_ChannelRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &inboxBackend{}
		e, _, ch := heldTestEngine(t, ChannelTypeEmail, backend)
		defer e.rateLimiter.Stop()
		go e.holdBack(t.Context(), ch.ID, hostAlert("edge-1"))
		synctest.Wait()
		e.cacheMu.Lock()
		e.channels = nil
		e.cacheMu.Unlock()
		time.Sleep(2 * heldInterval)
		if senders, _ := heldState(e); senders != 0 || len(backend.delivered()) != 0 {
			t.Errorf("senders = %d, delivered = %d, want none", senders, len(backend.delivered()))
		}
	})
}

func TestFailureReason(t *testing.T) {
	const host = "relay.internal.example"
	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.0.0.25"), Port: 25}, Err: errors.New("connection refused")}
	tests := []struct {
		name   string
		result SendResult
		want   string
	}{
		{"breaker", SendResult{Error: fmt.Errorf("circuit breaker open: %w", gobreaker.ErrOpenState)}, "circuit breaker open"},
		{"mail server", SendResult{Error: fmt.Errorf("RCPT TO: %w", &textproto.Error{Code: 550, Msg: "denied by " + host})}, "mail server answered 550"},
		{"http status", SendResult{StatusCode: 503, Error: errors.New("webhook returned status 503")}, "destination answered 503"},
		{"template", SendResult{Error: fmt.Errorf("%w: %s", ErrPayloadRejected, host)}, "the template failed on this event"},
		{"deadline", SendResult{Error: fmt.Errorf("dial %s: %w", host, context.DeadlineExceeded)}, "timed out"},
		{"dns", SendResult{Error: &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: host, Server: "10.0.0.53:53"}}}, "host name could not be resolved"},
		{"refused", SendResult{Error: fmt.Errorf("dial SMTP server: %w", dial)}, "connection failed"},
		{"other", SendResult{Error: errors.New("STARTTLS: certificate is valid for " + host)}, "delivery failed, see the server log"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := failureReason(tt.result); got != tt.want {
				t.Errorf("failureReason = %q, want %q", got, tt.want)
			}
		})
	}
}
