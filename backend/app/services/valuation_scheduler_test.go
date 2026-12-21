package services

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// --- fake clock / timers ---

type fakeSchedClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeSchedClock(now time.Time) *fakeSchedClock {
	return &fakeSchedClock{now: now}
}

func (c *fakeSchedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeSchedClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

type timerEvent struct {
	timer *fakeSchedTimer
	kind  string // "new", "reset", "stop"
	d     time.Duration
}

type fakeSchedTimer struct {
	ch      chan time.Time
	factory *fakeSchedTimerFactory
}

func (t *fakeSchedTimer) C() <-chan time.Time { return t.ch }

func (t *fakeSchedTimer) Stop() bool {
	t.factory.recordNonBlocking(timerEvent{timer: t, kind: "stop"})
	return true
}

func (t *fakeSchedTimer) Reset(d time.Duration) bool {
	// Mirror Go 1.23+ timer semantics: Reset discards any stale tick.
	select {
	case <-t.ch:
	default:
	}
	t.factory.record(timerEvent{timer: t, kind: "reset", d: d})
	return true
}

// Fire delivers a tick to the timer without blocking, mirroring a timer
// channel that coalesces ticks while the scheduler is busy.
func (t *fakeSchedTimer) Fire(at time.Time) {
	select {
	case t.ch <- at:
	default:
	}
}

type fakeSchedTimerFactory struct {
	events chan timerEvent
}

func newFakeSchedTimerFactory() *fakeSchedTimerFactory {
	return &fakeSchedTimerFactory{events: make(chan timerEvent, 128)}
}

func (f *fakeSchedTimerFactory) NewTimer(d time.Duration) SchedulerTimer {
	timer := &fakeSchedTimer{ch: make(chan time.Time, 1), factory: f}
	f.record(timerEvent{timer: timer, kind: "new", d: d})
	return timer
}

func (f *fakeSchedTimerFactory) record(ev timerEvent) {
	f.events <- ev
}

func (f *fakeSchedTimerFactory) recordNonBlocking(ev timerEvent) {
	select {
	case f.events <- ev:
	default:
	}
}

func (f *fakeSchedTimerFactory) next(t *testing.T) timerEvent {
	t.Helper()
	select {
	case ev := <-f.events:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fake scheduler timer event")
		return timerEvent{}
	}
}

// --- fake calendar ---

type fakeSchedCalendar struct {
	mu        sync.Mutex
	overrides map[core.Date]clients.Session
	err       error
	calls     []core.Date
}

func newFakeSchedCalendar() *fakeSchedCalendar {
	return &fakeSchedCalendar{overrides: make(map[core.Date]clients.Session)}
}

func (c *fakeSchedCalendar) set(date core.Date, sess clients.Session) {
	c.mu.Lock()
	c.overrides[date] = sess
	c.mu.Unlock()
}

func (c *fakeSchedCalendar) setErr(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
}

func (c *fakeSchedCalendar) callDates() []core.Date {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]core.Date(nil), c.calls...)
}

func (c *fakeSchedCalendar) Session(_ context.Context, date time.Time) (clients.Session, error) {
	d := core.Date(date.Format(core.DateLayout))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, d)
	if c.err != nil {
		return clients.Session{}, c.err
	}
	if sess, ok := c.overrides[d]; ok {
		return sess, nil
	}
	return svcCalendarSession(d), nil
}

// --- fake valuator ---

type fakeSchedValuator struct {
	mu            sync.Mutex
	backfillCalls int
	dailyCalls    int
	drainCalls    int
	backfillErr   error
	dailyErr      error
	drainErr      error

	backfillHook func(context.Context) error
	dailyHook    func(context.Context) error
	drainHook    func(context.Context) error

	drainAllows []bool
}

func (f *fakeSchedValuator) Backfill(ctx context.Context) error {
	f.mu.Lock()
	f.backfillCalls++
	hook, err := f.backfillHook, f.backfillErr
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx)
	}
	return err
}

func (f *fakeSchedValuator) DailyRecompute(ctx context.Context) error {
	f.mu.Lock()
	f.dailyCalls++
	hook, err := f.dailyHook, f.dailyErr
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx)
	}
	return err
}

func (f *fakeSchedValuator) DrainDirty(ctx context.Context, allowCleanLive bool) error {
	f.mu.Lock()
	f.drainCalls++
	f.drainAllows = append(f.drainAllows, allowCleanLive)
	hook, err := f.drainHook, f.drainErr
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx)
	}
	return err
}

func (f *fakeSchedValuator) drainAllowFlags() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.drainAllows...)
}

func (f *fakeSchedValuator) calls() (backfill, daily, drain int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.backfillCalls, f.dailyCalls, f.drainCalls
}

func (f *fakeSchedValuator) setBackfillErr(err error) {
	f.mu.Lock()
	f.backfillErr = err
	f.mu.Unlock()
}

func (f *fakeSchedValuator) setDailyHook(fn func(context.Context) error) {
	f.mu.Lock()
	f.dailyHook = fn
	f.mu.Unlock()
}

func (f *fakeSchedValuator) setDrainErr(err error) {
	f.mu.Lock()
	f.drainErr = err
	f.mu.Unlock()
}

func (f *fakeSchedValuator) setDrainHook(fn func(context.Context) error) {
	f.mu.Lock()
	f.drainHook = fn
	f.mu.Unlock()
}

// --- harness ---

type schedSafeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *schedSafeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *schedSafeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type schedHarness struct {
	t      *testing.T
	clock  *fakeSchedClock
	timers *fakeSchedTimerFactory
	val    *fakeSchedValuator
	cal    *fakeSchedCalendar
	sched  *ValuationScheduler
	cancel context.CancelFunc
	done   chan struct{}
	daily  *fakeSchedTimer
	retry  *fakeSchedTimer
}

type schedHarnessOpt func(*ValuationSchedulerConfig)

type schedInitialTimers struct {
	daily    *fakeSchedTimer
	retry    *fakeSchedTimer
	dailyDur time.Duration
	retryDur time.Duration
}

func newSchedHarness(t *testing.T, start time.Time, opts ...schedHarnessOpt) *schedHarness {
	t.Helper()
	h := &schedHarness{
		t:      t,
		clock:  newFakeSchedClock(start),
		timers: newFakeSchedTimerFactory(),
		val:    &fakeSchedValuator{},
		cal:    newFakeSchedCalendar(),
		done:   make(chan struct{}),
	}
	cfg := ValuationSchedulerConfig{
		Valuator:      h.val,
		Calendar:      h.cal,
		ValuationTime: "16:30",
		RetryInterval: 15 * time.Minute,
		Now:           h.clock.Now,
		NewTimer:      h.timers.NewTimer,
		Logger:        discardLogger(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	sched, err := NewValuationScheduler(cfg)
	if err != nil {
		t.Fatalf("NewValuationScheduler: %v", err)
	}
	h.sched = sched
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		defer close(h.done)
		sched.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		sched.Stop()
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
			t.Errorf("scheduler did not stop during cleanup")
		}
	})
	return h
}

func (h *schedHarness) waitInitialTimers() schedInitialTimers {
	h.t.Helper()
	var news []timerEvent
	for len(news) < 2 {
		ev := h.timers.next(h.t)
		if ev.kind == "new" {
			news = append(news, ev)
		}
	}
	out := schedInitialTimers{
		daily:    news[0].timer,
		retry:    news[1].timer,
		dailyDur: news[0].d,
		retryDur: news[1].d,
	}
	h.daily, h.retry = out.daily, out.retry
	return out
}

func (h *schedHarness) waitTimerEvent(timer *fakeSchedTimer, kind string) timerEvent {
	h.t.Helper()
	for {
		ev := h.timers.next(h.t)
		if ev.timer == timer && ev.kind == kind {
			return ev
		}
	}
}

