package services

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/internal/memstore"
)

// --- deterministic 2026 calendar fixtures ---

func edParseDate(d core.Date) (time.Time, bool) {
	t, err := time.Parse(core.DateLayout, string(d))
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func edSession(date core.Date) clients.Session {
	t, ok := edParseDate(date)
	if !ok {
		return clients.Session{Date: date, Status: "holiday"}
	}
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return clients.Session{Date: date, Status: "weekend"}
	}
	switch date {
	case "2026-11-26", "2026-12-25":
		return clients.Session{Date: date, Status: "holiday"}
	}
	if date == "2026-11-27" || date == "2026-12-24" {
		closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 18, 0, 0, 0, time.UTC)
		return clients.Session{
			Date:            date,
			Status:          "early_close",
			IsTradingDay:    true,
			IsEarlyClose:    true,
			SessionCloseUTC: &closeUTC,
		}
	}
	closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 21, 0, 0, 0, time.UTC) // 16:00 EST
	return clients.Session{
		Date:            date,
		Status:          "regular",
		IsTradingDay:    true,
		SessionCloseUTC: &closeUTC,
	}
}

type edTestCalendar struct {
	days        map[core.Date]core.CalendarDay
	tradingDays []core.Date
}

func newEDTestCalendar() *edTestCalendar {
	cal := &edTestCalendar{days: make(map[core.Date]core.CalendarDay)}
	start, _ := edParseDate("2026-11-20")
	end, _ := edParseDate("2027-01-05")
	for t := start; !t.After(end); t = t.AddDate(0, 0, 1) {
		d := core.Date(t.Format(core.DateLayout))
		sess := edSession(d)
		day := core.CalendarDay{Date: d, IsTradingDay: sess.IsTradingDay}
		if sess.SessionCloseUTC != nil {
			closeUTC := *sess.SessionCloseUTC
			day.SessionCloseUTC = &closeUTC
		}
		cal.days[d] = day
		if sess.IsTradingDay {
			cal.tradingDays = append(cal.tradingDays, d)
		}
	}
	sort.Slice(cal.tradingDays, func(i, j int) bool { return cal.tradingDays[i] < cal.tradingDays[j] })
	return cal
}

var _ core.TradingCalendar = (*edTestCalendar)(nil)

func (c *edTestCalendar) Session(date core.Date) (core.CalendarDay, bool) {
	day, ok := c.days[date]
	return day, ok
}

func (c *edTestCalendar) NextTradingDay(date core.Date) (core.Date, bool) {
	i := sort.Search(len(c.tradingDays), func(i int) bool { return c.tradingDays[i] > date })
	if i >= len(c.tradingDays) {
		return "", false
	}
	return c.tradingDays[i], true
}

// edFakeSource is an EffectiveDateSource fake that records the raw date
// markers passed to Session. Default answers come from edSession.
type edFakeSource struct {
	mu        sync.Mutex
	sessions  map[core.Date]clients.Session
	err       error
	errDates  map[core.Date]error
	calls     []time.Time
	onCall    func()
	callLocks []bool
	inLock    func() bool
}

func newEDFakeSource() *edFakeSource {
	return &edFakeSource{sessions: make(map[core.Date]clients.Session)}
}

func (s *edFakeSource) Session(_ context.Context, date time.Time) (clients.Session, error) {
	s.mu.Lock()
	onCall := s.onCall
	inLock := s.inLock
	s.mu.Unlock()
	if onCall != nil {
		onCall()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, date)
	if inLock != nil {
		s.callLocks = append(s.callLocks, inLock())
	}
	d := core.Date(date.Format(core.DateLayout))
	if err := s.errDates[d]; err != nil {
		return clients.Session{}, err
	}
	if s.err != nil {
		return clients.Session{}, s.err
	}
	if sess, ok := s.sessions[d]; ok {
		sess.Date = d
		return sess, nil
	}
	return edSession(d), nil
}

func (s *edFakeSource) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *edFakeSource) resetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
	s.callLocks = nil
}

func (s *edFakeSource) recordedCalls() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.calls...)
}

func (s *edFakeSource) recordedLocks() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.callLocks...)
}

// --- CalendarEffectiveDate unit tests ---

