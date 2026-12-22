package notification

import (
	"context"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

// ruleStore serves a fixed set of rules and channels.
type ruleStore struct {
	fakeStore

	rules    []Rule
	channels []Channel
}

func (s *ruleStore) ListNotificationRules(context.Context) ([]Rule, error) { return s.rules, nil }
func (s *ruleStore) ListNotificationChannels(context.Context) ([]Channel, error) {
	return s.channels, nil
}

type delivery struct {
	channel string
	payload Payload
}

// recordingBackend reports every send on a channel.
type recordingBackend chan delivery

func (b recordingBackend) Send(_ context.Context, ch Channel, p Payload) SendResult {
	b <- delivery{ch.Name, p}
	return SendResult{Success: true, StatusCode: 200}
}
func (b recordingBackend) Validate(Channel) error { return nil }

// TestEngine_MatchedRuleReachesItsChannel follows an event the whole way: only
// the rule that matches fires, and only its enabled channels get the message.
func TestEngine_MatchedRuleReachesItsChannel(t *testing.T) {
	store := &ruleStore{
		rules: []Rule{
			{ID: 1, Name: "other host", Enabled: true, EventKind: EventKindSrvlog, Hostname: "web2", ChannelIDs: []int64{10}},
			{ID: 2, Name: "web1 down", Enabled: true, EventKind: EventKindSrvlog, Hostname: "web1", ChannelIDs: []int64{20, 30}},
		},
		channels: []Channel{
			{ID: 10, Name: "wrong", Type: ChannelTypeWebhook, Enabled: true},
			{ID: 20, Name: "disabled", Type: ChannelTypeWebhook},
			{ID: 30, Name: "right", Type: ChannelTypeWebhook, Enabled: true},
		},
	}
	sent := make(recordingBackend, 8)
	e := newStartedEngine(t, store, func(e *Engine) { e.RegisterBackend(ChannelTypeWebhook, sent) })
	e.Start(context.Background())

	e.HandleSrvlogEvent(model.SrvlogEvent{ID: 7, Hostname: "web1", Message: "link down"})

	select {
	case got := <-sent:
		if got.channel != "right" || got.payload.RuleName != "web1 down" || got.payload.SrvlogEvent == nil || got.payload.SrvlogEvent.ID != 7 {
			t.Errorf("sent %+v, want event 7 of rule \"web1 down\" on channel \"right\"", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the matched rule never reached its channel")
	}
	if err := e.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 0 {
		t.Errorf("a second message was sent: %+v", <-sent)
	}
}
