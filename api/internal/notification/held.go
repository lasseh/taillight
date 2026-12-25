package notification

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lasseh/taillight/internal/metrics"
)

const (
	// maxWaitingAlerts is how many alerts per channel each wait for their own
	// retry. The rest are held, so that a flood during an outage neither piles
	// up nor keeps the channel busy once it is back.
	maxWaitingAlerts = 20
	// heldInterval is how often a channel sends its held alerts.
	heldInterval = time.Minute
	// maxHeldNames is how many groups the message about held alerts names.
	maxHeldNames = 20
)

// heldAlerts are the alerts a channel could not take one by one. They go out
// together, in one message.
type heldAlerts struct {
	alerts int
	events int
	names  []string // group keys, the first maxHeldNames distinct ones
	last   Payload
}

// add counts o, the later of the two, into h.
func (h *heldAlerts) add(o heldAlerts) {
	if o.alerts == 0 {
		return
	}
	h.alerts += o.alerts
	h.events += o.events
	h.last = o.last
	for _, n := range o.names {
		if len(h.names) < maxHeldNames && !slices.Contains(h.names, n) {
			h.names = append(h.names, n)
		}
	}
}

// payload is the latest held alert, with the others described above its
// message, so that every backend and webhook template can show it.
func (h *heldAlerts) payload() Payload {
	text := fmt.Sprintf("%d alerts were held back because the channel was over its limit or down. The notification log lists each one.\nFrom: %s",
		h.alerts, trimRetained(strings.Join(h.names, ", ")))
	if h.alerts > len(h.names) && len(h.names) == maxHeldNames {
		text += " and others"
	}
	text += "\nLatest: "

	p := h.last
	p.RuleName = heldRuleName
	p.EventCount = h.events
	p.IsDigest = false
	p.Window = 0
	switch {
	case p.SrvlogEvent != nil:
		ev := *p.SrvlogEvent
		ev.Message = text + ev.Message
		p.SrvlogEvent = &ev
	case p.NetlogEvent != nil:
		ev := *p.NetlogEvent
		ev.Message = text + ev.Message
		p.NetlogEvent = &ev
	case p.AppLogEvent != nil:
		ev := *p.AppLogEvent
		ev.Msg = text + ev.Msg
		p.AppLogEvent = &ev
	}
	return p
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
	if e.waiting[channelID]--; e.waiting[channelID] == 0 {
		delete(e.waiting, channelID)
	}
}

// holdBack adds an alert to the ones the channel sends together. The first one
// stays to send them all, so each channel has at most one sender.
func (e *Engine) holdBack(ctx context.Context, channelID int64, payload Payload) {
	one := heldAlerts{alerts: 1, events: payload.EventCount, names: []string{payload.GroupKey}, last: trimForDigest(payload)}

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