func TestCalendarEffectiveDateRule(t *testing.T) {
	cal := newEDTestCalendar()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eff := CalendarEffectiveDate(cal, logger)

	cases := []struct {
		name string
		ts   time.Time
		want core.Date
	}{
		{"regular trading day before close", time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC), "2026-12-10"},
		{"regular trading day at close inclusive", time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC), "2026-12-10"},
		{"regular trading day after close", time.Date(2026, 12, 10, 21, 0, 1, 0, time.UTC), "2026-12-11"},
		{"friday after close rolls to monday", time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC), "2026-12-14"},
		{"weekend rolls to monday", time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC), "2026-12-14"},
		{"sunday rolls to monday", time.Date(2026, 12, 13, 23, 0, 0, 0, time.UTC), "2026-12-14"},
		{"holiday rolls to next trading day", time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC), "2026-12-28"},
		{"early close before close honors early close", time.Date(2026, 11, 27, 17, 59, 59, 0, time.UTC), "2026-11-27"},
		{"early close at 13:00 ET inclusive", time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC), "2026-11-27"},
		{"early close after 13:00 ET rolls to monday", time.Date(2026, 11, 27, 18, 0, 1, 0, time.UTC), "2026-11-30"},
	}
	for _, tc := range cases {
		if got := eff(tc.ts); got != tc.want {
			t.Errorf("%s: effective(%s) = %s, want %s", tc.name, tc.ts.Format(time.RFC3339), got, tc.want)
		}
	}
	if logBuf.Len() != 0 {
		t.Fatalf("unexpected warning logs on happy path: %q", logBuf.String())
	}
}