func (h *schedHarness) fireDaily(at time.Time) {
	h.clock.Set(at)
	h.daily.Fire(at)
}

func (h *schedHarness) fireRetry(at time.Time) {
	h.clock.Set(at)
	h.retry.Fire(at)
}

func schedNYTime(year int, month time.Month, day, hour, min int) time.Time {
	return time.Date(year, month, day, hour, min, 0, 0, loadNewYork())
}

// --- config validation ---

func TestNewValuationSchedulerValidation(t *testing.T) {
	val := &fakeSchedValuator{}
	cal := newFakeSchedCalendar()

	tests := []struct {
		name    string
		cfg     ValuationSchedulerConfig
		wantErr string
	}{
		{
			name:    "nil valuator",
			cfg:     ValuationSchedulerConfig{Calendar: cal},
			wantErr: "Valuator",
		},
		{
			name:    "nil calendar",
			cfg:     ValuationSchedulerConfig{Valuator: val},
			wantErr: "Calendar",
		},
		{
			name:    "hour out of range",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "25:00"},
			wantErr: "VALUATION_TIME",
		},
		{
			name:    "minute out of range",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "16:60"},
			wantErr: "VALUATION_TIME",
		},
		{
			name:    "seconds included",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "16:30:00"},
			wantErr: "VALUATION_TIME",
		},
		{
			name:    "not a time",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "abc"},
			wantErr: "VALUATION_TIME",
		},
		{
			name:    "single digit hour",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "4:30"},
			wantErr: "VALUATION_TIME",
		},
		{
			name:    "negative retry interval",
			cfg:     ValuationSchedulerConfig{Valuator: val, Calendar: cal, ValuationTime: "16:30", RetryInterval: -time.Minute},
			wantErr: "RETRY_INTERVAL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewValuationScheduler(tt.cfg); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewValuationScheduler err = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}

	t.Run("defaults", func(t *testing.T) {
		s, err := NewValuationScheduler(ValuationSchedulerConfig{Valuator: val, Calendar: cal})
		if err != nil {
			t.Fatalf("NewValuationScheduler: %v", err)
		}
		if s.valuationTime != "16:30" || s.hour != 16 || s.minute != 30 {
			t.Errorf("default valuation time = %q (%d:%d), want 16:30", s.valuationTime, s.hour, s.minute)
		}
		if s.retryInterval != 15*time.Minute {
			t.Errorf("default retry interval = %s, want 15m", s.retryInterval)
		}
		if s.loc == nil || s.loc.String() != "America/New_York" {
			t.Errorf("location = %v, want America/New_York", s.loc)
		}
	})

	t.Run("custom", func(t *testing.T) {
		s, err := NewValuationScheduler(ValuationSchedulerConfig{
			Valuator:      val,
			Calendar:      cal,
			ValuationTime: "09:05",
			RetryInterval: 5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("NewValuationScheduler: %v", err)
		}
		if s.valuationTime != "09:05" || s.hour != 9 || s.minute != 5 {
			t.Errorf("valuation time = %q (%d:%d), want 09:05", s.valuationTime, s.hour, s.minute)
		}
		if s.retryInterval != 5*time.Minute {
			t.Errorf("retry interval = %s, want 5m", s.retryInterval)
		}
	})
}

func TestValuationSchedulerNextDailyFireDST(t *testing.T) {
	s, err := NewValuationScheduler(ValuationSchedulerConfig{
		Valuator:      &fakeSchedValuator{},
		Calendar:      newFakeSchedCalendar(),
		ValuationTime: "16:30",
		Logger:        discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewValuationScheduler: %v", err)
	}

	tests := []struct {
		name     string
		now      time.Time
		want     time.Time
		wantWait time.Duration
	}{
		{
			name:     "winter EST fires at 21:30Z",
			now:      time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC), // 09:00 EST
			want:     time.Date(2026, 12, 18, 21, 30, 0, 0, time.UTC),
			wantWait: 7*time.Hour + 30*time.Minute,
		},
		{
			name:     "summer EDT fires at 20:30Z",
			now:      time.Date(2026, 7, 10, 13, 0, 0, 0, time.UTC), // 09:00 EDT
			want:     time.Date(2026, 7, 10, 20, 30, 0, 0, time.UTC),
			wantWait: 7*time.Hour + 30*time.Minute,
		},
		{
			name:     "spring forward day",
			now:      schedNYTime(2026, 3, 7, 17, 0),  // Saturday EST
			want:     schedNYTime(2026, 3, 8, 16, 30), // Sunday EDT = 20:30Z
			wantWait: 22*time.Hour + 30*time.Minute,
		},
		{
			name:     "fall back day",
			now:      schedNYTime(2026, 10, 31, 17, 0), // Saturday EDT
			want:     schedNYTime(2026, 11, 1, 16, 30), // Sunday EST = 21:30Z
			wantWait: 24*time.Hour + 30*time.Minute,
		},
		{
			name:     "exact fire time rolls to next day",
			now:      schedNYTime(2026, 12, 18, 16, 30),
			want:     schedNYTime(2026, 12, 19, 16, 30),
			wantWait: 24 * time.Hour,
		},
		{
			name:     "just after fire time rolls to next day",
			now:      schedNYTime(2026, 12, 18, 16, 30).Add(time.Second),
			want:     schedNYTime(2026, 12, 19, 16, 30),
			wantWait: 24*time.Hour - time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := s.nextDailyFire(tt.now)
			if !got.Equal(tt.want) {
				t.Errorf("nextDailyFire = %s, want %s", got.UTC(), tt.want.UTC())
			}
			if got.Sub(tt.now) != tt.wantWait {
				t.Errorf("wait = %s, want %s", got.Sub(tt.now), tt.wantWait)
			}
		})
	}
}

// --- daily job scheduling ---

func TestValuationSchedulerDailyFiresAtValuationTimeNY(t *testing.T) {
	tests := []struct {
		name     string
		start    time.Time
		fire     time.Time
		fireUTC  time.Time
		fireDate core.Date
	}{
		{
			name:     "winter EST 21:30Z",
			start:    schedNYTime(2026, 12, 18, 9, 0),
			fire:     schedNYTime(2026, 12, 18, 16, 30),
			fireUTC:  time.Date(2026, 12, 18, 21, 30, 0, 0, time.UTC),
			fireDate: "2026-12-18",
		},
		{
			name:     "summer EDT 20:30Z",
			start:    schedNYTime(2026, 7, 10, 9, 0),
			fire:     schedNYTime(2026, 7, 10, 16, 30),
			fireUTC:  time.Date(2026, 7, 10, 20, 30, 0, 0, time.UTC),
			fireDate: "2026-07-10",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.fire.Equal(tt.fireUTC) {
				t.Fatalf("test fixture: fire %s != %s", tt.fire.UTC(), tt.fireUTC)
			}
			h := newSchedHarness(t, tt.start)
			init := h.waitInitialTimers()
			if init.dailyDur != 7*time.Hour+30*time.Minute {
				t.Errorf("initial daily wait = %s, want 7h30m (16:30 NY)", init.dailyDur)
			}
			if init.retryDur != 15*time.Minute {
				t.Errorf("initial retry wait = %s, want 15m", init.retryDur)
			}
			if b, d, r := h.val.calls(); b != 1 || d != 0 || r != 0 {
				t.Fatalf("startup calls = backfill:%d daily:%d drain:%d, want 1/0/0", b, d, r)
			}

			h.fireDaily(tt.fire)
			ev := h.waitTimerEvent(h.daily, "reset")
			if ev.d != 24*time.Hour {
				t.Errorf("next daily wait = %s, want 24h", ev.d)
			}
			if _, d, r := h.val.calls(); d != 1 || r != 0 {
				t.Fatalf("after daily tick calls = daily:%d drain:%d, want 1/0", d, r)
			}
			if got := h.cal.callDates(); len(got) != 1 || got[0] != tt.fireDate {
				t.Errorf("calendar dates = %v, want [%s]", got, tt.fireDate)
			}

			// Re-firing the daily timer for the same NY date must not run twice.
			h.fireDaily(tt.fire)
			h.waitTimerEvent(h.daily, "reset")
			if _, d, _ := h.val.calls(); d != 1 {
				t.Errorf("duplicate daily tick ran job: daily calls = %d, want 1", d)
			}
			if got := h.cal.callDates(); len(got) != 1 {
				t.Errorf("duplicate daily tick hit calendar: dates = %v", got)
			}
		})
	}
}

