package postgres

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// TestParsePayload covers both NOTIFY payload forms: "<id> <received_at in
// unix microseconds>" from the current trigger, and "<id>" alone from the
// trigger before it or for a row whose received_at is not finite.
func TestParsePayload(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		wantID  int64
		wantAt  time.Time // zero: the payload carried no timestamp
		wantErr bool
	}{
		{name: "id only", payload: "42", wantID: 42},
		{
			name:    "id and received_at",
			payload: "42 1762162335123457",
			wantID:  42,
			wantAt:  time.Date(2025, 11, 3, 9, 32, 15, 123457000, time.UTC),
		},
		{
			name:    "received_at before 1970",
			payload: "7 -1000001",
			wantID:  7,
			wantAt:  time.Date(1969, 12, 31, 23, 59, 58, 999999000, time.UTC),
		},
		{name: "empty", payload: "", wantErr: true},
		{name: "not a number", payload: "abc", wantErr: true},
		{name: "malformed received_at", payload: "42 abc", wantErr: true},
		{name: "trailing space", payload: "42 ", wantErr: true},
		{name: "extra field", payload: "42 1762162335123457 9", wantErr: true},
		{name: "malformed id with received_at", payload: "x 1762162335123457", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, at, err := parsePayload(tt.payload)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parsePayload(%q) = %d, %v; want error", tt.payload, id, at)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePayload(%q): %v", tt.payload, err)
			}
			if id != tt.wantID {
				t.Errorf("id = %d, want %d", id, tt.wantID)
			}
			if !at.Equal(tt.wantAt) || at.IsZero() != tt.wantAt.IsZero() {
				t.Errorf("received_at = %v, want %v", at, tt.wantAt)
			}
		})
	}
}

// TestListener_SendsEachRowOnce covers the path the receive loop and gap fill
// share: a row goes out once whichever offers it first, per channel, and a row
// whose send was cancelled stays unsent.
func TestListener_SendsEachRowOnce(t *testing.T) {
	l := NewListener("", nil, 0, slog.New(slog.DiscardHandler), nil)
	ch := make(chan Notification, 8)
	send := func(ctx context.Context, channel string, id int64) bool {
		sent, err := l.send(ctx, ch, Notification{Channel: channel, ID: id})
		if (err != nil) != (ctx.Err() != nil) {
			t.Fatalf("send(%s, %d) error = %v", channel, id, err)
		}
		return sent
	}
	ctx := t.Context()
	if !send(ctx, "srvlog_ingest", 42) || send(ctx, "srvlog_ingest", 42) {
		t.Error("srvlog 42 was not sent exactly once")
	}
	if !send(ctx, "netlog_ingest", 42) {
		t.Error("netlog 42 was taken for srvlog 42")
	}
	if !send(ctx, "srvlog_ingest", 40) {
		t.Error("a lower ID that was not sent before must go out")
	}
	if p := l.progress["srvlog_ingest"]; p.max != 42 || p.floor != 42 {
		t.Errorf("max = %d, floor = %d after sending 42 and 40, want 42 and 42", p.max, p.floor)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	full := ch
	ch = nil // nobody receives
	if send(cancelled, "srvlog_ingest", 50) {
		t.Error("send reported a cancelled row as sent")
	}
	ch = full
	if !send(ctx, "srvlog_ingest", 50) {
		t.Error("a row whose send was cancelled must stay unsent")
	}
}

// TestListener_QueuedDuringLongGapFill: gap fill sends far more rows than the
// look-back, and then the notifications that queued meanwhile are read.
func TestListener_QueuedDuringLongGapFill(t *testing.T) {
	const missed = 50
	l := NewListener("", nil, 0, slog.New(slog.DiscardHandler), nil)
	l.lookBack = 5
	ch := make(chan Notification, 2*missed)
	n := func(id int64) Notification { return Notification{Channel: "srvlog_ingest", ID: id} }
	for id := range int64(missed) {
		if _, err := l.send(t.Context(), ch, n(id+1)); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	for id := range int64(missed + 1) { // the last one is new
		if err := l.deliver(t.Context(), ch, n(id+1)); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}
	if len(ch) != missed+1 {
		t.Errorf("%d notifications for %d rows", len(ch), missed+1)
	}
	if got := len(l.progress["srvlog_ingest"].sent); got > 2*5 {
		t.Errorf("set still holds %d IDs", got)
	}
}

func TestChannelProgress_StaysBounded(t *testing.T) {
	const lookBack = 100
	p := &channelProgress{sent: make(map[int64]struct{})}
	for id := int64(1); id <= 10*lookBack; id++ {
		p.mark(id)
		p.prune(lookBack)
		if len(p.sent) > 2*lookBack {
			t.Fatalf("set holds %d IDs, want at most %d", len(p.sent), 2*lookBack)
		}
		for within := max(1, id-lookBack+1); within <= id; within++ {
			if _, ok := p.sent[within]; !ok {
				t.Fatalf("ID %d was forgotten at %d, within the look-back", within, id)
			}
		}
	}
}