func TestCalendarEffectiveDateFallbackOnCalendarError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cal := newEDTestCalendar()
	delete(cal.days, "2026-12-10")
	eff := CalendarEffectiveDate(cal, logger)

	// During-hours missing date: fallback is the NY calendar date.
	during := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	if got := eff(during); got != "2026-12-10" {
		t.Fatalf("fallback during-hours = %s, want 2026-12-10", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
		t.Fatalf("expected fallback warning, got %q", logBuf.String())
	}

	// After-hours event whose true effective date is 2026-12-11 falls back to
	// the NY calendar date 2026-12-10 (earlier, never later), so the dirty
	// marker's LEAST semantics remain safe.
	logBuf.Reset()
	afterHours := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	if got := eff(afterHours); got != "2026-12-10" {
		t.Fatalf("fallback after-hours = %s, want NY date 2026-12-10", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
		t.Fatalf("expected fallback warning, got %q", logBuf.String())
	}

	// Nil calendar always falls back to the NY date with a warning.
	logBuf.Reset()
	effNil := CalendarEffectiveDate(nil, logger)
	if got := effNil(afterHours); got != "2026-12-10" {
		t.Fatalf("nil-calendar fallback = %s, want 2026-12-10", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
		t.Fatalf("expected nil-calendar fallback warning, got %q", logBuf.String())
	}
}

// --- CachedEffectiveDate unit tests (fetching + marker handling) ---

func TestCachedEffectiveDateSessionMarkersAndRule(t *testing.T) {
	ctx := context.Background()
	source := newEDFakeSource()
	resolver := NewCachedEffectiveDate(source, discardLogger())

	// 2026-12-11 02:00:01 UTC is 2026-12-10 21:00:01 EST (just after the
	// regular close). The NY calendar date is 2026-12-10, so prefetch must
	// request markers for 2026-12-10 and the next trading day 2026-12-11 as UTC
	// midnight values, not 2026-12-11 for the timestamp's UTC date.
	ts := time.Date(2026, 12, 11, 2, 0, 1, 0, time.UTC)
	eff := resolver.Prefetch(ctx, ts)
	if got := eff(ts); got != "2026-12-11" {
		t.Fatalf("after-hours effective date = %s, want 2026-12-11", got)
	}
	calls := source.recordedCalls()
	wantMarkers := []time.Time{
		time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
	}
	if len(calls) != len(wantMarkers) {
		t.Fatalf("session markers = %v, want %v", calls, wantMarkers)
	}
	for i, want := range wantMarkers {
		if !calls[i].Equal(want) || calls[i].Location() != time.UTC {
			t.Errorf("marker[%d] = %s (loc %s), want UTC midnight %s", i, calls[i], calls[i].Location(), want)
		}
		if calls[i].Format(core.DateLayout) != want.Format(core.DateLayout) {
			t.Errorf("marker[%d] date = %s, want %s", i, calls[i].Format(core.DateLayout), want.Format(core.DateLayout))
		}
	}

	// During-hours timestamp on a trading day only needs that day's session.
	source.resetCalls()
	during := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	eff = resolver.Prefetch(ctx, during)
	if got := eff(during); got != "2026-12-10" {
		t.Fatalf("during-hours effective date = %s, want 2026-12-10", got)
	}
	if calls := source.recordedCalls(); len(calls) != 1 || calls[0].Format(core.DateLayout) != "2026-12-10" {
		t.Fatalf("during-hours session calls = %v, want only 2026-12-10", calls)
	}

	// Weekend walks forward until the next trading day.
	source.resetCalls()
	saturday := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	eff = resolver.Prefetch(ctx, saturday)
	if got := eff(saturday); got != "2026-12-14" {
		t.Fatalf("weekend effective date = %s, want 2026-12-14", got)
	}
	calls = source.recordedCalls()
	if len(calls) != 3 {
		t.Fatalf("weekend session calls = %d (%v), want Sat/Sun/Mon", len(calls), calls)
	}

	// Early close from the source session close.
	source.resetCalls()
	earlyBefore := time.Date(2026, 11, 27, 17, 30, 0, 0, time.UTC) // 12:30 EST
	eff = resolver.Prefetch(ctx, earlyBefore)
	if got := eff(earlyBefore); got != "2026-11-27" {
		t.Fatalf("early-close before 13:00 ET = %s, want 2026-11-27", got)
	}
	if calls := source.recordedCalls(); len(calls) != 1 {
		t.Fatalf("early-close before calls = %v, want only 2026-11-27", calls)
	}

	source.resetCalls()
	earlyAfter := time.Date(2026, 11, 27, 18, 0, 1, 0, time.UTC) // 13:00:01 EST
	eff = resolver.Prefetch(ctx, earlyAfter)
	if got := eff(earlyAfter); got != "2026-11-30" {
		t.Fatalf("early-close after 13:00 ET = %s, want 2026-11-30", got)
	}

	// Duplicate timestamps share fetched sessions.
	source.resetCalls()
	a := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	b := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
	eff = resolver.Prefetch(ctx, a, b)
	if eff(a) != "2026-12-10" || eff(b) != "2026-12-10" {
		t.Fatalf("duplicate-date resolution = %s / %s, want 2026-12-10", eff(a), eff(b))
	}
	if calls := source.recordedCalls(); len(calls) != 1 {
		t.Fatalf("duplicate-date session calls = %v, want 1", calls)
	}
}

func TestCachedEffectiveDateErrorFallbackToNYDate(t *testing.T) {
	ctx := context.Background()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	source := newEDFakeSource()
	source.setErr(errors.New("mds unavailable"))
	resolver := NewCachedEffectiveDate(source, logger)

	afterHours := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC) // true 12-16
	eff := resolver.Prefetch(ctx, afterHours)
	if got := eff(afterHours); got != "2026-12-15" {
		t.Fatalf("fallback effective date = %s, want NY date 2026-12-15", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) ||
		!bytes.Contains(logBuf.Bytes(), []byte("calendar resolution failed")) {
		t.Fatalf("expected fallback warning, got %q", logBuf.String())
	}

	// Error fetching only the next trading day: the event date session is
	// present but after-hours resolution still falls back to the NY date.
	logBuf.Reset()
	source = newEDFakeSource()
	source.errDates = map[core.Date]error{"2026-12-16": errors.New("calendar gap")}
	resolver = NewCachedEffectiveDate(source, logger)
	eff = resolver.Prefetch(ctx, afterHours)
	if got := eff(afterHours); got != "2026-12-15" {
		t.Fatalf("next-day error fallback = %s, want NY date 2026-12-15", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
		t.Fatalf("expected fallback warning, got %q", logBuf.String())
	}
}

func TestCachedEffectiveDatePartialFailureNeverResolvesPastGap(t *testing.T) {
	ctx := context.Background()
	// Repro: patch an entry from 12-15 during-hours back to Fri 12-11 22:00 UTC
	// (after close; true effective date Mon 12-14) while the calendar source
	// fails only for 12-14. Prefetch order [12-15, 12-11] must not reuse a
	// later 12-15 session to jump over the missing 12-14 date and report 12-15
	// as the effective date.
	ts15 := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	tsFri := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name  string
		order []time.Time
	}{
		{"old_then_new", []time.Time{ts15, tsFri}},
		{"new_then_old", []time.Time{tsFri, ts15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			source := newEDFakeSource()
			source.errDates = map[core.Date]error{"2026-12-14": errors.New("calendar gap")}
			eff := NewCachedEffectiveDate(source, logger).Prefetch(ctx, tc.order...)

			gotFri := eff(tsFri)
			if gotFri != "2026-12-11" {
				t.Fatalf("after-hours effective date = %s, want NY fallback 2026-12-11 (never past true 2026-12-14)", gotFri)
			}
			if gotFri > "2026-12-14" {
				t.Fatalf("effective date %s is later than true effective date 2026-12-14", gotFri)
			}
			if got15 := eff(ts15); got15 != "2026-12-15" {
				t.Fatalf("during-hours effective date = %s, want 2026-12-15", got15)
			}
			if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
				t.Fatalf("expected fallback warning, got %q", logBuf.String())
			}
		})
	}
}

func TestCachedEffectiveDateTruncatedWalkDoesNotJumpToLaterSession(t *testing.T) {
	ctx := context.Background()
	source := newEDFakeSource()
	// Make 12-02..12-15 (14 calendar days) all non-trading, so a 12-01
	// after-close walk truncates at the forward window. A later timestamp on
	// 12-16 fetches 12-16 as a trading day; the 12-01 resolution must still
	// reject jumping past the uncertified truncation boundary 12-16.
	for d := core.Date("2026-12-02"); d <= "2026-12-15"; d = addCalendarDays(d, 1) {
		source.sessions[d] = clients.Session{Date: d, Status: "holiday"}
	}
	ts := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC)    // after 16:00 EST close
	ts16 := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC) // during-hours

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eff := NewCachedEffectiveDate(source, logger).Prefetch(ctx, ts, ts16)
	if got := eff(ts); got != "2026-12-01" {
		t.Fatalf("truncated after-hours effective date = %s, want NY fallback 2026-12-01", got)
	}
	if got := eff(ts16); got != "2026-12-16" {
		t.Fatalf("during-hours 12-16 effective date = %s, want 2026-12-16", got)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back")) {
		t.Fatalf("expected fallback warning for truncated walk, got %q", logBuf.String())
	}

	// A gap caused by a failed fetch at any date in the walk is also rejected
	// even when an unrelated timestamp fetched a trading day later in the gap.
	t.Run("unfetched_date_inside_walk", func(t *testing.T) {
		source := newEDFakeSource()
		source.errDates = map[core.Date]error{"2026-12-14": errors.New("calendar gap")}
		ts15 := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
		eff := NewCachedEffectiveDate(source, discardLogger()).Prefetch(ctx, ts15, time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC))
		if got := eff(time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)); got != "2026-12-11" {
			t.Fatalf("gap walk effective date = %s, want NY fallback 2026-12-11", got)
		}
	})
}