func TestValuationSchedulerSkipsWeekendAndHoliday(t *testing.T) {
	t.Run("weekend", func(t *testing.T) {
		// Friday 2026-12-18 after the close; next fire is Saturday 16:30.
		h := newSchedHarness(t, schedNYTime(2026, 12, 18, 17, 0))
		init := h.waitInitialTimers()
		if init.dailyDur != 23*time.Hour+30*time.Minute {
			t.Errorf("initial daily wait = %s, want 23h30m to Saturday 16:30", init.dailyDur)
		}

		sat := schedNYTime(2026, 12, 19, 16, 30)
		h.fireDaily(sat)
		if ev := h.waitTimerEvent(h.daily, "reset"); ev.d != 24*time.Hour {
			t.Errorf("Saturday next daily wait = %s, want 24h", ev.d)
		}
		if _, d, _ := h.val.calls(); d != 0 {
			t.Fatalf("daily job ran on Saturday: daily calls = %d", d)
		}

		// The dirty retry drain still runs on non-trading days.
		h.fireRetry(sat)
		if ev := h.waitTimerEvent(h.retry, "reset"); ev.d != 15*time.Minute {
			t.Errorf("retry wait = %s, want 15m", ev.d)
		}
		if _, _, r := h.val.calls(); r != 1 {
			t.Errorf("retry drain calls on Saturday = %d, want 1", r)
		}
		if flags := h.val.drainAllowFlags(); len(flags) != 1 || !flags[0] {
			t.Errorf("retry tick at 16:30 passed allowCleanLive=%v, want true", flags)
		}

		sun := schedNYTime(2026, 12, 20, 16, 30)
		h.fireDaily(sun)
		h.waitTimerEvent(h.daily, "reset")
		if _, d, _ := h.val.calls(); d != 0 {
			t.Fatalf("daily job ran on Sunday: daily calls = %d", d)
		}

		mon := schedNYTime(2026, 12, 21, 16, 30)
		h.fireDaily(mon)
		h.waitTimerEvent(h.daily, "reset")
		if _, d, _ := h.val.calls(); d != 1 {
			t.Fatalf("daily job did not run on Monday: daily calls = %d", d)
		}
		dates := h.cal.callDates()
		want := []core.Date{"2026-12-19", "2026-12-20", "2026-12-21"}
		if len(dates) != len(want) {
			t.Fatalf("calendar dates = %v, want %v", dates, want)
		}
		for i := range want {
			if dates[i] != want[i] {
				t.Errorf("calendar date[%d] = %s, want %s", i, dates[i], want[i])
			}
		}
	})

	t.Run("holiday", func(t *testing.T) {
		// Thursday 2026-12-24 after the close; Friday 2026-12-25 is a holiday.
		h := newSchedHarness(t, schedNYTime(2026, 12, 24, 17, 0))
		h.cal.set("2026-12-25", clients.Session{Date: "2026-12-25", Status: "holiday"})
		init := h.waitInitialTimers()
		if init.dailyDur != 23*time.Hour+30*time.Minute {
			t.Errorf("initial daily wait = %s, want 23h30m to Friday 16:30", init.dailyDur)
		}
		h.fireDaily(schedNYTime(2026, 12, 25, 16, 30))
		h.waitTimerEvent(h.daily, "reset")
		if _, d, _ := h.val.calls(); d != 0 {
			t.Fatalf("daily job ran on holiday: daily calls = %d", d)
		}
		if got := h.cal.callDates(); len(got) != 1 || got[0] != "2026-12-25" {
			t.Errorf("calendar dates = %v, want [2026-12-25]", got)
		}
	})
}

func TestValuationSchedulerEarlyCloseAndBeforeValuationTime(t *testing.T) {
	earlyClose := func() clients.Session {
		closeUTC := schedNYTime(2026, 11, 27, 13, 0).UTC()
		return clients.Session{
			Date:            "2026-11-27",
			Status:          "early_close",
			IsTradingDay:    true,
			IsEarlyClose:    true,
			SessionCloseUTC: &closeUTC,
		}
	}

	t.Run("fires at 16:30 on early close day", func(t *testing.T) {
		h := newSchedHarness(t, schedNYTime(2026, 11, 27, 12, 0))
		h.cal.set("2026-11-27", earlyClose())
		init := h.waitInitialTimers()
		if init.dailyDur != 4*time.Hour+30*time.Minute {
			t.Errorf("initial daily wait = %s, want 4h30m (16:30, not 13:00 close)", init.dailyDur)
		}

		// Just before VALUATION_TIME the job has not run.
		h.clock.Set(schedNYTime(2026, 11, 27, 16, 29))
		if _, d, _ := h.val.calls(); d != 0 {
			t.Fatalf("daily job ran before VALUATION_TIME: daily calls = %d", d)
		}

		h.fireDaily(schedNYTime(2026, 11, 27, 16, 30))
		if ev := h.waitTimerEvent(h.daily, "reset"); ev.d != 24*time.Hour {
			t.Errorf("next daily wait = %s, want 24h", ev.d)
		}
		if _, d, _ := h.val.calls(); d != 1 {
			t.Fatalf("daily calls after 16:30 early close tick = %d, want 1", d)
		}
	})

	t.Run("armed one minute before valuation time", func(t *testing.T) {
		h := newSchedHarness(t, schedNYTime(2026, 11, 27, 16, 29))
		h.cal.set("2026-11-27", earlyClose())
		init := h.waitInitialTimers()
		if init.dailyDur != time.Minute {
			t.Errorf("initial daily wait = %s, want 1m", init.dailyDur)
		}
		if _, d, _ := h.val.calls(); d != 0 {
			t.Fatalf("daily job ran at startup before VALUATION_TIME: daily calls = %d", d)
		}
		h.fireDaily(schedNYTime(2026, 11, 27, 16, 30))
		h.waitTimerEvent(h.daily, "reset")
		if _, d, _ := h.val.calls(); d != 1 {
			t.Fatalf("daily calls at 16:30 = %d, want 1", d)
		}
	})
}

func TestValuationSchedulerCalendarErrorSkipsAndRecovers(t *testing.T) {
	buf := &schedSafeBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := newSchedHarness(t, schedNYTime(2026, 12, 16, 17, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Logger = logger
	})
	init := h.waitInitialTimers()
	if init.dailyDur != 23*time.Hour+30*time.Minute {
		t.Fatalf("initial daily wait = %s, want 23h30m", init.dailyDur)
	}

	h.cal.setErr(errors.New("calendar unavailable"))
	h.fireDaily(schedNYTime(2026, 12, 17, 16, 30))
	if ev := h.waitTimerEvent(h.daily, "reset"); ev.d != 24*time.Hour {
		t.Errorf("next daily wait = %s, want 24h", ev.d)
	}
	if _, d, _ := h.val.calls(); d != 0 {
		t.Fatalf("daily job ran despite calendar failure: daily calls = %d", d)
	}
	if got := buf.String(); !strings.Contains(got, "calendar lookup failed") || !strings.Contains(got, "calendar unavailable") {
		t.Errorf("logs missing calendar failure: %s", got)
	}

	h.cal.setErr(nil)
	h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.daily, "reset")
	if _, d, _ := h.val.calls(); d != 1 {
		t.Fatalf("daily job did not recover next day: daily calls = %d", d)
	}
}

