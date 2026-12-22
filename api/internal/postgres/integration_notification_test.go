package postgres

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/notification"
)

// TestIntegration_NotificationRoundTrip saves a rule and a channel with every
// field set and reads them back: the store writes each column list by hand, so
// a forgotten column would silently lose that setting.
func TestIntegration_NotificationRoundTrip(t *testing.T) {
	pool := testPool(t)
	truncate(t, pool, "notification_rules", "notification_channels")
	store := NewStore(pool)
	ctx := context.Background()

	create := func(name string) notification.Channel {
		t.Helper()
		ch, err := store.CreateNotificationChannel(ctx, notification.Channel{
			Name: name, Type: notification.ChannelTypeWebhook, Config: json.RawMessage(`{"url": "https://a.example"}`), Enabled: true,
		})
		if err != nil {
			t.Fatalf("create channel: %v", err)
		}
		return ch
	}
	ch1, ch2 := create("one"), create("two")

	ch1.Name, ch1.Type, ch1.Config, ch1.Enabled = "renamed", notification.ChannelTypeSlack, json.RawMessage(`{"webhook_url": "https://b.example"}`), false
	updated, err := store.UpdateNotificationChannel(ctx, ch1.ID, ch1)
	if err != nil {
		t.Fatalf("update channel: %v", err)
	}
	channels, err := store.ListNotificationChannels(ctx)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	got, err := store.GetNotificationChannel(ctx, ch1.ID)
	if err != nil {
		t.Fatalf("get channel: %v", err)
	}
	ch1.UpdatedAt = updated.UpdatedAt
	for from, ch := range map[string]notification.Channel{"update": updated, "list": channels[0], "get": got} {
		if !reflect.DeepEqual(ch, ch1) {
			t.Errorf("channel from %s = %+v, want %+v", from, ch, ch1)
		}
	}

	rule := func(s, level string, n int, channelIDs ...int64) notification.Rule {
		facility := n + 1
		return notification.Rule{
			Name: "rule " + s, Enabled: true, EventKind: notification.EventKindSrvlog,
			Hostname: "hostname " + s, Programname: "programname " + s, Severity: &n, SeverityMax: &n, Facility: &facility,
			SyslogTag: "tag " + s, MsgID: "msgid " + s,
			Service: "service " + s, Component: "component " + s, Host: "host " + s, Level: level, Search: "search " + s,
			ChannelIDs: channelIDs, GroupBy: "group " + s, SilenceMS: n + 2, SilenceMaxMS: n + 3, CoalesceMS: n + 4,
		}
	}
	check := func(id int64, want notification.Rule) {
		t.Helper()
		got, err := store.GetNotificationRule(ctx, id)
		if err != nil {
			t.Fatalf("get rule: %v", err)
		}
		rules, err := store.ListNotificationRules(ctx)
		if err != nil || len(rules) != 1 {
			t.Fatalf("list rules = %d rules, %v; want 1", len(rules), err)
		}
		for from, r := range map[string]notification.Rule{"get": got, "list": rules[0]} {
			if r.ID != id || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
				t.Errorf("rule from %s: id %d, created %v, updated %v", from, r.ID, r.CreatedAt, r.UpdatedAt)
			}
			r.ID, r.CreatedAt, r.UpdatedAt = 0, time.Time{}, time.Time{}
			if !reflect.DeepEqual(r, want) {
				t.Errorf("rule from %s = %+v, want %+v", from, r, want)
			}
		}
	}

	first := rule("a", "ERROR", 3, ch1.ID, ch2.ID)
	// A new field must be added to rule() above, or this test would not cover it.
	for v, i := reflect.ValueOf(first), 0; i < v.NumField(); i++ {
		if name := v.Type().Field(i).Name; v.Field(i).IsZero() && name != "ID" && name != "CreatedAt" && name != "UpdatedAt" {
			t.Errorf("Rule.%s is not set, so its round trip is not tested", name)
		}
	}
	created, err := store.CreateNotificationRule(ctx, first)
	if err != nil {
		t.Fatalf("create rule: %v", err)
	}
	check(created.ID, first)

	second := rule("b", "WARN", 5, ch2.ID)
	second.Enabled, second.EventKind = false, notification.EventKindAppLog
	if _, err := store.UpdateNotificationRule(ctx, created.ID, second); err != nil {
		t.Fatalf("update rule: %v", err)
	}
	check(created.ID, second)
}