// --- LedgerService integration with calendar-aware effective dates ---

func newEDHarness(t *testing.T, source EffectiveDateSource, logger *slog.Logger) *testHarness {
	t.Helper()
	h := newTestHarness(t)
	if logger == nil {
		logger = discardLogger()
	}
	h.svc = NewLedgerService(h.store, Config{
		Now:      func() time.Time { return h.now },
		Calendar: source,
		Trigger: ValuationTriggerFunc(func(ctx context.Context, trackerID string) error {
			h.triggerCalls = append(h.triggerCalls, trackerID)
			if h.triggerHook != nil {
				h.triggerHook(trackerID)
			}
			return h.triggerErr
		}),
		Logger: logger,
	})
	return h
}

func TestLedgerCalendarEffectiveDateDirtyMarkers(t *testing.T) {
	source := newEDFakeSource()
	h := newEDHarness(t, source, nil)

	// Tracker create after Friday close -> effective Monday 2026-12-21.
	tr, created, err := h.svc.UpsertTracker(h.ctx, "after-close-tracker", TrackerInput{
		Mode:      core.ModeLive,
		Name:      "After Close",
		StartedAt: time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC),
	}, core.ActorFramework)
	if err != nil || !created {
		t.Fatalf("UpsertTracker: created=%v err=%v", created, err)
	}
	assertDirty(t, h, tr.ID, "2026-12-21")

	// Entry after the regular close (2026-12-16 17:00 EST) lands on 2026-12-17.
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	entryIn := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC))
	e, _, _, err := h.svc.CreateEntry(h.ctx, tr.ID, entryIn, core.ActorUI)
	if err != nil {
		t.Fatalf("CreateEntry: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-17")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v, want 1", h.triggerCalls)
	}

	// Weekend cash flow (Saturday) lands on Monday 2026-12-14.
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	if _, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{
			Type:       core.CashFlowDeposit,
			Amount:     mustDec(t, "100"),
			OccurredAt: time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC),
		},
	}, core.ActorUI); err != nil {
		t.Fatalf("CreateCashFlow weekend: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-14")

	// After the 13:00 ET early close on 2026-11-27 rolls over the weekend to
	// Monday 2026-11-30.
	h.store.ResetSetup(true, tr.ID)
	source.resetCalls()
	if _, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{
			Type:       core.CashFlowDeposit,
			Amount:     mustDec(t, "50"),
			OccurredAt: time.Date(2026, 11, 27, 18, 0, 1, 0, time.UTC),
		},
	}, core.ActorUI); err != nil {
		t.Fatalf("CreateCashFlow early close: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-11-30")

	// Patch path prefetches both old and new timestamps: moving the entry from
	// during-hours 12-10 to after-close 12-16 requests sessions for both dates
	// and lands on 12-17; LEAST keeps the earlier old dirty date.
	h.store.ResetSetup(true, tr.ID)
	source.resetCalls()
	_, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{
		ExecutedAt: Some(time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry to during-hours: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	h.store.ResetSetup(true, tr.ID)
	source.resetCalls()
	if _, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{
		ExecutedAt: Some(time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)),
	}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry to after-close: %v", err)
	}
	// min(old effective 12-10, new effective 12-17) = 12-10.
	assertDirty(t, h, tr.ID, "2026-12-10")
	calls := source.recordedCalls()
	saw16, saw17 := false, false
	for _, c := range calls {
		switch c.Format(core.DateLayout) {
		case "2026-12-16":
			saw16 = true
		case "2026-12-17":
			saw17 = true
		}
	}
	if !saw16 || !saw17 {
		t.Fatalf("patch prefetch markers = %v, want both 2026-12-16 and 2026-12-17", calls)
	}
}