// --- retry drain ---

func TestValuationSchedulerRetryDrainEveryInterval(t *testing.T) {
	start := schedNYTime(2026, 12, 18, 9, 0)
	h := newSchedHarness(t, start)
	init := h.waitInitialTimers()
	if init.retryDur != 15*time.Minute {
		t.Fatalf("initial retry wait = %s, want 15m", init.retryDur)
	}

	for i := 1; i <= 3; i++ {
		fireAt := start.Add(time.Duration(i) * 15 * time.Minute)
		h.fireRetry(fireAt)
		if ev := h.waitTimerEvent(h.retry, "reset"); ev.d != 15*time.Minute {
			t.Fatalf("retry reset[%d] wait = %s, want 15m", i, ev.d)
		}
		if _, _, r := h.val.calls(); r != i {
			t.Fatalf("drain calls after tick %d = %d", i, r)
		}
	}
	if _, d, _ := h.val.calls(); d != 0 {
		t.Errorf("daily job ran on retry ticks: daily calls = %d", d)
	}
	for i, allow := range h.val.drainAllowFlags() {
		if allow {
			t.Errorf("retry tick %d before VALUATION_TIME passed allowCleanLive=true", i+1)
		}
	}
}

func TestValuationSchedulerRetryFailureLoggedAndRetriedNextTick(t *testing.T) {
	buf := &schedSafeBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	start := schedNYTime(2026, 12, 18, 9, 0)
	h := newSchedHarness(t, start, func(cfg *ValuationSchedulerConfig) {
		cfg.Logger = logger
	})
	h.val.setDrainErr(errors.New("db unavailable"))
	h.waitInitialTimers()

	h.fireRetry(start.Add(15 * time.Minute))
	if ev := h.waitTimerEvent(h.retry, "reset"); ev.d != 15*time.Minute {
		t.Errorf("retry reset wait = %s, want 15m", ev.d)
	}
	if _, _, r := h.val.calls(); r != 1 {
		t.Fatalf("drain calls = %d, want 1", r)
	}
	if got := buf.String(); !strings.Contains(got, "retry sweep failed") || !strings.Contains(got, "db unavailable") {
		t.Errorf("logs missing retry failure: %s", got)
	}

	h.val.setDrainErr(nil)
	h.fireRetry(start.Add(30 * time.Minute))
	h.waitTimerEvent(h.retry, "reset")
	if _, _, r := h.val.calls(); r != 2 {
		t.Fatalf("drain calls after retry = %d, want 2", r)
	}
	if got := strings.Count(buf.String(), "retry sweep failed"); got != 1 {
		t.Errorf("failure logged %d times, want 1", got)
	}
}

// --- startup backfill ---

func TestValuationSchedulerStartupBackfill(t *testing.T) {
	t.Run("runs once before timers", func(t *testing.T) {
		start := schedNYTime(2026, 12, 18, 9, 0)
		h := newSchedHarness(t, start)
		h.waitInitialTimers()
		if b, d, r := h.val.calls(); b != 1 || d != 0 || r != 0 {
			t.Fatalf("after startup calls = backfill:%d daily:%d drain:%d, want 1/0/0", b, d, r)
		}
		h.fireRetry(start.Add(15 * time.Minute))
		h.waitTimerEvent(h.retry, "reset")
		h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
		h.waitTimerEvent(h.daily, "reset")
		if b, d, r := h.val.calls(); b != 1 || d != 1 || r != 1 {
			t.Fatalf("after ticks calls = backfill:%d daily:%d drain:%d, want 1/1/1", b, d, r)
		}
	})

	t.Run("failure logged and retried by drain tick", func(t *testing.T) {
		buf := &schedSafeBuffer{}
		logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		start := schedNYTime(2026, 12, 18, 9, 0)
		h := newSchedHarness(t, start, func(cfg *ValuationSchedulerConfig) {
			cfg.Logger = logger
		})
		h.val.setBackfillErr(errors.New("mds down"))
		h.val.setDrainErr(errors.New("still down"))
		h.waitInitialTimers()
		if b, _, _ := h.val.calls(); b != 1 {
			t.Fatalf("backfill calls = %d, want 1", b)
		}
		got := buf.String()
		if !strings.Contains(got, "startup backfill failed") || !strings.Contains(got, "mds down") {
			t.Errorf("logs missing backfill failure: %s", got)
		}

		// Retry tick retries; while failing it logs and keeps going.
		h.fireRetry(start.Add(15 * time.Minute))
		h.waitTimerEvent(h.retry, "reset")
		if _, _, r := h.val.calls(); r != 1 {
			t.Fatalf("drain calls = %d, want 1", r)
		}
		if !strings.Contains(buf.String(), "retry sweep failed") {
			t.Errorf("logs missing retry failure: %s", buf.String())
		}

		// Next tick succeeds once the market data source recovers.
		h.val.setDrainErr(nil)
		h.fireRetry(start.Add(30 * time.Minute))
		h.waitTimerEvent(h.retry, "reset")
		if _, _, r := h.val.calls(); r != 2 {
			t.Fatalf("drain calls after recovery = %d, want 2", r)
		}
		if b, _, _ := h.val.calls(); b != 1 {
			t.Errorf("backfill re-ran: calls = %d, want 1", b)
		}
	})
}

// --- serialization / coalescing ---

func TestValuationSchedulerSerializesLongJobs(t *testing.T) {
	start := schedNYTime(2026, 12, 18, 16, 0)
	h := newSchedHarness(t, start)

	dailyStarted := make(chan struct{})
	releaseDaily := make(chan struct{})
	var orderMu sync.Mutex
	var order []string
	h.val.setDailyHook(func(context.Context) error {
		orderMu.Lock()
		order = append(order, "daily_start")
		orderMu.Unlock()
		close(dailyStarted)
		<-releaseDaily
		orderMu.Lock()
		order = append(order, "daily_end")
		orderMu.Unlock()
		return nil
	})
	h.val.setDrainHook(func(context.Context) error {
		orderMu.Lock()
		order = append(order, "drain")
		orderMu.Unlock()
		return nil
	})
	h.waitInitialTimers()

	fireAt := schedNYTime(2026, 12, 18, 16, 30)
	h.fireDaily(fireAt)
	<-dailyStarted

	// Retry ticks arriving while the daily job runs must not overlap and must
	// coalesce into a single pending run.
	h.fireRetry(fireAt.Add(15 * time.Minute))
	h.fireRetry(fireAt.Add(30 * time.Minute))
	if _, d, r := h.val.calls(); d != 1 || r != 0 {
		t.Fatalf("while daily blocked calls = daily:%d drain:%d, want 1/0", d, r)
	}

	close(releaseDaily)
	h.waitTimerEvent(h.daily, "reset")
	if ev := h.waitTimerEvent(h.retry, "reset"); ev.d != 15*time.Minute {
		t.Errorf("retry reset wait = %s, want 15m", ev.d)
	}
	if _, d, r := h.val.calls(); d != 1 || r != 1 {
		t.Fatalf("after release calls = daily:%d drain:%d, want 1/1", d, r)
	}

	orderMu.Lock()
	gotOrder := strings.Join(order, ",")
	orderMu.Unlock()
	if gotOrder != "daily_start,daily_end,drain" {
		t.Errorf("job order = %q, want daily_start,daily_end,drain", gotOrder)
	}
}

