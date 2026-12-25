package notification

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

type flushRecord struct {
	ruleID   int64
	groupKey string
	payload  Payload
}

func collectFlushes(t *testing.T) (*Suppressor, *sync.Mutex, *[]flushRecord) {
	t.Helper()
	var mu sync.Mutex
	var records []flushRecord

	s := NewSuppressor(func(ruleID int64, groupKey string, payload Payload) {
		mu.Lock()
		records = append(records, flushRecord{ruleID, groupKey, payload})
		mu.Unlock()
	})

	return s, &mu, &records
}

// TestSuppressor_FirstEventImmediate verifies the headline behaviour: with
// coalesce=0, a match on a clean fingerprint fires an alert without delay.
func TestSuppressor_FirstEventImmediate(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	start := time.Now()
	s.Record(1, "host1", 200*time.Millisecond, time.Second, 0, Payload{RuleName: "test"})
	elapsed := time.Since(start)

	// Record returns only after the synchronous first-alert flush.
	if elapsed > 50*time.Millisecond {
		t.Errorf("first alert took %v — expected immediate (sub-50ms)", elapsed)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(*records) != 1 {
		t.Fatalf("expected 1 flush, got %d", len(*records))
	}
	r := (*records)[0]
	if r.payload.IsDigest {
		t.Error("first flush should be alert, not digest")
	}
	if r.payload.EventCount != 1 {
		t.Errorf("count = %d, want 1", r.payload.EventCount)
	}
	if r.groupKey != "host1" {
		t.Errorf("groupKey = %q, want host1", r.groupKey)
	}
}

// TestSuppressor_SilenceSuppresses verifies events arriving after the
// initial alert are counted but not sent until the silence window closes.
func TestSuppressor_SilenceSuppresses(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	silence := 100 * time.Millisecond

	// First event fires immediately.
	s.Record(1, "host1", silence, time.Second, 0, Payload{RuleName: "test"})
	// Subsequent matches during silence should be suppressed.
	for range 5 {
		s.Record(1, "host1", silence, time.Second, 0, Payload{RuleName: "test"})
	}

	// Still within silence window — only the initial alert should have fired.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if len(*records) != 1 {
		t.Errorf("during silence: expected 1 flush, got %d", len(*records))
	}
	mu.Unlock()

	// Wait for silence to close, then check for the digest.
	time.Sleep(silence)

	mu.Lock()
	defer mu.Unlock()
	if len(*records) != 2 {
		t.Fatalf("expected 2 flushes (alert + digest), got %d", len(*records))
	}
	digest := (*records)[1]
	if !digest.payload.IsDigest {
		t.Error("second flush should be digest")
	}
	if digest.payload.EventCount != 5 {
		t.Errorf("digest count = %d, want 5", digest.payload.EventCount)
	}
	// The digest must carry the window over which events accumulated, so
	// formatters don't render "in the last 0 seconds" (audit M4).
	if digest.payload.Window != silence {
		t.Errorf("digest window = %v, want %v", digest.payload.Window, silence)
	}
}

// TestSuppressor_QuietWindowResets verifies a fingerprint with no activity
// during silence closes cleanly — the next event fires immediately again.
func TestSuppressor_QuietWindowResets(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	silence := 80 * time.Millisecond

	s.Record(1, "host1", silence, time.Second, 0, Payload{RuleName: "test"})
	time.Sleep(silence + 50*time.Millisecond) // silence closes with count=0

	mu.Lock()
	if len(*records) != 1 {
		t.Fatalf("after quiet silence: expected 1 flush (no digest), got %d", len(*records))
	}
	mu.Unlock()

	// Next event should fire immediately (fingerprint closed).
	s.Record(1, "host1", silence, time.Second, 0, Payload{RuleName: "test-2"})

	mu.Lock()
	defer mu.Unlock()
	if len(*records) != 2 {
		t.Fatalf("expected 2 flushes total, got %d", len(*records))
	}
	if (*records)[1].payload.IsDigest {
		t.Error("second flush should be a fresh alert, not digest")
	}
}

// TestSuppressor_LinearSilenceGrowth verifies the silence between messages
// grows by the base silence each time and stops at silenceMax.
func TestSuppressor_LinearSilenceGrowth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		s := NewSuppressor(func(int64, string, Payload) { at = append(at, time.Since(start)) })
		defer s.Stop()

		// An event every second for ten minutes keeps the fingerprint open.
		for range 600 {
			s.Record(1, "host1", time.Minute, 150*time.Second, 0, Payload{RuleName: "test"})
			time.Sleep(time.Second)
			synctest.Wait()
		}

		// Gaps of 60 s, 120 s, then 150 s for as long as events arrive.
		want := []time.Duration{0, time.Minute, 3 * time.Minute, 330 * time.Second, 480 * time.Second}
		if !slices.Equal(at, want) {
			t.Errorf("messages sent at %v, want %v", at, want)
		}
	})
}

