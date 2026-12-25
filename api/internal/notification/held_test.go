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
	"unicode/utf8"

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
		Kind: EventKindSrvlog, RuleName: "r", EventCount: 1, GroupKey: host,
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
			!strings.Contains(msg, "Most severe: disk full on edge-4\n") || !strings.HasSuffix(msg, "\nr (3): edge-2, edge-3, edge-4") {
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

// TestHeld_MostSevereIsShown: the message about held alerts shows the most
// severe one, wherever it came in the flood, and counts the alerts per rule.
func TestHeld_MostSevereIsShown(t *testing.T) {
	critical := Payload{
		Kind: EventKindNetlog, RuleName: "Core down", EventCount: 1, GroupKey: "core-1",
		NetlogEvent: &model.NetlogEvent{Hostname: "core-1", Severity: 0, Message: "power supply failed"},
	}
	fatal := Payload{
		Kind: EventKindAppLog, RuleName: "App crash", EventCount: 1, GroupKey: "billing",
		AppLogEvent: &model.AppLogEvent{Service: "billing", Level: "FATAL", Msg: "out of memory"},
	}
	info := func(i int) Payload {
		p := hostAlert(fmt.Sprintf("made-up-%d", i))
		p.RuleName = "Login failures"
		p.SrvlogEvent.Severity = 6
		return p
	}
	sameSeverity := critical
	sameSeverity.NetlogEvent = &model.NetlogEvent{Hostname: "core-1", Severity: 6, Message: "link down"}
	sameRule := hostAlert("db-1") // severity 0
	sameRule.RuleName = "Login failures"
	const flood = 2 * maxHeldNames

	tests := []struct {
		name  string
		alert Payload
		at    int  // the alert's place in the flood
		retry bool // the first message fails, with half of the flood after it
		text  func(Payload) string
		want  []string
	}{
		{"first", critical, 0, false, func(p Payload) string { return p.NetlogEvent.Message },
			[]string{"Most severe: power supply failed\n", "\nCore down (1): core-1\nLogin failures (40): made-up-0, "}},
		{"last", critical, flood, false, func(p Payload) string { return p.NetlogEvent.Message },
			[]string{"Most severe: power supply failed\n", "\nCore down (1): core-1\nLogin failures (40): made-up-0, "}},
		{"message sent again", critical, 0, true, func(p Payload) string { return p.NetlogEvent.Message },
			[]string{"Most severe: power supply failed\n", "\nCore down (1): core-1\nLogin failures (40): made-up-0, "}},
		{"last of the same severity", sameSeverity, flood, false, func(p Payload) string { return p.NetlogEvent.Message },
			[]string{"Most severe: link down\n", "\nCore down (1): core-1\nLogin failures (40): made-up-0, "}},
		{"last of the same rule", sameRule, flood, false, func(p Payload) string { return p.SrvlogEvent.Message },
			[]string{"Most severe: disk full on db-1\n", "\nLogin failures (41): db-1, made-up-0, "}},
		{"application log", fatal, 0, false, func(p Payload) string { return p.AppLogEvent.Msg },
			[]string{"Most severe: out of memory\n", "\nApp crash (1): billing\nLogin failures (40): made-up-0, "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := &inboxBackend{down: tt.retry}
				e, _, ch := heldTestEngine(t, ChannelTypeWebhook, backend)
				defer e.rateLimiter.Stop()
				hold := func(p Payload) {
					go e.holdBack(t.Context(), ch.ID, p)
					synctest.Wait()
				}

				for i := range flood + 1 {
					if i == tt.at {
						hold(tt.alert)
					}
					if tt.retry && i == flood/2 {
						time.Sleep(heldInterval + time.Second)
						backend.setDown(false)
					}
					if i < flood {
						hold(info(i))
					}
				}
				time.Sleep(heldInterval)
				synctest.Wait()

				inbox := backend.delivered()
				if len(inbox) != 1 {
					t.Fatalf("%d messages, want 1", len(inbox))
				}
				if inbox[0].Kind != tt.alert.Kind || inbox[0].EventCount != flood+1 {
					t.Fatalf("shown: %s with %d events, want %s with %d", inbox[0].Kind, inbox[0].EventCount, tt.alert.Kind, flood+1)
				}
				for _, want := range tt.want {
					if msg := tt.text(inbox[0]); !strings.Contains(msg, want) {
						t.Errorf("message %q lacks %q", msg, want)
					}
				}

				// Nothing of the sent message is left in the next one.
				hold(info(999))
				time.Sleep(heldInterval)
				synctest.Wait()
				if inbox = backend.delivered(); len(inbox) != 2 || inbox[1].SrvlogEvent == nil || inbox[1].EventCount != 1 {
					t.Errorf("the next held alert did not arrive on its own: %+v", inbox[1:])
				}
			})
		})
	}
}

// TestHeld_LongFloodDoesNotHideRule: a flood of a higher severity, with long
// messages and host names, leaves another rule's alert within what ntfy and
// Slack show of a message.
func TestHeld_LongFloodDoesNotHideRule(t *testing.T) {
	var h heldAlerts
	hold := func(p Payload, severity int) {
		h.add(heldAlerts{
			alerts: 1, events: 1, worst: trimForDigest(p),
			rules: []heldRule{{p.RuleName, 1, []heldGroup{{p.GroupKey, severity}}}},
		})
	}
	for i := range 2 * maxHeldNames {
		p := hostAlert(fmt.Sprintf("%d-%s", i, strings.Repeat("x", 250)))
		p.RuleName = "Login failures"
		p.SrvlogEvent.Message = strings.Repeat("æ", 2000)
		hold(p, 0)
	}
	core := hostAlert("core-1")
	core.RuleName = "Core down"
	core.SrvlogEvent.Severity = 2
	hold(core, 2)

	msg := h.payload().SrvlogEvent.Message
	if i := strings.Index(msg, "\nCore down (1): core-1\n"); i < 0 || i > 2800 {
		t.Errorf("the other rule's alert is at byte %d of %d, want it before 2800", i, len(msg))
	}
	if !utf8.ValidString(msg[:2800]) {
		t.Error("the shown event is cut within a character")
	}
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
