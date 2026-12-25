package notification

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lasseh/taillight/internal/metrics"
	"github.com/lasseh/taillight/internal/model"
)

const (
	// maxWaitingAlerts is how many alerts per channel each wait for their own
	// retry. The rest are held, so that a flood during an outage neither piles
	// up nor keeps the channel busy once it is back.
	maxWaitingAlerts = 20
	// heldInterval is how often a channel sends its held alerts.
	heldInterval = time.Minute
	// maxHeldNames is how many groups of a rule the message about held alerts
	// names.
	maxHeldNames = 20
	// maxHeldText is how many bytes of the shown event that message keeps, so
	// that ntfy and Slack, which cut it at about 2900, still show the rules.
	maxHeldText = 1000
)

// heldAlerts are the alerts a channel could not take one by one. They go out
// together, in one message.
type heldAlerts struct {
	alerts int
	events int
	rules  []heldRule
	worst  Payload // the most severe alert, the latest of equals
}

// heldRule is a rule with alerts among the held ones.
type heldRule struct {
	name   string
	alerts int
	groups []heldGroup // most severe first, at most maxHeldNames
}

type heldGroup struct {
	name     string
	severity int // of its most severe alert
}

// add counts o, the later of the two, into h.
func (h *heldAlerts) add(o heldAlerts) {
	if o.alerts == 0 {
		return
	}
	if h.alerts == 0 || payloadSeverity(o.worst) <= payloadSeverity(h.worst) {
		h.worst = o.worst
	}
	h.alerts += o.alerts
	h.events += o.events
	for _, r := range o.rules {
		if i := slices.IndexFunc(h.rules, func(have heldRule) bool { return have.name == r.name }); i >= 0 {
			h.rules[i].add(r)
		} else {
			h.rules = append(h.rules, r)
		}
	}
}

// add counts o, held alerts of the same rule, into r.
func (r *heldRule) add(o heldRule) {
	r.alerts += o.alerts
	for _, g := range o.groups {
		if i := slices.IndexFunc(r.groups, func(have heldGroup) bool { return have.name == g.name }); i >= 0 {
			r.groups[i].severity = min(r.groups[i].severity, g.severity)
		} else {
			r.groups = append(r.groups, g)
		}
	}
	slices.SortStableFunc(r.groups, func(a, b heldGroup) int { return a.severity - b.severity })
	r.groups = r.groups[:min(len(r.groups), maxHeldNames)]
}

// payloadSeverity is the syslog severity of the payload's event, 0 the most
// severe.
func payloadSeverity(p Payload) int {
	switch {
	case p.SrvlogEvent != nil:
		return p.SrvlogEvent.Severity
	case p.NetlogEvent != nil:
		return p.NetlogEvent.Severity
	case p.AppLogEvent != nil:
		return model.AppLogLevelSeverity(p.AppLogEvent.Level)
	}
	return 7
}

// payload is the most severe held alert, with the others described around its
// message, so that every backend and webhook template can show it. The rule with
// the most alerts comes last: senders choose the severity and the names, and
// backends cut a long message at the end.
func (h *heldAlerts) payload() Payload {
	before := fmt.Sprintf("%d alerts were held back because the channel was over its limit or down. The notification log lists each one.\nMost severe: ", h.alerts)

	var after strings.Builder
	rules := slices.SortedStableFunc(slices.Values(h.rules), func(a, b heldRule) int { return a.alerts - b.alerts })
	for _, r := range rules {
		names := make([]string, len(r.groups))
		for i, g := range r.groups {
			names[i] = g.name
		}
		fmt.Fprintf(&after, "\n%s (%d): %s", r.name, r.alerts, trimRetained(strings.Join(names, ", ")))
		if r.alerts > len(names) && len(names) == maxHeldNames {
			after.WriteString(" and others")
		}
	}

	p := h.worst
	p.RuleName = heldRuleName
	p.EventCount = h.events
	p.IsDigest = false
	p.Window = 0
	switch {
	case p.SrvlogEvent != nil:
		ev := *p.SrvlogEvent
		ev.Message = before + heldText(ev.Message) + after.String()
		p.SrvlogEvent = &ev
	case p.NetlogEvent != nil:
		ev := *p.NetlogEvent
		ev.Message = before + heldText(ev.Message) + after.String()
		p.NetlogEvent = &ev
	case p.AppLogEvent != nil:
		ev := *p.AppLogEvent
		ev.Msg = before + heldText(ev.Msg) + after.String()
		p.AppLogEvent = &ev
	}
	return p
}