// --- daily job selection through the real ValuationService ---

type schedNoBackfillValuator struct {
	*ValuationService
}

func (schedNoBackfillValuator) Backfill(context.Context) error { return nil }

func TestValuationSchedulerDailyJobSelection(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	ended := valTime(2026, 12, 10, 15, 0)
	mk := func(id string, mode core.Mode) core.Tracker {
		tr := newValTracker(mode)
		tr.ID = id
		tr.Key = id
		return tr
	}

	liveClean := mk("live-clean", core.ModeLive)
	store.addTracker(liveClean)

	liveArchived := mk("live-archived", core.ModeLive)
	liveArchived.Archived = true
	store.addTracker(liveArchived)

	btClean := mk("bt-clean", core.ModeBacktest)
	btClean.EndedAt = &ended
	store.addTracker(btClean)

	btDirty := mk("bt-dirty", core.ModeBacktest)
	btDirty.EndedAt = &ended
	btDirty.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(btDirty)

	btArchivedDirty := mk("bt-archived-dirty", core.ModeBacktest)
	btArchivedDirty.EndedAt = &ended
	btArchivedDirty.Archived = true
	btArchivedDirty.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(btArchivedDirty)

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return schedNYTime(2026, 12, 18, 16, 30) },
		Logger: discardLogger(),
	})

	h := newSchedHarness(t, schedNYTime(2026, 12, 18, 16, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Valuator = schedNoBackfillValuator{svc}
	})
	h.waitInitialTimers()
	h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.daily, "reset")

	if got := store.lockCounts["live-clean"]; got != 1 {
		t.Errorf("live-clean lock count = %d, want 1", got)
	}
	if got := store.lockCounts["live-archived"]; got != 0 {
		t.Errorf("live-archived lock count = %d, want 0", got)
	}
	if got := store.lockCounts["bt-clean"]; got != 0 {
		t.Errorf("bt-clean lock count = %d, want 0", got)
	}
	if got := store.lockCounts["bt-dirty"]; got != 1 {
		t.Errorf("bt-dirty lock count = %d, want 1", got)
	}
	if got := store.lockCounts["bt-archived-dirty"]; got != 0 {
		t.Errorf("bt-archived-dirty lock count = %d, want 0", got)
	}
	if d := store.dirtyFrom("bt-dirty"); d != nil {
		t.Errorf("bt-dirty marker = %s, want cleared", *d)
	}
	if d := store.dirtyFrom("bt-archived-dirty"); d == nil || *d != "2026-12-05" {
		t.Errorf("bt-archived-dirty marker = %v, want retained 2026-12-05", d)
	}
	if rows := store.dailyRows("live-clean"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Errorf("live-clean rows = %v, want through %s", valRowDates(rows), valHorizon)
	}
	if rows := store.dailyRows("bt-dirty"); len(rows) == 0 || rows[len(rows)-1].TradeDate != "2026-12-10" {
		t.Errorf("bt-dirty rows = %v, want through 2026-12-10", valRowDates(rows))
	}
	if rows := store.dailyRows("live-archived"); len(rows) != 0 {
		t.Errorf("live-archived rows = %v, want none", valRowDates(rows))
	}
	if rows := store.dailyRows("bt-clean"); len(rows) != 0 {
		t.Errorf("bt-clean rows = %v, want none", valRowDates(rows))
	}
}

// --- ValuationService DailyRecompute / DrainDirty unit tests ---

func schedServiceTracker(id string, mode core.Mode) core.Tracker {
	tr := newValTracker(mode)
	tr.ID = id
	tr.Key = id
	return tr
}

func TestValuationServiceDailyRecomputeSelection(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	ended := valTime(2026, 12, 10, 15, 0)

	liveClean := schedServiceTracker("live-clean", core.ModeLive)
	store.addTracker(liveClean)

	liveDirty := schedServiceTracker("live-dirty", core.ModeLive)
	liveDirty.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(liveDirty)

	liveUptoDate := schedServiceTracker("live-uptodate", core.ModeLive)
	store.addTracker(liveUptoDate)
	store.setDaily("live-uptodate", core.DailyRow{TradeDate: valHorizon, Equity: valDec("1")})

	liveArchived := schedServiceTracker("live-archived", core.ModeLive)
	liveArchived.Archived = true
	store.addTracker(liveArchived)

	liveArchivedDirty := schedServiceTracker("live-archived-dirty", core.ModeLive)
	liveArchivedDirty.Archived = true
	liveArchivedDirty.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(liveArchivedDirty)

	btClean := schedServiceTracker("bt-clean", core.ModeBacktest)
	btClean.EndedAt = &ended
	store.addTracker(btClean)

	btDirty := schedServiceTracker("bt-dirty", core.ModeBacktest)
	btDirty.EndedAt = &ended
	btDirty.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(btDirty)

	btArchived := schedServiceTracker("bt-archived", core.ModeBacktest)
	btArchived.EndedAt = &ended
	btArchived.Archived = true
	store.addTracker(btArchived)

	btArchivedDirty := schedServiceTracker("bt-archived-dirty", core.ModeBacktest)
	btArchivedDirty.EndedAt = &ended
	btArchivedDirty.Archived = true
	btArchivedDirty.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(btArchivedDirty)

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})
	if err := svc.DailyRecompute(context.Background()); err != nil {
		t.Fatalf("DailyRecompute: %v", err)
	}

	wantLocks := map[string]int{
		"live-clean":          1,
		"live-dirty":          1,
		"live-uptodate":       1,
		"live-archived":       0,
		"live-archived-dirty": 0,
		"bt-clean":            0,
		"bt-dirty":            1,
		"bt-archived":         0,
		"bt-archived-dirty":   0,
	}
	for id, want := range wantLocks {
		if got := store.lockCounts[id]; got != want {
			t.Errorf("%s lock count = %d, want %d", id, got, want)
		}
	}
	if d := store.dirtyFrom("live-dirty"); d != nil {
		t.Errorf("live-dirty marker = %s, want cleared", *d)
	}
	if d := store.dirtyFrom("bt-dirty"); d != nil {
		t.Errorf("bt-dirty marker = %s, want cleared", *d)
	}
	if d := store.dirtyFrom("live-archived-dirty"); d == nil || *d != "2026-12-10" {
		t.Errorf("live-archived-dirty marker = %v, want retained 2026-12-10", d)
	}
	if d := store.dirtyFrom("bt-archived-dirty"); d == nil || *d != "2026-12-05" {
		t.Errorf("bt-archived-dirty marker = %v, want retained 2026-12-05", d)
	}
}

func TestValuationServiceDailyRecomputeContinuesAfterFailure(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)

	failing := schedServiceTracker("failing-live", core.ModeLive)
	failing.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(failing)
	store.listEntriesErr["failing-live"] = errors.New("entries down")

	healthy := schedServiceTracker("healthy-live", core.ModeLive)
	store.addTracker(healthy)

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})

	err := svc.DailyRecompute(context.Background())
	if err == nil || !strings.Contains(err.Error(), "failing-live") {
		t.Fatalf("DailyRecompute err = %v, want joined error mentioning failing-live", err)
	}
	if got := store.lockCounts["healthy-live"]; got != 1 {
		t.Errorf("healthy-live lock count = %d, want 1", got)
	}
	if d := store.dirtyFrom("failing-live"); d == nil || *d != "2026-12-10" {
		t.Errorf("failing-live marker = %v, want retained 2026-12-10", d)
	}

	delete(store.listEntriesErr, "failing-live")
	if err := svc.DailyRecompute(context.Background()); err != nil {
		t.Fatalf("second DailyRecompute: %v", err)
	}
	if d := store.dirtyFrom("failing-live"); d != nil {
		t.Errorf("failing-live marker = %s, want cleared after retry", *d)
	}
	if got := store.lockCounts["failing-live"]; got != 1 {
		t.Errorf("failing-live lock count = %d, want 1 after retry", got)
	}

	store.listTrackersErr = errors.New("list failed")
	if err := svc.DailyRecompute(context.Background()); err == nil || !strings.Contains(err.Error(), "list failed") {
		t.Errorf("DailyRecompute list err = %v, want list failure", err)
	}
	if err := svc.DrainDirty(context.Background(), true); err == nil || !strings.Contains(err.Error(), "list failed") {
		t.Errorf("DrainDirty list err = %v, want list failure", err)
	}
}

