package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

const (
	defaultSchedulerValuationTime = "16:30"
	defaultSchedulerRetryInterval = 15 * time.Minute
)

// SchedulerValuator is the valuation work the scheduler drives. It is
// satisfied by *ValuationService.
type SchedulerValuator interface {
	// Backfill runs the startup recovery pass (dirty markers plus
	// behind-horizon trackers).
	Backfill(ctx context.Context) error
	// DailyRecompute rebuilds non-archived live trackers and dirty
	// non-archived backtest trackers for the daily job.
	DailyRecompute(ctx context.Context) error
	// DrainDirty is the retry sweep: it recomputes trackers with a non-null
	// dirty marker and, when allowCleanLive is true, non-archived live
	// trackers behind their expected horizon.
	DrainDirty(ctx context.Context, allowCleanLive bool) error
}

// SchedulerCalendar answers whether a date is an exchange trading day. It is
// satisfied by *clients.CachedSource.
type SchedulerCalendar interface {
	// Session returns the exchange session for the date carried by date.
	// date is a date marker formatted as YYYY-MM-DD in its own Location;
	// the scheduler passes UTC midnight of the America/New_York calendar date.
	Session(ctx context.Context, date time.Time) (clients.Session, error)
}

// SchedulerTimer is the minimal timer abstraction the scheduler needs so tests
// can drive time deterministically without sleeping. *time.Timer matches the
// same Stop/Reset semantics.
type SchedulerTimer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

type realSchedulerTimer struct {
	t *time.Timer
}

func (t *realSchedulerTimer) C() <-chan time.Time { return t.t.C }
func (t *realSchedulerTimer) Stop() bool          { return t.t.Stop() }
func (t *realSchedulerTimer) Reset(d time.Duration) bool {
	return t.t.Reset(d)
}

func defaultSchedulerTimerFactory(d time.Duration) SchedulerTimer {
	return &realSchedulerTimer{t: time.NewTimer(d)}
}

// ValuationSchedulerConfig configures a ValuationScheduler. Valuator and
// Calendar are required. ValuationTime defaults to "16:30" when empty,
// RetryInterval defaults to 15m when zero, Now defaults to time.Now, NewTimer
// defaults to time.NewTimer and Logger defaults to slog.Default.
type ValuationSchedulerConfig struct {
	Valuator      SchedulerValuator
	Calendar      SchedulerCalendar
	ValuationTime string
	RetryInterval time.Duration
	Now           func() time.Time
	NewTimer      func(time.Duration) SchedulerTimer
	Logger        *slog.Logger
}

// ValuationScheduler runs the daily valuation job at VALUATION_TIME in
// America/New_York on trading days and drains dirty trackers every
// RETRY_INTERVAL (design §6.6, §11).
//
// A single goroutine drives both jobs: daily and retry ticks are never
// concurrent, and ticks that arrive while a job is running coalesce into one
// pending run. On startup Run performs one Backfill before arming the timers.
type ValuationScheduler struct {
	svc           SchedulerValuator
	cal           SchedulerCalendar
	hour          int
	minute        int
	valuationTime string
	retryInterval time.Duration
	loc           *time.Location
	now           func() time.Time
	newTimer      func(time.Duration) SchedulerTimer
	logger        *slog.Logger

	mu      sync.Mutex
	cancel  context.CancelFunc
	stopped bool
}