// heldText cuts the shown event's text at maxHeldText.
func heldText(s string) string {
	if len(s) <= maxHeldText {
		return s
	}
	return strings.ToValidUTF8(s[:maxHeldText], "") + "..."
}

const heldRuleName = "held-back alerts"

// startWaiting takes one of the channel's places for alerts that wait for a
// retry, and reports whether there was one.
func (e *Engine) startWaiting(channelID int64) bool {
	e.heldMu.Lock()
	defer e.heldMu.Unlock()
	if e.waiting[channelID] >= maxWaitingAlerts {
		return false
	}
	e.waiting[channelID]++
	return true
}

func (e *Engine) stopWaiting(channelID int64) {
	e.heldMu.Lock()
	defer e.heldMu.Unlock()
	e.waiting[channelID]--
	if e.waiting[channelID] == 0 {
		delete(e.waiting, channelID)
	}
}

// holdBack adds an alert to the ones the channel sends together. The first one
// stays to send them all, so each channel has at most one sender.
func (e *Engine) holdBack(ctx context.Context, channelID int64, payload Payload) {
	one := heldAlerts{
		alerts: 1,
		events: payload.EventCount,
		rules:  []heldRule{{payload.RuleName, 1, []heldGroup{{payload.GroupKey, payloadSeverity(payload)}}}},
		worst:  trimForDigest(payload),
	}

	e.heldMu.Lock()
	if held, ok := e.held[channelID]; ok {
		held.add(one)
		e.heldMu.Unlock()
		return
	}
	e.held[channelID] = &one
	e.heldMu.Unlock()

	e.sendHeld(ctx, channelID)
}

// sendHeld sends the channel's held alerts once per heldInterval until none are
// left. What cannot be delivered is kept and sent with the ones held since.
func (e *Engine) sendHeld(ctx context.Context, channelID int64) {
	empty := false
	defer func() { // also after a panic, or nobody would send the next ones
		if !empty {
			e.heldMu.Lock()
			delete(e.held, channelID)
			e.heldMu.Unlock()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(heldInterval):
		}

		// The channel may have been changed or removed meanwhile.
		e.cacheMu.RLock()
		channels := e.resolveChannels([]int64{channelID})
		e.cacheMu.RUnlock()

		e.heldMu.Lock()
		batch := *e.held[channelID]
		*e.held[channelID] = heldAlerts{}
		e.heldMu.Unlock()

		if len(channels) == 0 || !channels[0].Enabled {
			e.logger.Warn("dropping held alerts, their channel is gone or disabled",
				"channel_id", channelID, "alerts", batch.alerts)
			return
		}
		ch, rule, payload := channels[0], Rule{Name: heldRuleName}, batch.payload()

		status, result := e.attemptSend(ctx, rule, ch, payload)
		if status == attemptSuccess {
			e.recordLog(ctx, rule, ch, payload, "sent", nil, result, 1)
		} else {
			e.recordFailure(ctx, rule, ch, payload, status, result, 1)
		}

		e.heldMu.Lock()
		held := e.held[channelID]
		if status != attemptSuccess && !errors.Is(result.Error, ErrPayloadRejected) {
			batch.add(*held)
			*held = batch
		}
		if held.alerts == 0 {
			delete(e.held, channelID)
			empty = true
		}
		e.heldMu.Unlock()
		if empty {
			return
		}
	}
}

// hold records that a channel cannot take an alert now and holds it back.
func (e *Engine) hold(ctx context.Context, rule Rule, ch Channel, payload Payload, metricReason string) {
	metrics.NotifSuppressedTotal.WithLabelValues(metricReason).Inc()
	metrics.NotifSendAttemptsTotal.WithLabelValues("suppressed").Inc()
	e.logger.Debug("notification held back", "channel_id", ch.ID, "rule_id", rule.ID, "reason", metricReason)
	e.holdBack(ctx, ch.ID, payload)
}