func TestValuationServiceDrainDirtySelection(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	ended := valTime(2026, 12, 10, 15, 0)

	dirtyLive := schedServiceTracker("dirty-live", core.ModeLive)
	dirtyLive.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(dirtyLive)

	dirtyArchivedLive := schedServiceTracker("dirty-archived-live", core.ModeLive)
	dirtyArchivedLive.Archived = true
	dirtyArchivedLive.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirtyArchivedLive)

	dirtyBT := schedServiceTracker("dirty-bt", core.ModeBacktest)
	dirtyBT.EndedAt = &ended
	dirtyBT.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirtyBT)

	dirtyArchivedBT := schedServiceTracker("dirty-archived-bt", core.ModeBacktest)
	dirtyArchivedBT.EndedAt = &ended
	dirtyArchivedBT.Archived = true
	dirtyArchivedBT.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirtyArchivedBT)

	cleanLive := schedServiceTracker("clean-live", core.ModeLive)
	store.addTracker(cleanLive)
	store.setDaily("clean-live", core.DailyRow{TradeDate: valHorizon, Equity: valDec("1")})
	cleanBT := schedServiceTracker("clean-bt", core.ModeBacktest)
	cleanBT.EndedAt = &ended
	store.addTracker(cleanBT)
	store.setDaily("clean-bt", core.DailyRow{TradeDate: "2026-12-10", Equity: valDec("1")})
	cleanArchived := schedServiceTracker("clean-archived", core.ModeLive)
	cleanArchived.Archived = true
	store.addTracker(cleanArchived)

	// Clean behind-horizon live trackers are selected by the retry sweep; clean
	// behind-horizon backtests are only repaired by startup Backfill.
	behindLive := schedServiceTracker("behind-live", core.ModeLive)
	store.addTracker(behindLive)
	store.setDaily("behind-live", core.DailyRow{TradeDate: "2026-12-10", Equity: valDec("1")})

	behindBT := schedServiceTracker("behind-bt", core.ModeBacktest)
	behindBT.EndedAt = &ended
	store.addTracker(behindBT)
	store.setDaily("behind-bt", core.DailyRow{TradeDate: "2026-12-05", Equity: valDec("1")})

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})

	if err := svc.DrainDirty(context.Background(), true); err != nil {
		t.Fatalf("DrainDirty: %v", err)
	}
	for _, id := range []string{"dirty-live", "dirty-archived-live", "dirty-bt", "dirty-archived-bt", "behind-live"} {
		if got := store.lockCounts[id]; got != 1 {
			t.Errorf("%s lock count = %d, want 1", id, got)
		}
	}
	for _, id := range []string{"dirty-live", "dirty-archived-live", "dirty-bt", "dirty-archived-bt"} {
		if d := store.dirtyFrom(id); d != nil {
			t.Errorf("%s marker = %s, want cleared", id, *d)
		}
	}
	if rows := store.dailyRows("behind-live"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Errorf("behind-live rows = %v, want through %s", valRowDates(rows), valHorizon)
	}
	if got := store.lockCounts["behind-bt"]; got != 0 {
		t.Errorf("behind-bt lock count = %d, want 0 (clean backtest skipped by retry sweep)", got)
	}
	if rows := store.dailyRows("behind-bt"); len(rows) != 1 || rows[0].TradeDate != "2026-12-05" {
		t.Errorf("behind-bt rows = %v, want untouched [2026-12-05]", valRowDates(rows))
	}
	for _, id := range []string{"clean-live", "clean-bt", "clean-archived"} {
		if got := store.lockCounts[id]; got != 0 {
			t.Errorf("%s lock count = %d, want 0 (clean/up-to-date)", id, got)
		}
	}

	// With no dirty or behind-horizon live trackers left, the next drain is a no-op.
	if err := svc.DrainDirty(context.Background(), true); err != nil {
		t.Fatalf("second DrainDirty: %v", err)
	}
	for _, id := range []string{"dirty-live", "dirty-archived-live", "dirty-bt", "dirty-archived-bt", "behind-live", "behind-bt", "clean-live", "clean-bt", "clean-archived"} {
		want := 0
		if strings.HasPrefix(id, "dirty-") || id == "behind-live" {
			want = 1
		}
		if got := store.lockCounts[id]; got != want {
			t.Errorf("%s lock count after no-op drain = %d, want %d", id, got, want)
		}
	}

	// Startup Backfill still repairs the clean behind-horizon backtest.
	if err := svc.Backfill(context.Background()); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if got := store.lockCounts["behind-bt"]; got != 1 {
		t.Errorf("behind-bt lock count after Backfill = %d, want 1", got)
	}
	if rows := store.dailyRows("behind-bt"); len(rows) == 0 || rows[len(rows)-1].TradeDate != "2026-12-10" {
		t.Errorf("behind-bt rows after Backfill = %v, want through 2026-12-10", valRowDates(rows))
	}
}

func TestValuationServiceDrainDirtyFailureRetained(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)

	failing := schedServiceTracker("failing-dirty", core.ModeLive)
	failing.ValuationDirtyFrom = valDatePtr("2026-12-01")
	store.addTracker(failing)
	store.listEntriesErr["failing-dirty"] = errors.New("entries down")

	healthy := schedServiceTracker("healthy-dirty", core.ModeLive)
	healthy.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(healthy)

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})

	err := svc.DrainDirty(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "failing-dirty") {
		t.Fatalf("DrainDirty err = %v, want error mentioning failing-dirty", err)
	}
	if d := store.dirtyFrom("failing-dirty"); d == nil || *d != "2026-12-01" {
		t.Errorf("failing-dirty marker = %v, want retained 2026-12-01", d)
	}
	if d := store.dirtyFrom("healthy-dirty"); d != nil {
		t.Errorf("healthy-dirty marker = %s, want cleared", *d)
	}
	if got := store.lockCounts["healthy-dirty"]; got != 1 {
		t.Errorf("healthy-dirty lock count = %d, want 1", got)
	}
	if got := store.lockCounts["failing-dirty"]; got != 0 {
		t.Errorf("failing-dirty lock count = %d, want 0 (failed before lock)", got)
	}

	delete(store.listEntriesErr, "failing-dirty")
	if err := svc.DrainDirty(context.Background(), true); err != nil {
		t.Fatalf("retry DrainDirty: %v", err)
	}
	if d := store.dirtyFrom("failing-dirty"); d != nil {
		t.Errorf("failing-dirty marker = %s, want cleared after retry", *d)
	}
	if got := store.lockCounts["failing-dirty"]; got != 1 {
		t.Errorf("failing-dirty lock count = %d, want 1 after retry", got)
	}
}

// --- graceful stop ---