// NewValuationScheduler validates cfg and builds a scheduler. It returns an
// error when required dependencies are missing, ValuationTime is not a valid
// 24-hour "HH:MM" clock time, or RetryInterval is negative.
func NewValuationScheduler(cfg ValuationSchedulerConfig) (*ValuationScheduler, error) {
	if cfg.Valuator == nil {
		return nil, errors.New("services: valuation scheduler: Valuator is required")
	}
	if cfg.Calendar == nil {
		return nil, errors.New("services: valuation scheduler: Calendar is required")
	}

	rawTime := strings.TrimSpace(cfg.ValuationTime)
	if rawTime == "" {
		rawTime = defaultSchedulerValuationTime
	}
	if len(rawTime) != 5 {
		return nil, fmt.Errorf("services: valuation scheduler: invalid VALUATION_TIME %q (want HH:MM)", cfg.ValuationTime)
	}
	parsed, err := time.Parse("15:04", rawTime)
	if err != nil {
		return nil, fmt.Errorf("services: valuation scheduler: invalid VALUATION_TIME %q (want HH:MM): %w", cfg.ValuationTime, err)
	}

	retry := cfg.RetryInterval
	if retry == 0 {
		retry = defaultSchedulerRetryInterval
	}
	if retry < 0 {
		return nil, fmt.Errorf("services: valuation scheduler: RETRY_INTERVAL %s must not be negative", cfg.RetryInterval)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newTimer := cfg.NewTimer
	if newTimer == nil {
		newTimer = defaultSchedulerTimerFactory
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &ValuationScheduler{
		svc:           cfg.Valuator,
		cal:           cfg.Calendar,
		hour:          parsed.Hour(),
		minute:        parsed.Minute(),
		valuationTime: parsed.Format("15:04"),
		retryInterval: retry,
		loc:           loadNewYork(),
		now:           now,
		newTimer:      newTimer,
		logger:        logger,
	}, nil
}

// Run blocks until ctx is cancelled or Stop is called. It runs Backfill once
// on entry, then arms a daily timer for the next VALUATION_TIME in
// America/New_York and a retry timer every RetryInterval.
//
// Jobs run synchronously in this goroutine, so a long job delays the next
// tick rather than overlapping it; missed retry ticks coalesce into one
// pending run. Each job receives the Run context, so cancellation aborts its
// in-flight DB/market work promptly; Run waits for the in-flight job to
// return before exiting and stops both timers. Run must be called at most
// once per scheduler.
func (s *ValuationScheduler) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		cancel()
		return
	}
	s.cancel = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
		s.logger.Info("valuation scheduler stopped")
	}()

	s.logger.Info("valuation scheduler started",
		"valuation_time", s.valuationTime,
		"timezone", "America/New_York",
		"retry_interval", s.retryInterval,
	)

	s.runBackfill(ctx)
	if ctx.Err() != nil {
		return
	}

	startNow := s.now()
	daily := s.newTimer(s.nextDailyFire(startNow).Sub(startNow))
	defer daily.Stop()
	retry := s.newTimer(s.retryInterval)
	defer retry.Stop()

	var lastDailyDate core.Date
	for {
		select {
		case <-ctx.Done():
			return
		case <-daily.C():
			if ctx.Err() != nil {
				return
			}
			var delay time.Duration
			lastDailyDate, delay = s.runDaily(ctx, s.now(), lastDailyDate)
			if ctx.Err() != nil {
				return
			}
			daily.Reset(delay)
		case <-retry.C():
			if ctx.Err() != nil {
				return
			}
			s.runRetry(ctx)
			if ctx.Err() != nil {
				return
			}
			retry.Reset(s.retryInterval)
		}
	}
}

