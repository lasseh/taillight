package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/internal/notification"
)

// Frequency constants.
const (
	freqDaily   = "daily"
	freqWeekly  = "weekly"
	freqMonthly = "monthly"
)

// SummaryStore defines the data access interface for the summary scheduler.
type SummaryStore interface {
	ListSummarySchedules(ctx context.Context) ([]notification.SummarySchedule, error)
	UpdateSummaryScheduleLastRun(ctx context.Context, id int64, t time.Time) error
	GetSrvlogSummary(ctx context.Context, rangeDur time.Duration) (model.SyslogSummary, error)
	GetNetlogSummary(ctx context.Context, rangeDur time.Duration) (model.SyslogSummary, error)
	GetAppLogSummary(ctx context.Context, rangeDur time.Duration) (model.AppLogSummary, error)
	GetTopIssues(ctx context.Context, since time.Time, kinds []string, severityMax *int, hostname string, topN int) ([]notification.TopIssue, error)
}

// manualSendTimeout bounds a "send now", retries included, so its result is
// known before the 30s request timeout.
const manualSendTimeout = 20 * time.Second

// ErrNotDelivered means a "send now" did not reach every channel.
var ErrNotDelivered = errors.New("summary not delivered to every channel")

// SummarySender sends assembled summary reports to channels. The error names
// the channels the report did not reach.
type SummarySender interface {
	SendSummary(ctx context.Context, report notification.SummaryReport, channelIDs []int64) error
}

// SummaryScheduler checks for due summary schedules and dispatches reports.
type SummaryScheduler struct {
	store  SummaryStore
	sender SummarySender
	logger *slog.Logger
	now    func() time.Time // injectable clock for tests
	sends  sync.WaitGroup   // scheduled sends in progress
}

// NewSummaryScheduler creates a new SummaryScheduler.
func NewSummaryScheduler(store SummaryStore, sender SummarySender, logger *slog.Logger) *SummaryScheduler {
	return &SummaryScheduler{
		store:  store,
		sender: sender,
		logger: logger.With("component", "summary-scheduler"),
		now:    time.Now,
	}
}

// Start blocks and checks for due schedules every 60 seconds.
// Returns when ctx is cancelled.
func (s *SummaryScheduler) Start(ctx context.Context) {
	s.logger.Info("summary scheduler started")

	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.sends.Wait()
			s.logger.Info("summary scheduler stopped")
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *SummaryScheduler) tick(ctx context.Context) {
	schedules, err := s.store.ListSummarySchedules(ctx)
	if err != nil {
		s.logger.Error("failed to list summary schedules", "err", err)
		return
	}

	for _, sched := range schedules {
		if !sched.Enabled {
			continue
		}
		if !s.isDue(sched) {
			continue
		}
		// Stamp the run before it starts, or the next tick inside the firing
		// window would start it again.
		if err := s.store.UpdateSummaryScheduleLastRun(ctx, sched.ID, s.now().UTC()); err != nil {
			s.logger.Error("failed to update last_run_at, will retry within firing window",
				"schedule", sched.Name, "err", err)
			continue
		}
		report := s.buildReport(ctx, sched)
		// A send retries for minutes when a channel is down, so it must not
		// hold up the other schedules.
		s.sends.Go(func() {
			if err := s.sender.SendSummary(ctx, report, sched.ChannelIDs); err != nil {
				s.logger.Error("summary not delivered", "schedule", sched.Name, "err", err)
				return
			}
			s.logger.Info("summary schedule completed", "schedule", sched.Name)
		})
	}
}

// isDue checks whether a schedule should fire on this tick (see due).
func (s *SummaryScheduler) isDue(sched notification.SummarySchedule) bool {
	now := s.now()
	at, err := lastTimeOfDay(now, sched.Timezone, sched.TimeOfDay)
	if err != nil {
		s.logger.Error("invalid schedule", "schedule", sched.Name, "err", err)
		return false
	}
	return due(now, at, sched.Frequency, sched.DayOfWeek, sched.DayOfMonth, sched.LastRunAt)
}

// buildReport gathers the data for one run of sched, for the period up to now.
func (s *SummaryScheduler) buildReport(ctx context.Context, sched notification.SummarySchedule) notification.SummaryReport {
	period := model.SchedulePeriod(sched.Frequency)
	now := s.now().UTC()
	since := now.Add(-period)

	s.logger.Info("running summary schedule",
		"schedule", sched.Name,
		"frequency", sched.Frequency,
		"period", period,
		"kinds", sched.EventKinds,
	)

	report := notification.SummaryReport{
		Schedule:    sched,
		Period:      period,
		PeriodLabel: periodLabel(sched.Frequency),
		From:        since,
		To:          now,
	}

	// Gather summary data for each event kind.
	for _, kind := range sched.EventKinds {
		switch kind {
		case "srvlog": //nolint:goconst // Event kind strings match DB values.
			summary, err := s.store.GetSrvlogSummary(ctx, period)
			if err != nil {
				s.logger.Error("failed to get srvlog summary", "schedule", sched.Name, "err", err)
				continue
			}
			report.Srvlog = &summary
		case "netlog": //nolint:goconst // Event kind strings match DB values.
			summary, err := s.store.GetNetlogSummary(ctx, period)
			if err != nil {
				s.logger.Error("failed to get netlog summary", "schedule", sched.Name, "err", err)
				continue
			}
			report.Netlog = &summary
		case "applog": //nolint:goconst // Event kind strings match DB values.
			summary, err := s.store.GetAppLogSummary(ctx, period)
			if err != nil {
				s.logger.Error("failed to get applog summary", "schedule", sched.Name, "err", err)
				continue
			}
			report.AppLog = &summary
		}
	}

	// Get top issues across all requested kinds.
	topIssues, err := s.store.GetTopIssues(ctx, since, sched.EventKinds, sched.SeverityMax, sched.Hostname, sched.TopN)
	if err != nil {
		s.logger.Error("failed to get top issues", "schedule", sched.Name, "err", err)
	} else {
		report.TopIssues = topIssues
	}

	if report.TopIssues == nil {
		report.TopIssues = []notification.TopIssue{}
	}
	return report
}

func periodLabel(frequency string) string {
	switch frequency {
	case freqWeekly:
		return "7 days"
	case freqMonthly:
		return "30 days"
	default:
		return "24 hours"
	}
}

// TriggerSchedule runs a specific schedule immediately (for the "send now"
// feature). It leaves last_run_at alone, so it does not cancel the next
// scheduled run, and returns ErrNotDelivered when a channel was not reached.
func (s *SummaryScheduler) TriggerSchedule(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, manualSendTimeout)
	defer cancel()

	schedules, err := s.store.ListSummarySchedules(ctx)
	if err != nil {
		return fmt.Errorf("list schedules: %w", err)
	}

	idx := slices.IndexFunc(schedules, func(ss notification.SummarySchedule) bool {
		return ss.ID == id
	})
	if idx < 0 {
		return fmt.Errorf("schedule %d not found", id)
	}

	report := s.buildReport(ctx, schedules[idx])
	if err := s.sender.SendSummary(ctx, report, schedules[idx].ChannelIDs); err != nil {
		return fmt.Errorf("%w: %w", ErrNotDelivered, err)
	}
	return nil
}