func TestValuationSchedulerStopAndContextCancel(t *testing.T) {
	t.Run("Stop returns promptly and stops timers", func(t *testing.T) {
		start := schedNYTime(2026, 12, 18, 9, 0)
		h := newSchedHarness(t, start)
		h.waitInitialTimers()

		h.sched.Stop()
		h.sched.Stop() // idempotent
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after Stop")
		}

		stopped := make(map[*fakeSchedTimer]bool)
		for {
			select {
			case ev := <-h.timers.events:
				if ev.kind == "stop" {
					stopped[ev.timer] = true
				}
				continue
			default:
			}
			break
		}
		if !stopped[h.daily] || !stopped[h.retry] {
			t.Errorf("timers stopped = %v, want both daily and retry stopped", stopped)
		}

		h.daily.Fire(start)
		h.retry.Fire(start)
		if b, d, r := h.val.calls(); b != 1 || d != 0 || r != 0 {
			t.Errorf("job calls after stop = backfill:%d daily:%d drain:%d, want 1/0/0", b, d, r)
		}
	})

	t.Run("context cancel stops Run and timers", func(t *testing.T) {
		start := schedNYTime(2026, 12, 18, 9, 0)
		h := newSchedHarness(t, start)
		h.waitInitialTimers()
		h.cancel()
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return after context cancellation")
		}
		stopped := make(map[*fakeSchedTimer]bool)
		for {
			select {
			case ev := <-h.timers.events:
				if ev.kind == "stop" {
					stopped[ev.timer] = true
				}
				continue
			default:
			}
			break
		}
		if !stopped[h.daily] || !stopped[h.retry] {
			t.Errorf("timers stopped = %v, want both stopped", stopped)
		}
	})

	t.Run("Stop before Run returns without starting", func(t *testing.T) {
		val := &fakeSchedValuator{}
		sched, err := NewValuationScheduler(ValuationSchedulerConfig{
			Valuator: val,
			Calendar: newFakeSchedCalendar(),
			Logger:   discardLogger(),
		})
		if err != nil {
			t.Fatalf("NewValuationScheduler: %v", err)
		}
		sched.Stop()
		sched.Stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			sched.Run(context.Background())
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return when stopped before start")
		}
		if b, d, r := val.calls(); b != 0 || d != 0 || r != 0 {
			t.Errorf("stopped-before-run calls = backfill:%d daily:%d drain:%d, want 0/0/0", b, d, r)
		}
	})
}

func TestValuationSchedulerStopCancelsInFlightJob(t *testing.T) {
	start := schedNYTime(2026, 12, 18, 9, 0)
	h := newSchedHarness(t, start)
	started := make(chan struct{})
	finished := make(chan error, 1)
	h.val.setDrainHook(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		err := ctx.Err()
		finished <- err
		return err
	})
	h.waitInitialTimers()

	h.fireRetry(start.Add(15 * time.Minute))
	<-started
	h.sched.Stop()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight job did not observe context cancellation")
	}
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after in-flight job observed cancellation")
	}
	if _, _, r := h.val.calls(); r != 1 {
		t.Errorf("drain calls = %d, want 1", r)
	}
}

func TestValuationSchedulerStopWaitsForInFlightJob(t *testing.T) {
	start := schedNYTime(2026, 12, 18, 9, 0)
	h := newSchedHarness(t, start)
	started := make(chan struct{})
	release := make(chan struct{})
	h.val.setDrainHook(func(context.Context) error {
		close(started)
		<-release
		return nil
	})
	h.waitInitialTimers()

	h.fireRetry(start.Add(15 * time.Minute))
	<-started
	h.sched.Stop()
	select {
	case <-h.done:
		t.Fatal("Run returned while job was still in flight")
	default:
	}
	close(release)
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after in-flight job finished")
	}
	if _, _, r := h.val.calls(); r != 1 {
		t.Errorf("drain calls = %d, want 1", r)
	}
}

// --- early timer fire / retry sweep recovery ---

func TestValuationSchedulerEarlyTickRearmsForValuationTime(t *testing.T) {
	// Thursday 2026-12-17 17:00 NY: daily timer is armed for Friday 16:30.
	h := newSchedHarness(t, schedNYTime(2026, 12, 17, 17, 0))
	init := h.waitInitialTimers()
	if init.dailyDur != 23*time.Hour+30*time.Minute {
		t.Fatalf("initial daily wait = %s, want 23h30m", init.dailyDur)
	}

	// Simulate a suspend/clock jump: the timer fires at 09:00 on the later day.
	early := schedNYTime(2026, 12, 18, 9, 0)
	h.fireDaily(early)
	if ev := h.waitTimerEvent(h.daily, "reset"); ev.d != 7*time.Hour+30*time.Minute {
		t.Fatalf("re-arm wait = %s, want 7h30m to today's 16:30", ev.d)
	}
	if _, d, _ := h.val.calls(); d != 0 {
		t.Fatalf("daily job ran at 09:00: daily calls = %d", d)
	}
	if got := h.cal.callDates(); len(got) != 0 {
		t.Fatalf("calendar checked for early tick: dates = %v", got)
	}

	// The early tick must not mark the date processed: 16:30 still runs.
	h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
	if ev := h.waitTimerEvent(h.daily, "reset"); ev.d != 24*time.Hour {
		t.Errorf("next daily wait = %s, want 24h", ev.d)
	}
	if _, d, _ := h.val.calls(); d != 1 {
		t.Fatalf("daily calls at 16:30 = %d, want 1", d)
	}
	if got := h.cal.callDates(); len(got) != 1 || got[0] != "2026-12-18" {
		t.Errorf("calendar dates = %v, want [2026-12-18]", got)
	}
}

func TestValuationSchedulerRetryTickRetriesCleanLiveFailure(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	store.addTracker(schedServiceTracker("clean-live", core.ModeLive))
	// Series stops at the previous session; the daily job should extend it to
	// valHorizon but fails, leaving the tracker behind horizon with no marker.
	store.setDaily("clean-live", core.DailyRow{TradeDate: "2026-12-17", Equity: valDec("1")})
	store.listEntriesErr["clean-live"] = errors.New("ledger temporarily unavailable")

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return schedNYTime(2026, 12, 18, 16, 30) },
		Logger: discardLogger(),
	})
	h := newSchedHarness(t, schedNYTime(2026, 12, 18, 16, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Valuator = schedNoBackfillValuator{svc}
	})
	h.waitInitialTimers()

	h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.daily, "reset")
	if got := store.lockCounts["clean-live"]; got != 0 {
		t.Fatalf("failed daily lock count = %d, want 0", got)
	}
	if rows := store.dailyRows("clean-live"); len(rows) != 1 || rows[0].TradeDate != "2026-12-17" {
		t.Fatalf("rows after failed daily = %v, want [2026-12-17]", valRowDates(rows))
	}

	delete(store.listEntriesErr, "clean-live")
	h.fireRetry(schedNYTime(2026, 12, 18, 16, 45))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["clean-live"]; got != 1 {
		t.Fatalf("retry sweep lock count = %d, want 1", got)
	}
	if rows := store.dailyRows("clean-live"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Fatalf("rows after retry sweep = %v, want through %s", valRowDates(rows), valHorizon)
	}
}