// TestSuppressor_CoalesceBatchesFirstAlert verifies the coalesce window folds
// simultaneous matches into a single initial alert with count=N.
func TestSuppressor_CoalesceBatchesFirstAlert(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	coalesce := 60 * time.Millisecond

	// Inject 5 events inside the coalesce window.
	for range 5 {
		s.Record(1, "host1", 500*time.Millisecond, time.Second, coalesce, Payload{RuleName: "test"})
		time.Sleep(5 * time.Millisecond)
	}

	// Before coalesce closes, no flush yet.
	mu.Lock()
	if len(*records) != 0 {
		t.Errorf("before coalesce window closes: expected 0 flushes, got %d", len(*records))
	}
	mu.Unlock()

	// Wait for coalesce to close.
	time.Sleep(coalesce + 30*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(*records) != 1 {
		t.Fatalf("expected 1 flush, got %d", len(*records))
	}
	r := (*records)[0]
	if r.payload.IsDigest {
		t.Error("coalesced flush should be alert, not digest")
	}
	if r.payload.EventCount != 5 {
		t.Errorf("count = %d, want 5", r.payload.EventCount)
	}
}

// TestSuppressor_IndependentFingerprints verifies different rule/group
// combinations are tracked separately.
func TestSuppressor_IndependentFingerprints(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	silence := 100 * time.Millisecond

	s.Record(1, "host1", silence, time.Second, 0, Payload{RuleName: "r1"})
	s.Record(1, "host2", silence, time.Second, 0, Payload{RuleName: "r1"})
	s.Record(2, "host1", silence, time.Second, 0, Payload{RuleName: "r2"})

	mu.Lock()
	defer mu.Unlock()

	if len(*records) != 3 {
		t.Fatalf("expected 3 independent alerts, got %d", len(*records))
	}
	for _, r := range *records {
		if r.payload.IsDigest {
			t.Errorf("expected all alerts, got digest for %d:%s", r.ruleID, r.groupKey)
		}
	}
}

// TestSuppressor_FingerprintCapEnforced verifies the per-rule cap prevents
// unbounded memory growth from too-wide group_by keys: past it, all new keys
// share one fingerprint. Uses a large coalesce
// so timers don't fire and exercise the synchronous-flush path during the
// test.
func TestSuppressor_FingerprintCapEnforced(t *testing.T) {
	s, _, _ := collectFlushes(t)
	defer s.Stop()

	const coalesce = 10 * time.Second // never fires during the test

	// Fill to the cap.
	for i := range maxFingerprintsPerRule {
		s.Record(1, itoa(i), time.Second, time.Second, coalesce, Payload{})
	}

	s.Record(1, "new-1", time.Second, time.Second, coalesce, Payload{})
	s.Record(1, "new-2", time.Second, time.Second, coalesce, Payload{})

	s.mu.Lock()
	got := s.ruleFingerprintCount[1]
	s.mu.Unlock()
	if got != maxFingerprintsPerRule+1 {
		t.Errorf("fingerprint count = %d, want %d", got, maxFingerprintsPerRule+1)
	}
}

// TestSuppressor_NewGroupsAlertAtCap: at the cap the first new group alerts at
// once, and the ones after it are counted into a digest.
func TestSuppressor_NewGroupsAlertAtCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, mu, records := collectFlushes(t)
		defer s.Stop()
		for i := range maxFingerprintsPerRule {
			s.Record(1, itoa(i), time.Hour, time.Hour, 0, Payload{})
		}
		mu.Lock()
		*records = nil
		mu.Unlock()

		for i := range 3 {
			s.Record(1, "new-"+itoa(i), time.Minute, time.Minute, 0, Payload{RuleName: itoa(i)})
		}
		time.Sleep(time.Minute + time.Second)

		mu.Lock()
		defer mu.Unlock()
		if len(*records) != 2 {
			t.Fatalf("%d notifications for new groups at the cap, want an alert and a digest", len(*records))
		}
		first, digest := (*records)[0], (*records)[1]
		if first.payload.IsDigest || first.payload.RuleName != "0" || first.groupKey != overflowGroupKey {
			t.Errorf("first = %+v, want the first event at once", first)
		}
		if !digest.payload.IsDigest || digest.payload.EventCount != 2 {
			t.Errorf("second = %+v, want a digest of 2 events", digest)
		}
	})
}

