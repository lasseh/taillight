// Package scheduler runs periodic background tasks (notification summaries,
// recurring analysis reports) on a 60-second tick.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

// firingWindow is how late a schedule may still fire. With a 60s tick, a run
// held up by another schedule, a restart or a failed enqueue has roughly five
// opportunities before the period is missed.
const firingWindow = 5 * time.Minute

// lastTimeOfDay returns the latest moment at or before now at which the clock
// in timezone shows timeOfDay.
func lastTimeOfDay(now time.Time, timezone, timeOfDay string) (time.Time, error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timezone %q: %w", timezone, err)
	}
	hour, minute, err := model.ParseTimeOfDay(timeOfDay)
	if err != nil {
		return time.Time{}, err
	}
	local := now.In(loc)
	at := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if at.After(now) {
		at = time.Date(local.Year(), local.Month(), local.Day()-1, hour, minute, 0, 0, loc)
	}
	return at, nil
}

// due reports whether a schedule that last came up at the given time should
// fire at now. It should when that is at most firingWindow ago, the weekday or
// day of the month is right, and lastRun is older than half the period, which
// prevents a double fire.
func due(now, at time.Time, frequency string, dayOfWeek, dayOfMonth *int, lastRun *time.Time) bool {
	if now.Sub(at) > firingWindow {
		return false
	}
	switch frequency {
	case freqWeekly:
		if dayOfWeek == nil || int(at.Weekday()) != *dayOfWeek {
			return false
		}
	case freqMonthly:
		if dayOfMonth == nil || at.Day() != *dayOfMonth {
			return false
		}
	}
	return lastRun == nil || now.Sub(*lastRun) >= model.SchedulePeriod(frequency)/2
}

// AnalysisScheduleStore is the data access surface for the analysis scheduler.
type AnalysisScheduleStore interface {
	ListAnalysisSchedules(ctx context.Context) ([]model.AnalysisSchedule, error)
	GetAnalysisSchedule(ctx context.Context, id int64) (model.AnalysisSchedule, error)
	UpdateAnalysisScheduleLastRun(ctx context.Context, id int64, t time.Time) error
}

// AnalysisEnqueuer is the worker surface used to submit jobs.
type AnalysisEnqueuer interface {
	Enqueue(ctx context.Context, req model.AnalysisReport) (model.AnalysisReport, error)
}

// AnalysisScheduler ticks every 60s and fires due analysis schedules. Failed
// enqueues do not stamp last_run_at, so subsequent ticks within the firing
// window retry until either the enqueue succeeds or the window passes.
type AnalysisScheduler struct {
	store    AnalysisScheduleStore
	enqueuer AnalysisEnqueuer
	logger   *slog.Logger
	now      func() time.Time // injectable clock for tests
}

// NewAnalysisScheduler constructs an analysis scheduler.
func NewAnalysisScheduler(store AnalysisScheduleStore, enqueuer AnalysisEnqueuer, logger *slog.Logger) *AnalysisScheduler {
	return &AnalysisScheduler{
		store:    store,
		enqueuer: enqueuer,
		logger:   logger.With("component", "analysis-scheduler"),
		now:      time.Now,
	}
}

// Start blocks until ctx is cancelled.
func (s *AnalysisScheduler) Start(ctx context.Context) {
	s.logger.Info("analysis scheduler started")
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.logger.Info("analysis scheduler stopped")
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *AnalysisScheduler) tick(ctx context.Context) {
	schedules, err := s.store.ListAnalysisSchedules(ctx)
	if err != nil {
		s.logger.Error("list analysis schedules failed", "err", err)
		return
	}
	for _, sched := range schedules {
		if !sched.Enabled {
			continue
		}
		if !s.isDue(sched) {
			continue
		}
		s.runSchedule(ctx, sched)
	}
}

// isDue checks whether a schedule should fire on this tick (see due).
func (s *AnalysisScheduler) isDue(sched model.AnalysisSchedule) bool {
	now := s.now()
	at, err := lastTimeOfDay(now, sched.Timezone, sched.TimeOfDay)
	if err != nil {
		s.logger.Error("invalid schedule", "schedule", sched.Name, "err", err)
		return false
	}
	return due(now, at, sched.Frequency, sched.DayOfWeek, sched.DayOfMonth, sched.LastRunAt)
}

// scheduledPeriodEnd returns the period_end for a firing of sched at now: the
// latest scheduled wall-clock time in the schedule's timezone, in UTC. Used so
// retries within the firing window all land on the same period_end (and
// therefore the same slug + duplicate-active key).
func scheduledPeriodEnd(sched model.AnalysisSchedule, now time.Time) (time.Time, error) {
	at, err := lastTimeOfDay(now, sched.Timezone, sched.TimeOfDay)
	return at.UTC(), err
}

// scheduledReport builds the report request a firing of sched at now
// enqueues. Scheduled ticks and "run now" share it, so both produce the same
// window and collide on the duplicate-active index instead of running twice.
func scheduledReport(sched model.AnalysisSchedule, now time.Time) (model.AnalysisReport, error) {
	periodEnd, err := scheduledPeriodEnd(sched, now)
	if err != nil {
		return model.AnalysisReport{}, err
	}
	return model.AnalysisReport{
		Feed:       sched.Feed,
		PromptMode: model.AnalysisModeForFrequency(sched.Frequency),
		// Scheduled runs do not carry host or service scope — every schedule
		// fires fleet-wide. When per-schedule scope is added, this is the
		// site to thread it through; the explicit nils make that future
		// diff visible and grep-able.
		Hosts:            nil,
		Services:         nil,
		PeriodStart:      periodEnd.Add(-model.SchedulePeriod(sched.Frequency)),
		PeriodEnd:        periodEnd,
		NotifyChannelIDs: sched.NotifyChannelIDs,
	}, nil
}

func (s *AnalysisScheduler) runSchedule(ctx context.Context, sched model.AnalysisSchedule) {
	req, err := scheduledReport(sched, s.now())
	if err != nil {
		s.logger.Error("scheduled period_end failed", "schedule", sched.Name, "err", err)
		return
	}

	s.logger.Info("firing analysis schedule",
		"schedule", sched.Name, "feed", sched.Feed, "period", req.PeriodEnd.Sub(req.PeriodStart),
		"prompt_mode", req.PromptMode)

	if _, err := s.enqueuer.Enqueue(ctx, req); err != nil {
		// Leave last_run_at unchanged so the schedule retries on the next tick
		// while still inside the firing window.
		s.logger.Warn("analysis schedule enqueue failed, will retry within firing window",
			"schedule", sched.Name, "err", err)
		return
	}

	if err := s.store.UpdateAnalysisScheduleLastRun(ctx, sched.ID, s.now().UTC()); err != nil {
		s.logger.Error("failed to update analysis schedule last_run_at",
			"schedule", sched.Name, "err", err)
	}
}

// RunNow enqueues a one-off run for the schedule identified by id, used by the
// "run now" admin action. See scheduledReport for why it shares the tick's
// window.
func (s *AnalysisScheduler) RunNow(ctx context.Context, id int64) error {
	sched, err := s.store.GetAnalysisSchedule(ctx, id)
	if err != nil {
		return fmt.Errorf("get schedule: %w", err)
	}

	req, err := scheduledReport(sched, s.now())
	if err != nil {
		return err
	}
	_, err = s.enqueuer.Enqueue(ctx, req)
	return err
}