func TestLedgerPatchEffectiveDatePartialFailureNeverMovesDirtyLater(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	source := newEDFakeSource()
	h := newEDHarness(t, source, logger)
	tr := h.seedTracker()
	h.reset(tr.ID)

	// Existing entry is on 12-15 during-hours.
	oldTime := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	e, _, _, err := h.svc.CreateEntry(h.ctx, tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", oldTime), core.ActorUI)
	if err != nil {
		t.Fatalf("CreateEntry: %v", err)
	}
	h.reset(tr.ID)
	logBuf.Reset()
	source.resetCalls()

	// The source fails only for 12-14. Patching to Fri 12-11 22:00 UTC (true
	// effective 12-14) must fall back to NY date 12-11, not reuse the 12-15
	// session and move the dirty marker to 12-15 (later than true effective).
	source.errDates = map[core.Date]error{"2026-12-14": errors.New("calendar gap")}
	newTime := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)
	if _, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{ExecutedAt: Some(newTime)}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-11")
	if d := h.store.DirtyFrom(tr.ID); d == nil || *d > "2026-12-14" {
		t.Fatalf("dirty marker = %v, want <= true effective date 2026-12-14", d)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back to New York calendar date")) {
		t.Fatalf("expected fallback warning, got %q", logBuf.String())
	}
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v, want 1", h.triggerCalls)
	}
}