// TestSuppressor_GlobalFingerprintCeiling verifies the global ceiling bounds
// total fingerprints across all rules, even when no single rule has hit its
// per-rule cap.
func TestSuppressor_GlobalFingerprintCeiling(t *testing.T) {
	s, _, _ := collectFlushes(t)
	defer s.Stop()

	const coalesce = 10 * time.Second // never fires during the test

	// Fill the global ceiling exactly, spread across rules at their
	// per-rule caps.
	rules := maxFingerprintsGlobal / maxFingerprintsPerRule
	for r := range rules {
		for i := range maxFingerprintsPerRule {
			s.Record(int64(r), itoa(i), time.Second, time.Second, coalesce, Payload{})
		}
	}

	// A fresh rule is nowhere near its per-rule cap, but the global ceiling
	// must still put its new groups under one fingerprint.
	s.Record(int64(rules), "new-1", time.Second, time.Second, coalesce, Payload{})
	s.Record(int64(rules), "new-2", time.Second, time.Second, coalesce, Payload{})

	s.mu.Lock()
	total := len(s.fingerprints)
	fresh := s.ruleFingerprintCount[int64(rules)]
	s.mu.Unlock()
	if total != maxFingerprintsGlobal+1 {
		t.Errorf("total fingerprints = %d, want %d", total, maxFingerprintsGlobal+1)
	}
	if fresh != 1 {
		t.Errorf("fresh rule fingerprint count = %d, want 1", fresh)
	}
}

// TestTrimForDigest_KeepsCause: the digest shows why the last event failed, so
// that one attribute survives the trim.
func TestTrimForDigest_KeepsCause(t *testing.T) {
	long := strings.Repeat("x", maxRetainedMsgBytes+100)
	got := trimForDigest(Payload{AppLogEvent: &model.AppLogEvent{
		Msg:   "commit failed",
		Attrs: []byte(`{"big":"` + long + `","err":"` + long + `"}`),
	}}).AppLogEvent
	if got.Cause() != long[:maxRetainedMsgBytes] {
		t.Errorf("cause has %d bytes, want %d", len(got.Cause()), maxRetainedMsgBytes)
	}
	if strings.Contains(string(got.Attrs), "big") || !got.AttrsTruncated {
		t.Errorf("other attributes were kept, or AttrsTruncated is not set")
	}
}