func TestValuationSchedulerCalendarErrorRetrySweepRecoversBehindTracker(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	store.addTracker(schedServiceTracker("behind-live", core.ModeLive))
	store.setDaily("behind-live", core.DailyRow{TradeDate: "2026-12-17", Equity: valDec("1")})

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return schedNYTime(2026, 12, 18, 16, 30) },
		Logger: discardLogger(),
	})
	h := newSchedHarness(t, schedNYTime(2026, 12, 18, 16, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Valuator = schedNoBackfillValuator{svc}
	})
	h.waitInitialTimers()

	// Daily tick: scheduler calendar is down, so DailyRecompute is skipped and
	// the tracker stays behind horizon.
	h.cal.setErr(errors.New("calendar down"))
	h.fireDaily(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.daily, "reset")
	if got := store.lockCounts["behind-live"]; got != 0 {
		t.Fatalf("daily lock count = %d, want 0 (calendar skipped)", got)
	}

	// Retry tick 1: service calendar still down; the behind-horizon check fails
	// and the tracker is retained for the next tick.
	h.cal.setErr(nil)
	market.lastErr = errors.New("calendar still down")
	h.fireRetry(schedNYTime(2026, 12, 18, 16, 45))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["behind-live"]; got != 0 {
		t.Fatalf("retry lock count with calendar down = %d, want 0", got)
	}
	if rows := store.dailyRows("behind-live"); len(rows) != 1 || rows[0].TradeDate != "2026-12-17" {
		t.Fatalf("rows with calendar down = %v, want [2026-12-17]", valRowDates(rows))
	}

	// Retry tick 2: calendar recovered; behind-horizon tracker is recomputed.
	market.lastErr = nil
	h.fireRetry(schedNYTime(2026, 12, 18, 17, 0))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["behind-live"]; got != 1 {
		t.Fatalf("retry lock count after recovery = %d, want 1", got)
	}
	if rows := store.dailyRows("behind-live"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Fatalf("rows after recovery = %v, want through %s", valRowDates(rows), valHorizon)
	}
}

func TestValuationSchedulerStartupBackfillFailureRetriedByRetryTick(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	store.addTracker(schedServiceTracker("behind-live", core.ModeLive))
	store.setDaily("behind-live", core.DailyRow{TradeDate: "2026-12-17", Equity: valDec("1")})
	store.listEntriesErr["behind-live"] = errors.New("ledger unavailable")

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return schedNYTime(2026, 12, 18, 9, 0) },
		Logger: discardLogger(),
	})
	buf := &schedSafeBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := newSchedHarness(t, schedNYTime(2026, 12, 18, 9, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Valuator = svc
		cfg.Logger = logger
	})
	h.waitInitialTimers()

	if got := buf.String(); !strings.Contains(got, "startup backfill failed") || !strings.Contains(got, "behind-live") {
		t.Fatalf("logs missing startup backfill failure for behind-live: %s", got)
	}
	if rows := store.dailyRows("behind-live"); len(rows) != 1 || rows[0].TradeDate != "2026-12-17" {
		t.Fatalf("rows after failed backfill = %v, want [2026-12-17]", valRowDates(rows))
	}

	delete(store.listEntriesErr, "behind-live")
	// Before VALUATION_TIME the retry sweep does not touch clean live trackers.
	h.fireRetry(schedNYTime(2026, 12, 18, 9, 15))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["behind-live"]; got != 0 {
		t.Fatalf("retry sweep before VALUATION_TIME lock count = %d, want 0", got)
	}

	// Once local time reaches VALUATION_TIME the retry sweep recovers it.
	h.fireRetry(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["behind-live"]; got != 1 {
		t.Fatalf("retry sweep lock count = %d, want 1", got)
	}
	if rows := store.dailyRows("behind-live"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Fatalf("rows after retry sweep = %v, want through %s", valRowDates(rows), valHorizon)
	}
}

func TestValuationSchedulerRetryTickGatesCleanLiveUntilValuationTime(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	store.addTracker(schedServiceTracker("clean-live", core.ModeLive))
	store.setDaily("clean-live", core.DailyRow{TradeDate: "2026-12-17", Equity: valDec("1")})
	ended := valTime(2026, 12, 10, 15, 0)
	dirtyBT := schedServiceTracker("dirty-bt", core.ModeBacktest)
	dirtyBT.EndedAt = &ended
	dirtyBT.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirtyBT)

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return schedNYTime(2026, 12, 18, 16, 15) },
		Logger: discardLogger(),
	})
	h := newSchedHarness(t, schedNYTime(2026, 12, 18, 16, 0), func(cfg *ValuationSchedulerConfig) {
		cfg.Valuator = schedNoBackfillValuator{svc}
	})
	h.waitInitialTimers()

	// 16:15 NY: before VALUATION_TIME. Dirty trackers are drained, but clean
	// behind-horizon live trackers are not pre-emptively recomputed.
	h.fireRetry(schedNYTime(2026, 12, 18, 16, 15))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["dirty-bt"]; got != 1 {
		t.Fatalf("dirty-bt lock count at 16:15 = %d, want 1", got)
	}
	if d := store.dirtyFrom("dirty-bt"); d != nil {
		t.Fatalf("dirty-bt marker at 16:15 = %s, want cleared", *d)
	}
	if got := store.lockCounts["clean-live"]; got != 0 {
		t.Fatalf("clean-live lock count at 16:15 = %d, want 0", got)
	}
	if rows := store.dailyRows("clean-live"); len(rows) != 1 || rows[0].TradeDate != "2026-12-17" {
		t.Fatalf("clean-live rows at 16:15 = %v, want [2026-12-17]", valRowDates(rows))
	}

	// At 16:30 NY clean live behind-horizon trackers become eligible.
	h.fireRetry(schedNYTime(2026, 12, 18, 16, 30))
	h.waitTimerEvent(h.retry, "reset")
	if got := store.lockCounts["clean-live"]; got != 1 {
		t.Fatalf("clean-live lock count at 16:30 = %d, want 1", got)
	}
	if rows := store.dailyRows("clean-live"); len(rows) == 0 || rows[len(rows)-1].TradeDate != valHorizon {
		t.Fatalf("clean-live rows at 16:30 = %v, want through %s", valRowDates(rows), valHorizon)
	}
	if got := store.lockCounts["dirty-bt"]; got != 1 {
		t.Errorf("dirty-bt lock count changed at 16:30: %d, want 1", got)
	}
}

func TestValuationServiceRetrySweepLiveHorizonFailureLoggedOnce(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)
	for _, id := range []string{"behind-1", "behind-2", "behind-3"} {
		store.addTracker(schedServiceTracker(id, core.ModeLive))
		store.setDaily(id, core.DailyRow{TradeDate: "2026-12-10", Equity: valDec("1")})
	}
	ended := valTime(2026, 12, 10, 15, 0)
	dirty := schedServiceTracker("dirty-bt", core.ModeBacktest)
	dirty.EndedAt = &ended
	dirty.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirty)
	market.lastErr = errors.New("calendar down")

	buf := &schedSafeBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: logger,
	})

	err := svc.DrainDirty(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "calendar down") {
		t.Fatalf("DrainDirty err = %v, want live horizon failure", err)
	}
	if got := strings.Count(err.Error(), "calendar down"); got != 1 {
		t.Errorf("live horizon error repeated %d times, want 1: %v", got, err)
	}
	for _, id := range []string{"behind-1", "behind-2", "behind-3"} {
		if got := store.lockCounts[id]; got != 0 {
			t.Errorf("%s lock count = %d, want 0 (live horizon unavailable)", id, got)
		}
	}
	if got := store.lockCounts["dirty-bt"]; got != 1 {
		t.Errorf("dirty-bt lock count = %d, want 1", got)
	}
	if d := store.dirtyFrom("dirty-bt"); d != nil {
		t.Errorf("dirty-bt marker = %s, want cleared", *d)
	}

	logs := buf.String()
	if got := strings.Count(logs, "live horizon unavailable"); got != 1 {
		t.Errorf("live horizon failure logged %d times, want 1: %s", got, logs)
	}
	if strings.Contains(logs, "horizon check failed; tracker retained") {
		t.Errorf("per-tracker horizon failure logged: %s", logs)
	}
	if !strings.Contains(logs, "retry sweep finished with failures") || strings.Contains(logs, "retry sweep completed") {
		t.Errorf("summary log wording wrong: %s", logs)
	}
}