// Stop requests the scheduler to stop and cancels the context of any
// in-flight job. It is idempotent, safe to call before Run, and does not wait
// for Run to return (callers wait on their Run goroutine). A scheduler
// stopped before Run starts returns without running Backfill.
func (s *ValuationScheduler) Stop() {
	s.mu.Lock()
	s.stopped = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// nextDailyFire returns the next VALUATION_TIME instant in America/New_York
// strictly after now. Constructing the wall-clock time in the New York
// location for each date keeps DST transitions correct.
func (s *ValuationScheduler) nextDailyFire(now time.Time) time.Time {
	local := now.In(s.loc)
	candidate := time.Date(local.Year(), local.Month(), local.Day(), s.hour, s.minute, 0, 0, s.loc)
	if !candidate.After(now) {
		candidate = time.Date(local.Year(), local.Month(), local.Day()+1, s.hour, s.minute, 0, 0, s.loc)
	}
	return candidate
}

func (s *ValuationScheduler) runBackfill(ctx context.Context) {
	started := s.now()
	err := s.svc.Backfill(ctx)
	duration := s.now().Sub(started)
	if err != nil {
		if ctx.Err() != nil {
			s.logger.Info("valuation scheduler: startup backfill interrupted", "duration", duration)
			return
		}
		s.logger.Error("valuation scheduler: startup backfill failed; pending trackers retained for retry",
			"duration", duration, "err", err)
		return
	}
	s.logger.Info("valuation scheduler: startup backfill completed", "duration", duration)
}

// beforeValuationTime reports whether local's clock-of-day is before the
// configured VALUATION_TIME.
func (s *ValuationScheduler) beforeValuationTime(local time.Time) bool {
	return local.Hour() < s.hour || (local.Hour() == s.hour && local.Minute() < s.minute)
}

// runDaily handles one daily timer tick. It returns the last processed NY
// date and the delay until the next daily fire.
//
// A second tick for the same date is ignored so the daily job runs at most
// once per calendar day even if the timer re-fires. A tick that arrives
// before today's VALUATION_TIME (for example because a suspend/clock jump
// caused the timer to fire early on a later day) is re-armed for today's
// VALUATION_TIME without marking the date processed or running the job.
func (s *ValuationScheduler) runDaily(ctx context.Context, now time.Time, lastDate core.Date) (core.Date, time.Duration) {
	nextDelay := func() time.Duration {
		cur := s.now()
		return s.nextDailyFire(cur).Sub(cur)
	}
	local := now.In(s.loc)
	date := core.Date(local.Format(core.DateLayout))
	if date == lastDate {
		s.logger.Debug("valuation scheduler: duplicate daily tick ignored", "date", date)
		return lastDate, nextDelay()
	}
	if s.beforeValuationTime(local) {
		s.logger.Info("valuation scheduler: daily tick before VALUATION_TIME; re-arming for today",
			"date", date, "now", local.Format(time.RFC3339), "valuation_time", s.valuationTime)
		return lastDate, s.nextDailyFire(now).Sub(now)
	}

	// Date marker: UTC midnight of the NY calendar date (YYYY-MM-DD in its
	// own Location), matching SchedulerCalendar.Session's convention.
	marker := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	sess, err := s.cal.Session(ctx, marker)
	if err != nil {
		if ctx.Err() != nil {
			s.logger.Info("valuation scheduler: daily tick interrupted during calendar lookup", "date", date)
			return date, nextDelay()
		}
		s.logger.Error("valuation scheduler: calendar lookup failed; skipping daily valuation",
			"date", date, "err", err)
		return date, nextDelay()
	}
	if !sess.IsTradingDay {
		s.logger.Info("valuation scheduler: non-trading day; skipping daily valuation",
			"date", date, "status", sess.Status)
		return date, nextDelay()
	}

	started := s.now()
	err = s.svc.DailyRecompute(ctx)
	duration := s.now().Sub(started)
	if err != nil {
		if ctx.Err() != nil {
			s.logger.Info("valuation scheduler: daily valuation interrupted by shutdown",
				"date", date, "duration", duration)
			return date, nextDelay()
		}
		s.logger.Error("valuation scheduler: daily valuation failed; pending trackers retained for retry",
			"date", date, "duration", duration, "err", err)
		return date, nextDelay()
	}
	s.logger.Info("valuation scheduler: daily valuation completed",
		"date", date, "duration", duration)
	return date, nextDelay()
}

func (s *ValuationScheduler) runRetry(ctx context.Context) {
	now := s.now()
	// Clean behind-horizon live trackers are only eligible at or after
	// VALUATION_TIME in New York so retry ticks between the session close and
	// the daily job do not pre-empt the daily recompute. Dirty trackers are
	// always drained.
	allowCleanLive := !s.beforeValuationTime(now.In(s.loc))
	started := now
	err := s.svc.DrainDirty(ctx, allowCleanLive)
	duration := s.now().Sub(started)
	if err != nil {
		if ctx.Err() != nil {
			s.logger.Info("valuation scheduler: retry sweep interrupted by shutdown",
				"duration", duration)
			return
		}
		s.logger.Error("valuation scheduler: retry sweep failed; pending trackers retained for next tick",
			"duration", duration, "err", err)
		return
	}
	s.logger.Info("valuation scheduler: retry sweep completed", "duration", duration)
}