// TestSuppressor_DigestPayloadTrimmed verifies the retained representative
// event is trimmed (message capped, large side fields dropped) while the
// initial alert and the caller's event keep the full payload.
func TestSuppressor_DigestPayloadTrimmed(t *testing.T) {
	bigMsg := strings.Repeat("x", maxRetainedMsgBytes+100)
	raw := "<11>1 2026-01-01T00:00:00Z host1 app - - - " + bigMsg
	sd := `[origin ip="192.0.2.1"]`

	tests := []struct {
		name    string
		payload Payload
		// event returns the payload's event pointer, for identity checks.
		event func(Payload) any
		// msg returns the event's message.
		msg func(Payload) string
		// full reports whether the event still carries the fields the
		// digest copy drops.
		full func(Payload) bool
		// dropped reports whether the event lacks those fields.
		dropped func(Payload) bool
	}{
		{
			name: "applog",
			payload: Payload{AppLogEvent: &model.AppLogEvent{
				Host:  "host1",
				Msg:   bigMsg,
				Attrs: []byte(`{"k":"v"}`),
			}},
			event: func(p Payload) any { return p.AppLogEvent },
			msg:   func(p Payload) string { return p.AppLogEvent.Msg },
			full: func(p Payload) bool {
				return len(p.AppLogEvent.Attrs) > 0 && !p.AppLogEvent.AttrsTruncated
			},
			dropped: func(p Payload) bool {
				return len(p.AppLogEvent.Attrs) == 0 && p.AppLogEvent.AttrsTruncated
			},
		},
		{
			name: "srvlog",
			payload: Payload{SrvlogEvent: &model.SrvlogEvent{
				Hostname:       "host1",
				Message:        bigMsg,
				RawMessage:     &raw,
				StructuredData: &sd,
			}},
			event: func(p Payload) any { return p.SrvlogEvent },
			msg:   func(p Payload) string { return p.SrvlogEvent.Message },
			full: func(p Payload) bool {
				e := p.SrvlogEvent
				return e.RawMessage != nil && *e.RawMessage == raw && e.StructuredData != nil && *e.StructuredData == sd
			},
			dropped: func(p Payload) bool {
				return p.SrvlogEvent.RawMessage == nil && p.SrvlogEvent.StructuredData == nil
			},
		},
		{
			name: "netlog",
			payload: Payload{NetlogEvent: &model.NetlogEvent{
				Hostname:       "host1",
				Message:        bigMsg,
				RawMessage:     &raw,
				StructuredData: &sd,
			}},
			event: func(p Payload) any { return p.NetlogEvent },
			msg:   func(p Payload) string { return p.NetlogEvent.Message },
			full: func(p Payload) bool {
				e := p.NetlogEvent
				return e.RawMessage != nil && *e.RawMessage == raw && e.StructuredData != nil && *e.StructuredData == sd
			},
			dropped: func(p Payload) bool {
				return p.NetlogEvent.RawMessage == nil && p.NetlogEvent.StructuredData == nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, mu, records := collectFlushes(t)
			defer s.Stop()

			silence := 80 * time.Millisecond

			// First event fires immediately with the full payload; the second
			// accumulates and becomes the digest's representative event.
			s.Record(1, "host1", silence, time.Second, 0, tt.payload)
			s.Record(1, "host1", silence, time.Second, 0, tt.payload)

			time.Sleep(silence + 50*time.Millisecond)

			mu.Lock()
			defer mu.Unlock()
			if len(*records) != 2 {
				t.Fatalf("expected 2 flushes (alert + digest), got %d", len(*records))
			}
			alert := (*records)[0].payload
			if tt.msg(alert) != bigMsg || !tt.full(alert) {
				t.Error("initial alert should carry the full untrimmed event")
			}
			digest := (*records)[1].payload
			if got := len(tt.msg(digest)); got != maxRetainedMsgBytes {
				t.Errorf("digest message length = %d, want %d", got, maxRetainedMsgBytes)
			}
			if !tt.dropped(digest) {
				t.Error("digest event should drop the fields no digest renders")
			}
			if tt.event(digest) == tt.event(tt.payload) {
				t.Error("digest should hold a copy, not the caller's event")
			}
			if tt.msg(tt.payload) != bigMsg || !tt.full(tt.payload) {
				t.Error("trim must copy the event, not mutate the caller's payload")
			}
		})
	}
}

// TestSuppressor_FirstPayloadClearedAfterInitialAlert verifies the full first
// payload is released once the coalesced initial alert fires, so only the
// trimmed representative event stays retained during silence.
func TestSuppressor_FirstPayloadClearedAfterInitialAlert(t *testing.T) {
	s, mu, records := collectFlushes(t)
	defer s.Stop()

	coalesce := 40 * time.Millisecond
	payload := Payload{AppLogEvent: &model.AppLogEvent{Host: "host1", Msg: "boom"}}

	s.Record(1, "host1", 500*time.Millisecond, time.Second, coalesce, payload)
	time.Sleep(coalesce + 30*time.Millisecond)

	mu.Lock()
	if len(*records) != 1 || (*records)[0].payload.AppLogEvent == nil {
		mu.Unlock()
		t.Fatalf("expected 1 initial alert carrying the event, got %d flushes", len(*records))
	}
	mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	fp, ok := s.fingerprints[fingerprintKey(1, "host1")]
	if !ok {
		t.Fatal("fingerprint should still be tracked during silence")
	}
	if fp.first.AppLogEvent != nil {
		t.Error("first payload should be cleared after the initial alert fires")
	}
	if fp.last.AppLogEvent == nil {
		t.Error("last payload should still hold the representative event")
	}
}

// TestSuppressor_StopCancelsPending verifies Stop() prevents pending flushes
// from firing after shutdown.
func TestSuppressor_StopCancelsPending(t *testing.T) {
	fired := false
	var mu sync.Mutex

	s := NewSuppressor(func(_ int64, _ string, _ Payload) {
		mu.Lock()
		fired = true
		mu.Unlock()
	})

	// Coalesce delays the first send, giving Stop time to cancel.
	s.Record(1, "host1", time.Second, time.Second, 100*time.Millisecond, Payload{})
	s.Stop()

	time.Sleep(150 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if fired {
		t.Error("expected no flush after Stop()")
	}
}

// itoa is a tiny helper to avoid pulling in strconv for the cap test.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