func TestLedgerCalendarFailureFallsBackAndWriteSucceeds(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	source := newEDFakeSource()
	h := newEDHarness(t, source, logger)
	tr := h.seedTracker()
	h.reset(tr.ID)

	source.setErr(errors.New("mds unavailable"))
	// 2026-12-15 22:00 UTC is after the 16:00 EST close; true effective date
	// is 2026-12-16 but the calendar is unavailable so the dirty marker falls
	// back to the NY date 2026-12-15 (earlier, safe for LEAST).
	cf, created, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{
			Type:       core.CashFlowDeposit,
			Amount:     mustDec(t, "500"),
			OccurredAt: time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC),
		},
	}, core.ActorUI)
	if err != nil || !created {
		t.Fatalf("CreateCashFlow with calendar down: created=%v err=%v", created, err)
	}
	if cf == nil || cf.ID == "" {
		t.Fatal("cash flow not persisted")
	}
	assertDirty(t, h, tr.ID, "2026-12-15")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v, want 1 (recompute still attempted; failure is swallowed)", h.triggerCalls)
	}
	if !bytes.Contains(logBuf.Bytes(), []byte("falling back to New York calendar date")) {
		t.Fatalf("expected calendar fallback warning, got %q", logBuf.String())
	}

	// Entry create also succeeds with calendar down.
	h.store.ResetSetup(true, tr.ID)
	source.setErr(errors.New("mds unavailable"))
	if _, _, _, err := h.svc.CreateEntry(h.ctx, tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "1", "100", "90", "110", time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)), core.ActorUI); err != nil {
		t.Fatalf("CreateEntry with calendar down: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-15")
}

// edLockStore observes whether the ledger's transaction callback is active
// when the calendar source is called.
type edLockStore struct {
	Store
	inTx bool
}

func (s *edLockStore) WithTx(ctx context.Context, fn func(tx Tx) error) error {
	s.inTx = true
	defer func() { s.inTx = false }()
	return s.Store.WithTx(ctx, fn)
}

func (s *edLockStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx Tx, tracker *core.Tracker) error) error {
	s.inTx = true
	defer func() { s.inTx = false }()
	return s.Store.WithTrackerTx(ctx, trackerID, fn)
}

func TestLedgerCalendarPrefetchHappensBeforeTrackerTransaction(t *testing.T) {
	now := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	base := memstore.New(func() time.Time { return now })
	obs := &edLockStore{Store: base}
	source := newEDFakeSource()
	source.inLock = func() bool { return obs.inTx }
	svc := NewLedgerService(obs, Config{
		Now:      func() time.Time { return now },
		Calendar: source,
		Logger:   discardLogger(),
	})
	ctx := context.Background()

	tr, _, err := svc.UpsertTracker(ctx, "lock-order", TrackerInput{
		Mode:      core.ModeLive,
		Name:      "Lock Order",
		StartedAt: time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("UpsertTracker: %v", err)
	}
	entry, _, _, err := svc.CreateEntry(ctx, tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)), core.ActorUI)
	if err != nil {
		t.Fatalf("CreateEntry: %v", err)
	}
	newTime := time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)
	if _, _, err := svc.PatchEntry(ctx, entry.ID, EntryPatch{ExecutedAt: Some(newTime)}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry: %v", err)
	}
	exits, _, err := svc.CreateExit(ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{
			Quantity:   mustDec(t, "4"),
			Price:      mustDec(t, "108"),
			ExecutedAt: time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC),
		},
		EntryID: entry.ID,
	}, core.ActorUI)
	if err != nil || len(exits) != 1 {
		t.Fatalf("CreateExit: exits=%d err=%v", len(exits), err)
	}
	if _, err := svc.PatchExit(ctx, exits[0].ID, ExitPatch{ExecutedAt: Some(time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC))}, core.ActorUI); err != nil {
		t.Fatalf("PatchExit: %v", err)
	}
	if err := svc.DeleteExit(ctx, exits[0].ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit: %v", err)
	}
	if err := svc.DeleteEntry(ctx, entry.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	cf, _, err := svc.CreateCashFlow(ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{
			Type:       core.CashFlowDeposit,
			Amount:     mustDec(t, "100"),
			OccurredAt: time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC),
		},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("CreateCashFlow: %v", err)
	}
	if _, err := svc.PatchCashFlow(ctx, cf.ID, CashFlowPatch{OccurredAt: Some(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))}, core.ActorUI); err != nil {
		t.Fatalf("PatchCashFlow: %v", err)
	}
	if err := svc.DeleteCashFlow(ctx, cf.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteCashFlow: %v", err)
	}

	calls := source.recordedCalls()
	if len(calls) == 0 {
		t.Fatal("expected calendar session lookups")
	}
	for i, locked := range source.recordedLocks() {
		if locked {
			t.Fatalf("calendar Session call %d (%s) happened inside the ledger transaction/lock", i, calls[i].Format(time.RFC3339))
		}
	}
}
