package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// --- shared recorder for ordering assertions ---

type evalRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *evalRecorder) add(format string, args ...any) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, fmt.Sprintf(format, args...))
}

func (r *evalRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

func (r *evalRecorder) firstIndex(substr string) int {
	for i, e := range r.snapshot() {
		if strings.Contains(e, substr) {
			return i
		}
	}
	return -1
}

func (r *evalRecorder) countContaining(substr string) int {
	n := 0
	for _, e := range r.snapshot() {
		if strings.Contains(e, substr) {
			n++
		}
	}
	return n
}

func (r *evalRecorder) indexOfExact(event string) int {
	for i, e := range r.snapshot() {
		if e == event {
			return i
		}
	}
	return -1
}

// --- calendar/bars fixtures ---

func svcCalendarSession(date core.Date) clients.Session {
	t, err := time.ParseInLocation(core.DateLayout, string(date), loadNewYork())
	if err != nil {
		return clients.Session{Date: date, Status: "holiday"}
	}
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return clients.Session{Date: date, Status: "weekend"}
	}
	closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 16, 0, 0, 0, loadNewYork()).UTC()
	return clients.Session{
		Date:            date,
		Status:          "regular",
		IsTradingDay:    true,
		SessionCloseUTC: &closeUTC,
	}
}

func svcDateRange(from, to core.Date) []core.Date {
	start, err := time.Parse(core.DateLayout, string(from))
	if err != nil {
		return nil
	}
	end, err := time.Parse(core.DateLayout, string(to))
	if err != nil || start.After(end) {
		return nil
	}
	out := make([]core.Date, 0)
	for t := start; !t.After(end); t = t.AddDate(0, 0, 1) {
		out = append(out, core.Date(t.Format(core.DateLayout)))
	}
	return out
}

func svcTradingDays(from, to core.Date) []core.Date {
	out := make([]core.Date, 0)
	for _, d := range svcDateRange(from, to) {
		if svcCalendarSession(d).IsTradingDay {
			out = append(out, d)
		}
	}
	return out
}

func valDatePtr(d core.Date) *core.Date { return &d }

func valTime(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC)
}

// --- fake market data ---

type fakeMarket struct {
	rec *evalRecorder
	mu  sync.Mutex

	horizon   core.Date
	ensureErr error
	lastErr   error
	dailyErr  error

	sessionFor  func(core.Date) clients.Session
	barsFor     func(symbols []string, from, to core.Date) (map[string][]clients.Bar, map[string]error, error)
	closeOnDate func(symbol string, date core.Date) decimal.Decimal
	closes      map[string]decimal.Decimal
	symErrs     map[string]error

	ensureCalls int
	lastCalls   int
	barsCalls   int

	lastEnsureFrom, lastEnsureTo core.Date
	lastBarsFrom, lastBarsTo     core.Date
	lastSymbols                  []string
	lastNow                      time.Time
}

func newFakeMarket(rec *evalRecorder, horizon core.Date) *fakeMarket {
	return &fakeMarket{rec: rec, horizon: horizon}
}

func (m *fakeMarket) session(date core.Date) clients.Session {
	if m.sessionFor != nil {
		return m.sessionFor(date)
	}
	return svcCalendarSession(date)
}

func (m *fakeMarket) closeFor(symbol string, date core.Date) decimal.Decimal {
	if m.closeOnDate != nil {
		return m.closeOnDate(symbol, date)
	}
	if m.closes != nil {
		if c, ok := m.closes[symbol]; ok {
			return c
		}
	}
	return decimal.NewFromInt(100)
}

func (m *fakeMarket) EnsureSessions(_ context.Context, from, to core.Date) ([]clients.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureCalls++
	m.lastEnsureFrom, m.lastEnsureTo = from, to
	m.rec.add("market_ensure_sessions:%s..%s", from, to)
	if m.ensureErr != nil {
		return nil, m.ensureErr
	}
	dates := svcDateRange(from, to)
	out := make([]clients.Session, 0, len(dates))
	for _, d := range dates {
		out = append(out, m.session(d))
	}
	return out, nil
}

func (m *fakeMarket) LastCompletedSession(_ context.Context, now time.Time) (core.Date, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastCalls++
	m.lastNow = now
	m.rec.add("market_last_completed")
	if m.lastErr != nil {
		return "", m.lastErr
	}
	if !m.horizon.Valid() {
		return "", errors.New("fake market: no horizon")
	}
	return m.horizon, nil
}

func (m *fakeMarket) DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]clients.Bar, map[string]error, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.barsCalls++
	fromDate := core.Date(from.Format(core.DateLayout))
	toDate := core.Date(to.Format(core.DateLayout))
	m.lastBarsFrom, m.lastBarsTo = fromDate, toDate
	m.lastSymbols = append([]string(nil), symbols...)
	m.rec.add("market_daily_bars:%s:%s..%s", strings.Join(symbols, ","), fromDate, toDate)
	if m.dailyErr != nil {
		return nil, nil, m.dailyErr
	}
	if m.barsFor != nil {
		return m.barsFor(symbols, fromDate, toDate)
	}
	out := make(map[string][]clients.Bar, len(symbols))
	errs := make(map[string]error)
	for _, sym := range symbols {
		if m.symErrs != nil {
			if err, ok := m.symErrs[sym]; ok {
				errs[sym] = err
				out[sym] = []clients.Bar{}
				continue
			}
		}
		bars := make([]clients.Bar, 0)
		for _, d := range svcDateRange(fromDate, toDate) {
			if !m.session(d).IsTradingDay {
				continue
			}
			bars = append(bars, clients.Bar{TradeDate: d, Close: m.closeFor(sym, d)})
		}
		out[sym] = bars
	}
	return out, errs, nil
}

// --- fake valuation store with transactional semantics ---

type fakeValuationStore struct {
	rec *evalRecorder

	trackers map[string]core.Tracker
	entries  map[string][]core.Entry
	exits    map[string][]core.Exit
	flows    map[string][]core.CashFlow
	daily    map[string][]core.DailyRow

	txEntriesOverride map[string][]core.Entry

	listTrackersErr error
	listEntriesErr  map[string]error
	listExitsErr    map[string]error
	listFlowsErr    map[string]error
	lastDailyErr    map[string]error

	failDeleteAll   error
	failDeleteFrom  error
	failDeleteAfter error
	failUpsert      error
	failClear       error

	lockCounts map[string]int
	onLock     func(trackerID string)
}

func newFakeValuationStore(rec *evalRecorder) *fakeValuationStore {
	return &fakeValuationStore{
		rec:               rec,
		trackers:          make(map[string]core.Tracker),
		entries:           make(map[string][]core.Entry),
		exits:             make(map[string][]core.Exit),
		flows:             make(map[string][]core.CashFlow),
		daily:             make(map[string][]core.DailyRow),
		txEntriesOverride: make(map[string][]core.Entry),
		listEntriesErr:    make(map[string]error),
		listExitsErr:      make(map[string]error),
		listFlowsErr:      make(map[string]error),
		lastDailyErr:      make(map[string]error),
		lockCounts:        make(map[string]int),
	}
}

func cloneValDailyRows(rows []core.DailyRow) []core.DailyRow {
	out := make([]core.DailyRow, len(rows))
	for i, r := range rows {
		r.Flags = append([]string(nil), r.Flags...)
		out[i] = r
	}
	return out
}

func cloneValTrackers(in map[string]core.Tracker) map[string]core.Tracker {
	out := make(map[string]core.Tracker, len(in))
	for k, v := range in {
		if v.ValuationDirtyFrom != nil {
			d := *v.ValuationDirtyFrom
			v.ValuationDirtyFrom = &d
		}
		out[k] = v
	}
	return out
}

func cloneValRowsExercises(in map[string][]core.DailyRow) map[string][]core.DailyRow {
	out := make(map[string][]core.DailyRow, len(in))
	for k, v := range in {
		out[k] = cloneValDailyRows(v)
	}
	return out
}

func (f *fakeValuationStore) addTracker(t core.Tracker) {
	f.trackers[t.ID] = t
}

func (f *fakeValuationStore) setEntries(trackerID string, entries ...core.Entry) {
	f.entries[trackerID] = append([]core.Entry(nil), entries...)
}

func (f *fakeValuationStore) setExits(trackerID string, exits ...core.Exit) {
	f.exits[trackerID] = append([]core.Exit(nil), exits...)
}

func (f *fakeValuationStore) setFlows(trackerID string, flows ...core.CashFlow) {
	f.flows[trackerID] = append([]core.CashFlow(nil), flows...)
}

func (f *fakeValuationStore) setDaily(trackerID string, rows ...core.DailyRow) {
	f.daily[trackerID] = cloneValDailyRows(rows)
}

func (f *fakeValuationStore) dirtyFrom(trackerID string) *core.Date {
	tr := f.trackers[trackerID]
	if tr.ValuationDirtyFrom == nil {
		return nil
	}
	d := *tr.ValuationDirtyFrom
	return &d
}

func (f *fakeValuationStore) dailyRows(trackerID string) []core.DailyRow {
	return cloneValDailyRows(f.daily[trackerID])
}

func (f *fakeValuationStore) GetTrackerByID(_ context.Context, id string) (*core.Tracker, error) {
	f.rec.add("store_get_tracker:%s", id)
	tr, ok := f.trackers[id]
	if !ok {
		return nil, fmt.Errorf("%w: tracker %s", ErrNotFound, id)
	}
	if tr.ValuationDirtyFrom != nil {
		d := *tr.ValuationDirtyFrom
		tr.ValuationDirtyFrom = &d
	}
	return &tr, nil
}

func (f *fakeValuationStore) ListTrackers(_ context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	f.rec.add("store_list_trackers")
	if f.listTrackersErr != nil {
		return nil, f.listTrackersErr
	}
	out := make([]core.Tracker, 0, len(f.trackers))
	for _, tr := range f.trackers {
		if filter.Mode != nil && tr.Mode != *filter.Mode {
			continue
		}
		if filter.Archived != nil && tr.Archived != *filter.Archived {
			continue
		}
		if tr.ValuationDirtyFrom != nil {
			d := *tr.ValuationDirtyFrom
			tr.ValuationDirtyFrom = &d
		}
		out = append(out, tr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeValuationStore) ListEntriesByTracker(_ context.Context, trackerID string) ([]core.Entry, error) {
	f.rec.add("store_entries:%s", trackerID)
	if err := f.listEntriesErr[trackerID]; err != nil {
		return nil, err
	}
	return append([]core.Entry(nil), f.entries[trackerID]...), nil
}

func (f *fakeValuationStore) ListExitsByTracker(_ context.Context, trackerID string) ([]core.Exit, error) {
	f.rec.add("store_exits:%s", trackerID)
	if err := f.listExitsErr[trackerID]; err != nil {
		return nil, err
	}
	return append([]core.Exit(nil), f.exits[trackerID]...), nil
}

func (f *fakeValuationStore) ListCashFlowsByTracker(_ context.Context, trackerID string) ([]core.CashFlow, error) {
	f.rec.add("store_flows:%s", trackerID)
	if err := f.listFlowsErr[trackerID]; err != nil {
		return nil, err
	}
	return append([]core.CashFlow(nil), f.flows[trackerID]...), nil
}

func (f *fakeValuationStore) GetLastDailyDate(_ context.Context, trackerID string) (*core.Date, error) {
	f.rec.add("store_last_daily:%s", trackerID)
	if err := f.lastDailyErr[trackerID]; err != nil {
		return nil, err
	}
	rows := f.daily[trackerID]
	if len(rows) == 0 {
		return nil, nil
	}
	max := rows[0].TradeDate
	for _, r := range rows[1:] {
		if r.TradeDate > max {
			max = r.TradeDate
		}
	}
	return &max, nil
}

func (f *fakeValuationStore) WithTrackerTx(_ context.Context, trackerID string, fn func(tx ValuationTx, tracker *core.Tracker) error) error {
	if f.onLock != nil {
		f.onLock(trackerID)
	}
	tr, ok := f.trackers[trackerID]
	if !ok {
		return fmt.Errorf("%w: tracker %s", ErrNotFound, trackerID)
	}
	f.rec.add("lock_tracker:%s", trackerID)
	f.lockCounts[trackerID]++
	snapTrackers := cloneValTrackers(f.trackers)
	snapDaily := cloneValRowsExercises(f.daily)

	if tr.ValuationDirtyFrom != nil {
		d := *tr.ValuationDirtyFrom
		tr.ValuationDirtyFrom = &d
	}
	locked := tr
	tx := &fakeValuationTx{f: f, trackerID: trackerID}

	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				f.trackers = snapTrackers
				f.daily = snapDaily
				f.rec.add("tx_end:%s", trackerID)
				panic(p)
			}
		}()
		err = fn(tx, &locked)
	}()
	if err != nil {
		f.trackers = snapTrackers
		f.daily = snapDaily
		f.rec.add("rollback:%s", trackerID)
		f.rec.add("tx_end:%s", trackerID)
		return err
	}
	f.rec.add("commit:%s", trackerID)
	f.rec.add("tx_end:%s", trackerID)
	return nil
}

type fakeValuationTx struct {
	f         *fakeValuationStore
	trackerID string
}

func (t *fakeValuationTx) ListEntriesByTracker(_ context.Context, trackerID string) ([]core.Entry, error) {
	t.f.rec.add("tx_entries:%s", trackerID)
	if err := t.f.listEntriesErr[trackerID]; err != nil {
		return nil, err
	}
	if override, ok := t.f.txEntriesOverride[trackerID]; ok {
		return append([]core.Entry(nil), override...), nil
	}
	return append([]core.Entry(nil), t.f.entries[trackerID]...), nil
}

func (t *fakeValuationTx) ListExitsByTracker(_ context.Context, trackerID string) ([]core.Exit, error) {
	t.f.rec.add("tx_exits:%s", trackerID)
	if err := t.f.listExitsErr[trackerID]; err != nil {
		return nil, err
	}
	return append([]core.Exit(nil), t.f.exits[trackerID]...), nil
}

func (t *fakeValuationTx) ListCashFlowsByTracker(_ context.Context, trackerID string) ([]core.CashFlow, error) {
	t.f.rec.add("tx_flows:%s", trackerID)
	if err := t.f.listFlowsErr[trackerID]; err != nil {
		return nil, err
	}
	return append([]core.CashFlow(nil), t.f.flows[trackerID]...), nil
}

func (t *fakeValuationTx) DeleteAllDaily(_ context.Context, trackerID string) error {
	t.f.rec.add("delete_all:%s", trackerID)
	if t.f.failDeleteAll != nil {
		return t.f.failDeleteAll
	}
	t.f.daily[trackerID] = nil
	return nil
}

func (t *fakeValuationTx) DeleteDailyFrom(_ context.Context, trackerID string, from core.Date) error {
	t.f.rec.add("delete_from:%s:%s", trackerID, from)
	if t.f.failDeleteFrom != nil {
		return t.f.failDeleteFrom
	}
	kept := make([]core.DailyRow, 0)
	for _, r := range t.f.daily[trackerID] {
		if r.TradeDate < from {
			kept = append(kept, r)
		}
	}
	t.f.daily[trackerID] = kept
	return nil
}

func (t *fakeValuationTx) DeleteDailyAfter(_ context.Context, trackerID string, date core.Date) error {
	t.f.rec.add("delete_after:%s:%s", trackerID, date)
	if t.f.failDeleteAfter != nil {
		return t.f.failDeleteAfter
	}
	kept := make([]core.DailyRow, 0)
	for _, r := range t.f.daily[trackerID] {
		if r.TradeDate <= date {
			kept = append(kept, r)
		}
	}
	t.f.daily[trackerID] = kept
	return nil
}

func (t *fakeValuationTx) UpsertDailyRows(_ context.Context, rows []core.DailyRow) error {
	t.f.rec.add("upsert:%s:%d", t.trackerID, len(rows))
	if t.f.failUpsert != nil {
		return t.f.failUpsert
	}
	byDate := make(map[core.Date]core.DailyRow, len(rows))
	for _, r := range t.f.daily[t.trackerID] {
		byDate[r.TradeDate] = r
	}
	for _, r := range rows {
		byDate[r.TradeDate] = r
	}
	dates := make([]core.Date, 0, len(byDate))
	for d := range byDate {
		dates = append(dates, d)
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i] < dates[j] })
	out := make([]core.DailyRow, 0, len(dates))
	for _, d := range dates {
		out = append(out, byDate[d])
	}
	t.f.daily[t.trackerID] = out
	return nil
}

func (t *fakeValuationTx) ClearDirtyFrom(_ context.Context, trackerID string) error {
	t.f.rec.add("clear_dirty:%s", trackerID)
	if t.f.failClear != nil {
		return t.f.failClear
	}
	tr := t.f.trackers[trackerID]
	tr.ValuationDirtyFrom = nil
	t.f.trackers[trackerID] = tr
	return nil
}

// --- shared test fixtures/helpers ---

var (
	valNow     = valTime(2026, 12, 20, 20, 0)
	valHorizon = core.Date("2026-12-18")
	valStarted = valTime(2026, 12, 1, 14, 30)
	valEntryAt = valTime(2026, 12, 10, 15, 30)
	valExitAt  = valTime(2026, 12, 15, 15, 30)
)

const valTrackerID = "01VALTRACKER00000000000001"

func newValTracker(mode core.Mode) core.Tracker {
	return core.Tracker{
		ID:           valTrackerID,
		Key:          "val-key",
		Mode:         mode,
		Name:         "Val Tracker",
		BaseCurrency: "USD",
		StartedAt:    valStarted,
		CreatedAt:    valStarted,
		UpdatedAt:    valStarted,
		LastSeenAt:   valStarted,
	}
}

func valDec(s string) decimal.Decimal {
	d, err := decimal.NewFromString(s)
	if err != nil {
		panic(err)
	}
	return d
}

func valEntry(id, symbol string, qty, price string) core.Entry {
	return core.Entry{
		ID:                id,
		TrackerID:         valTrackerID,
		Symbol:            symbol,
		Side:              core.SideLong,
		Quantity:          valDec(qty),
		RemainingQuantity: valDec(qty),
		EntryPrice:        valDec(price),
		EntryTime:         valEntryAt,
		Commission:        decimal.Zero,
		Status:            core.EntryStatusOpen,
		Source:            core.SourceBacktest,
	}
}

func valExit(id, entryID string, qty, price string) core.Exit {
	return core.Exit{
		ID:           id,
		TrackerID:    valTrackerID,
		EntryID:      entryID,
		Quantity:     valDec(qty),
		Price:        valDec(price),
		ExitTime:     valExitAt,
		Commission:   decimal.Zero,
		Reason:       core.ExitReasonManual,
		ReasonSource: core.ReasonSourceManual,
		Source:       core.SourceBacktest,
	}
}

func valFlow(id string, typ core.CashFlowType, amount string, at time.Time) core.CashFlow {
	return core.CashFlow{
		ID:         id,
		TrackerID:  valTrackerID,
		Type:       typ,
		Amount:     valDec(amount),
		OccurredAt: at,
	}
}

func newValuationTestEnv(t *testing.T, tracker core.Tracker) (*ValuationService, *fakeValuationStore, *fakeMarket, *evalRecorder) {
	t.Helper()
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	store.addTracker(tracker)
	market := newFakeMarket(rec, valHorizon)
	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})
	return svc, store, market, rec
}

func valRowAt(t *testing.T, rows []core.DailyRow, date core.Date) core.DailyRow {
	t.Helper()
	for _, r := range rows {
		if r.TradeDate == date {
			return r
		}
	}
	dates := make([]core.Date, len(rows))
	for i, r := range rows {
		dates[i] = r.TradeDate
	}
	t.Fatalf("daily row %s not found in %v", date, dates)
	return core.DailyRow{}
}

func assertValDec(t *testing.T, label string, got decimal.Decimal, want string) {
	t.Helper()
	w, err := decimal.NewFromString(want)
	if err != nil {
		t.Fatalf("%s: bad expected decimal %q: %v", label, want, err)
	}
	if !got.Equal(w) {
		t.Errorf("%s = %s, want %s", label, got, want)
	}
}

func valRowDates(rows []core.DailyRow) []core.Date {
	out := make([]core.Date, len(rows))
	for i, r := range rows {
		out[i] = r.TradeDate
	}
	return out
}

// --- tests ---

func TestValuationRecomputeLiveBuildsFromDirtyAndFetchesBeforeLock(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	dirty := core.Date("2026-12-10")
	tr.ValuationDirtyFrom = &dirty

	svc, store, market, rec := newValuationTestEnv(t, tr)
	market.closes = map[string]decimal.Decimal{"AAPL": mustDec(t, "110")}
	store.setFlows(valTrackerID, valFlow("cf-1", core.CashFlowDeposit, "1000", valTime(2026, 12, 2, 15, 0)))
	store.setEntries(valTrackerID, valEntry("e-1", "AAPL", "10", "100"))
	// Existing rows: one before the dirty date (preserved), stale rows at and
	// after it (replaced), and a row beyond the horizon (trimmed).
	oldRows := make([]core.DailyRow, 0)
	for _, d := range svcTradingDays("2026-12-01", "2026-12-09") {
		oldRows = append(oldRows, core.DailyRow{TradeDate: d, Equity: mustDec(t, "999")})
	}
	oldRows = append(oldRows,
		core.DailyRow{TradeDate: "2026-12-10", Equity: mustDec(t, "999")},
		core.DailyRow{TradeDate: "2026-12-18", Equity: mustDec(t, "999")},
		core.DailyRow{TradeDate: "2026-12-21", Equity: mustDec(t, "999")},
	)
	store.setDaily(valTrackerID, oldRows...)

	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}

	// Fetch-before-lock ordering: calendar, horizon and marks all happen
	// before the tracker row lock; the ledger is re-read inside the lock; no
	// market calls occur inside the transaction.
	events := rec.snapshot()
	ensureIdx := rec.firstIndex("market_ensure_sessions")
	lastIdx := rec.firstIndex("market_last_completed")
	barsIdx := rec.firstIndex("market_daily_bars")
	lockIdx := rec.indexOfExact("lock_tracker:" + valTrackerID)
	txEntriesIdx := rec.firstIndex("tx_entries:" + valTrackerID)
	clearIdx := rec.firstIndex("clear_dirty:" + valTrackerID)
	txEndIdx := rec.indexOfExact("tx_end:" + valTrackerID)
	for name, idx := range map[string]int{
		"ensure_sessions": ensureIdx, "last_completed": lastIdx, "daily_bars": barsIdx,
		"lock_tracker": lockIdx, "tx_entries": txEntriesIdx, "clear_dirty": clearIdx, "tx_end": txEndIdx,
	} {
		if idx < 0 {
			t.Fatalf("missing event %s in %v", name, events)
		}
	}
	if !(ensureIdx < lockIdx && lastIdx < lockIdx && barsIdx < lockIdx) {
		t.Errorf("market calls not before lock: ensure=%d last=%d bars=%d lock=%d (%v)",
			ensureIdx, lastIdx, barsIdx, lockIdx, events)
	}
	if !(lockIdx < txEntriesIdx && txEntriesIdx < clearIdx && clearIdx < txEndIdx) {
		t.Errorf("tx ordering wrong: lock=%d tx_entries=%d clear=%d end=%d (%v)",
			lockIdx, txEntriesIdx, clearIdx, txEndIdx, events)
	}
	for i, e := range events {
		if i > lockIdx && i < txEndIdx && strings.HasPrefix(e, "market_") {
			t.Errorf("market call %q inside tracker lock", e)
		}
	}

	// Marks were requested for active entry symbols from the 10-trading-day
	// lookback before the first valuation date through the live horizon.
	if strings.Join(market.lastSymbols, ",") != "AAPL" {
		t.Errorf("DailyBars symbols = %v, want [AAPL]", market.lastSymbols)
	}
	if market.lastBarsFrom != "2026-11-17" {
		t.Errorf("DailyBars from = %s, want 2026-11-17 (10 trading days before 2026-12-01)", market.lastBarsFrom)
	}
	if market.lastBarsTo != valHorizon {
		t.Errorf("DailyBars to = %s, want %s", market.lastBarsTo, valHorizon)
	}
	if market.lastEnsureFrom > "2026-11-17" || market.lastEnsureTo < valHorizon {
		t.Errorf("EnsureSessions range = %s..%s, want it to cover lookback..horizon", market.lastEnsureFrom, market.lastEnsureTo)
	}

	// Dirty marker cleared and rows replaced from dirty_from onward.
	if got := store.dirtyFrom(valTrackerID); got != nil {
		t.Fatalf("dirty marker = %s, want nil", *got)
	}
	rows := store.dailyRows(valTrackerID)
	if got := valRowDates(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != valHorizon {
		t.Fatalf("row dates = %v, want 2026-12-01..2026-12-18", got)
	}
	if row := valRowAt(t, rows, "2026-12-09"); !row.Equity.Equal(mustDec(t, "999")) {
		t.Errorf("pre-dirty row 2026-12-09 equity = %s, want preserved 999", row.Equity)
	}
	row := valRowAt(t, rows, "2026-12-10")
	assertValDec(t, "2026-12-10 cash", row.Cash, "0")                   // 1000 deposit - 10*100
	assertValDec(t, "2026-12-10 positions", row.PositionsValue, "1100") // 10 * 110 mark
	assertValDec(t, "2026-12-10 equity", row.Equity, "1100")
	if rec.countContaining("delete_from:"+valTrackerID+":2026-12-10") != 1 {
		t.Errorf("expected DeleteDailyFrom(2026-12-10) once, events=%v", rec.snapshot())
	}
	if rec.countContaining("delete_after:"+valTrackerID+":2026-12-18") != 1 {
		t.Errorf("expected DeleteDailyAfter(2026-12-18) once, events=%v", rec.snapshot())
	}
	if len(valRowAt(t, rows, valHorizon).Flags) != 0 {
		t.Errorf("flags on horizon row = %v, want none", valRowAt(t, rows, valHorizon).Flags)
	}
}

func TestValuationRecomputeEffectiveDatesUseSessionClose(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, store, _, _ := newValuationTestEnv(t, tr)

	// 2026-12-04 is a Friday. 20:59 UTC = 15:59 EST (before close) -> Dec 4.
	// 21:30 UTC = 16:30 EST (after close) -> Monday Dec 7.
	// Saturday Dec 5 -> Monday Dec 7.
	store.setFlows(valTrackerID,
		valFlow("cf-before", core.CashFlowDeposit, "100", valTime(2026, 12, 4, 20, 59)),
		valFlow("cf-after", core.CashFlowDeposit, "200", valTime(2026, 12, 4, 21, 30)),
		valFlow("cf-weekend", core.CashFlowDeposit, "300", valTime(2026, 12, 5, 15, 0)),
	)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	rows := store.dailyRows(valTrackerID)
	dec4 := valRowAt(t, rows, "2026-12-04")
	assertValDec(t, "12-04 external", dec4.ExternalFlow, "100")
	assertValDec(t, "12-04 equity", dec4.Equity, "100")
	dec7 := valRowAt(t, rows, "2026-12-07")
	assertValDec(t, "12-07 external", dec7.ExternalFlow, "500")
	assertValDec(t, "12-07 equity", dec7.Equity, "600")
	// No weekend rows exist.
	for _, d := range valRowDates(rows) {
		if d == "2026-12-05" || d == "2026-12-06" {
			t.Fatalf("unexpected weekend row %s", d)
		}
	}
}

func TestValuationRecomputeBacktestHorizonRules(t *testing.T) {
	t.Run("ended_at effective date", func(t *testing.T) {
		tr := newValTracker(core.ModeBacktest)
		ended := valTime(2026, 12, 10, 15, 0)
		tr.EndedAt = &ended
		svc, store, market, _ := newValuationTestEnv(t, tr)
		store.setEntries(valTrackerID, valEntry("e-1", "AAPL", "1", "100"))
		if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		rows := store.dailyRows(valTrackerID)
		if got := valRowDates(rows); got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-10" {
			t.Fatalf("row dates = %s..%s, want 2026-12-01..2026-12-10", got[0], got[len(got)-1])
		}
		if market.lastCalls != 0 {
			t.Errorf("LastCompletedSession called %d times for backtest, want 0", market.lastCalls)
		}
	})

	t.Run("last event effective date and earlier event first date", func(t *testing.T) {
		tr := newValTracker(core.ModeBacktest)
		svc, store, market, _ := newValuationTestEnv(t, tr)
		entry := valEntry("e-1", "AAPL", "10", "100")
		// Entry before started_at pulls the first date back to Nov 30.
		entry.EntryTime = valTime(2026, 11, 30, 15, 0)
		store.setEntries(valTrackerID, entry)
		store.setExits(valTrackerID, valExit("x-1", "e-1", "4", "105"))
		if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		rows := store.dailyRows(valTrackerID)
		if got := valRowDates(rows); got[0] != "2026-11-30" || got[len(got)-1] != "2026-12-15" {
			t.Fatalf("row dates = %s..%s, want 2026-11-30..2026-12-15 (last exit)", got[0], got[len(got)-1])
		}
		if market.lastCalls != 0 {
			t.Errorf("LastCompletedSession called %d times for backtest, want 0", market.lastCalls)
		}
	})

	t.Run("no events values started date only", func(t *testing.T) {
		tr := newValTracker(core.ModeBacktest)
		svc, store, _, _ := newValuationTestEnv(t, tr)
		if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
			t.Fatalf("Recompute: %v", err)
		}
		rows := store.dailyRows(valTrackerID)
		if got := valRowDates(rows); len(got) != 1 || got[0] != "2026-12-01" {
			t.Fatalf("row dates = %v, want [2026-12-01]", got)
		}
	})
}

func TestValuationRecomputeExplicitFullRebuildDeletesAllRows(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, store, _, rec := newValuationTestEnv(t, tr)
	store.setDaily(valTrackerID,
		core.DailyRow{TradeDate: "2026-11-20", Equity: mustDec(t, "5")}, // stale before first
		core.DailyRow{TradeDate: "2026-12-05", Equity: mustDec(t, "5")},
		core.DailyRow{TradeDate: "2026-12-21", Equity: mustDec(t, "5")}, // stale beyond horizon
	)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	if rec.countContaining("delete_all:"+valTrackerID) != 1 {
		t.Fatalf("expected DeleteAllDaily, events=%v", rec.snapshot())
	}
	if rec.countContaining("delete_after:") != 0 {
		t.Errorf("full rebuild should not call DeleteDailyAfter: %v", rec.snapshot())
	}
	rows := store.dailyRows(valTrackerID)
	if got := valRowDates(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != valHorizon {
		t.Fatalf("row dates = %v, want 2026-12-01..2026-12-18 only", got)
	}
	if store.dirtyFrom(valTrackerID) != nil {
		t.Fatal("dirty marker set after successful recompute")
	}
}

func TestValuationRecomputeFirstDateMovesLaterAfterDelete(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	dirty := core.Date("2026-11-30")
	tr.ValuationDirtyFrom = &dirty
	svc, store, _, rec := newValuationTestEnv(t, tr)
	store.setDaily(valTrackerID,
		core.DailyRow{TradeDate: "2026-11-30", Equity: mustDec(t, "7")},
		core.DailyRow{TradeDate: "2026-12-01", Equity: mustDec(t, "7")},
		core.DailyRow{TradeDate: "2026-12-18", Equity: mustDec(t, "7")},
	)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	rows := store.dailyRows(valTrackerID)
	if got := valRowDates(rows); got[0] != "2026-12-01" || got[len(got)-1] != valHorizon {
		t.Fatalf("row dates start %s end %s, want 2026-12-01..2026-12-18", got[0], got[len(got)-1])
	}
	if rec.firstIndex("delete_from:"+valTrackerID+":2026-11-30") < 0 {
		t.Errorf("expected DeleteDailyFrom(2026-11-30), events=%v", rec.snapshot())
	}
	if store.dirtyFrom(valTrackerID) != nil {
		t.Fatal("dirty marker set after successful recompute")
	}
}

func TestValuationRecomputeHorizonShrinkTrimsStaleRows(t *testing.T) {
	tr := newValTracker(core.ModeBacktest)
	ended := valTime(2026, 12, 10, 15, 0)
	tr.EndedAt = &ended
	dirty := core.Date("2026-12-01")
	tr.ValuationDirtyFrom = &dirty
	svc, store, _, rec := newValuationTestEnv(t, tr)
	store.setDaily(valTrackerID,
		core.DailyRow{TradeDate: "2026-12-09", Equity: mustDec(t, "1")},
		core.DailyRow{TradeDate: "2026-12-15", Equity: mustDec(t, "1")},
		core.DailyRow{TradeDate: "2026-12-18", Equity: mustDec(t, "1")},
	)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	rows := store.dailyRows(valTrackerID)
	if got := valRowDates(rows); got[len(got)-1] != "2026-12-10" {
		t.Fatalf("last row = %s, want 2026-12-10; rows=%v", got[len(got)-1], got)
	}
	if rec.countContaining("delete_after:"+valTrackerID+":2026-12-10") != 1 {
		t.Errorf("expected DeleteDailyAfter(2026-12-10), events=%v", rec.snapshot())
	}
	if store.dirtyFrom(valTrackerID) != nil {
		t.Fatal("dirty marker set after successful recompute")
	}
}

func TestValuationRecomputePerSymbolMarkErrorContinues(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, store, market, _ := newValuationTestEnv(t, tr)
	market.closes = map[string]decimal.Decimal{"AAPL": mustDec(t, "110")}
	market.symErrs = map[string]error{"BAD": errors.New("upstream 503")}
	store.setEntries(valTrackerID,
		valEntry("e-1", "AAPL", "10", "100"),
		valEntry("e-2", "BAD", "5", "50"),
	)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute should tolerate per-symbol mark errors: %v", err)
	}
	if store.dirtyFrom(valTrackerID) != nil {
		t.Fatal("dirty marker not cleared after partial mark success")
	}
	row := valRowAt(t, store.dailyRows(valTrackerID), "2026-12-10")
	// AAPL 10*110 = 1100; BAD has no prior close -> marked at cost 5*50 = 250.
	assertValDec(t, "positions", row.PositionsValue, "1350")
	if !containsString(row.Flags, "NO_MARK:BAD") {
		t.Errorf("flags = %v, want NO_MARK:BAD", row.Flags)
	}
	if containsString(row.Flags, "NO_MARK:AAPL") || containsString(row.Flags, "MISSING_MARK:AAPL") {
		t.Errorf("flags = %v, should not flag AAPL", row.Flags)
	}
}

func TestValuationRecomputeMarksLookbackIncludesPriorCloses(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, store, market, _ := newValuationTestEnv(t, tr)
	entry := valEntry("e-1", "AAPL", "10", "100")
	entry.EntryTime = valStarted // first valuation date 2026-12-01
	store.setEntries(valTrackerID, entry)
	// AAPL has a close on 2026-11-30 (within the 10-trading-day lookback) but
	// no bar on 2026-12-01 or later; the builder must carry 120 forward and
	// flag MISSING_MARK, proving lookback marks were included.
	market.barsFor = func(symbols []string, from, to core.Date) (map[string][]clients.Bar, map[string]error, error) {
		out := map[string][]clients.Bar{}
		errs := map[string]error{}
		for _, sym := range symbols {
			if sym != "AAPL" {
				out[sym] = []clients.Bar{}
				continue
			}
			if from <= "2026-11-30" && to >= "2026-11-30" {
				out[sym] = []clients.Bar{{TradeDate: "2026-11-30", Close: mustDec(t, "120")}}
			} else {
				out[sym] = []clients.Bar{}
			}
		}
		return out, errs, nil
	}
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	if market.lastBarsFrom > "2026-11-30" {
		t.Errorf("DailyBars from = %s, want <= 2026-11-30 (lookback window)", market.lastBarsFrom)
	}
	rows := store.dailyRows(valTrackerID)
	dec1 := valRowAt(t, rows, "2026-12-01")
	assertValDec(t, "12-01 positions", dec1.PositionsValue, "1200") // 10 * carried 120
	if !containsString(dec1.Flags, "MISSING_MARK:AAPL") {
		t.Errorf("12-01 flags = %v, want MISSING_MARK:AAPL", dec1.Flags)
	}
	// A later date also carries forward the seeded close.
	dec3 := valRowAt(t, rows, "2026-12-03")
	assertValDec(t, "12-03 positions", dec3.PositionsValue, "1200")
	if !containsString(dec3.Flags, "MISSING_MARK:AAPL") {
		t.Errorf("12-03 flags = %v, want MISSING_MARK:AAPL", dec3.Flags)
	}
}

func TestValuationRecomputeUsesTransactionSnapshot(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	tr.ValuationDirtyFrom = valDatePtr("2026-12-01")
	svc, store, market, rec := newValuationTestEnv(t, tr)
	market.closes = map[string]decimal.Decimal{"AAPL": mustDec(t, "110")}

	prefetched := valEntry("e-1", "AAPL", "10", "100")
	store.setEntries(valTrackerID, prefetched)
	txEntry := prefetched
	txEntry.EntryPrice = mustDec(t, "200")
	store.txEntriesOverride[valTrackerID] = []core.Entry{txEntry}

	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	if rec.firstIndex("store_entries:"+valTrackerID) > rec.firstIndex("lock_tracker:"+valTrackerID) {
		t.Errorf("prefetch entries should happen before lock: %v", rec.snapshot())
	}
	if rec.firstIndex("lock_tracker:"+valTrackerID) > rec.firstIndex("tx_entries:"+valTrackerID) {
		t.Errorf("tx entries read should happen after lock: %v", rec.snapshot())
	}
	row := valRowAt(t, store.dailyRows(valTrackerID), "2026-12-10")
	// Built from the in-tx snapshot (price 200): cash -2000, positions 1100.
	assertValDec(t, "cash from tx snapshot", row.Cash, "-2000")
	assertValDec(t, "positions", row.PositionsValue, "1100")
}

func TestValuationRecomputeFailuresLeaveDirtyAndRollback(t *testing.T) {
	setup := func(t *testing.T) (*ValuationService, *fakeValuationStore, *fakeMarket, *evalRecorder) {
		tr := newValTracker(core.ModeLive)
		tr.ValuationDirtyFrom = valDatePtr("2026-12-10")
		svc, store, market, rec := newValuationTestEnv(t, tr)
		store.setEntries(valTrackerID, valEntry("e-1", "AAPL", "10", "100"))
		store.setDaily(valTrackerID,
			core.DailyRow{TradeDate: "2026-12-09", Equity: mustDec(t, "42")},
			core.DailyRow{TradeDate: "2026-12-10", Equity: mustDec(t, "42")},
		)
		return svc, store, market, rec
	}

	t.Run("calendar failure before lock", func(t *testing.T) {
		svc, store, market, rec := setup(t)
		market.ensureErr = errors.New("calendar down")
		err := svc.Recompute(context.Background(), valTrackerID)
		if err == nil || !strings.Contains(err.Error(), "calendar down") {
			t.Fatalf("err = %v, want calendar failure", err)
		}
		if got := store.dirtyFrom(valTrackerID); got == nil || *got != "2026-12-10" {
			t.Fatalf("dirty marker = %v, want 2026-12-10 retained", got)
		}
		if rec.countContaining("lock_tracker:") != 0 {
			t.Errorf("tracker lock taken despite calendar failure: %v", rec.snapshot())
		}
		if rows := store.dailyRows(valTrackerID); len(rows) != 2 || !rows[1].Equity.Equal(mustDec(t, "42")) {
			t.Errorf("rows changed on failure: %v", rows)
		}
	})

	t.Run("daily bars transport failure before lock", func(t *testing.T) {
		svc, store, market, rec := setup(t)
		market.dailyErr = errors.New("mds transport down")
		err := svc.Recompute(context.Background(), valTrackerID)
		if err == nil || !strings.Contains(err.Error(), "mds transport down") {
			t.Fatalf("err = %v, want transport failure", err)
		}
		if store.dirtyFrom(valTrackerID) == nil {
			t.Fatal("dirty marker cleared on transport failure")
		}
		if rec.countContaining("lock_tracker:") != 0 {
			t.Errorf("tracker lock taken despite transport failure: %v", rec.snapshot())
		}
	})

	t.Run("upsert failure rolls back delete and dirty clear", func(t *testing.T) {
		svc, store, _, rec := setup(t)
		store.failUpsert = errors.New("db write failed")
		err := svc.Recompute(context.Background(), valTrackerID)
		if err == nil || !strings.Contains(err.Error(), "db write failed") {
			t.Fatalf("err = %v, want db failure", err)
		}
		if got := store.dirtyFrom(valTrackerID); got == nil || *got != "2026-12-10" {
			t.Fatalf("dirty marker = %v, want 2026-12-10 retained", got)
		}
		rows := store.dailyRows(valTrackerID)
		if len(rows) != 2 {
			t.Fatalf("rows after rollback = %v, want original 2 rows", valRowDates(rows))
		}
		if !rows[1].Equity.Equal(mustDec(t, "42")) {
			t.Errorf("rolled-back row equity = %s, want 42", rows[1].Equity)
		}
		if rec.countContaining("rollback:"+valTrackerID) != 1 {
			t.Errorf("expected rollback event, events=%v", rec.snapshot())
		}
	})

	t.Run("build failure rolls back and leaves rows", func(t *testing.T) {
		svc, store, _, rec := setup(t)
		store.setExits(valTrackerID, valExit("x-bad", "missing-entry", "1", "100"))
		err := svc.Recompute(context.Background(), valTrackerID)
		if err == nil || !strings.Contains(err.Error(), "unknown entry") {
			t.Fatalf("err = %v, want build failure for unknown entry", err)
		}
		if got := store.dirtyFrom(valTrackerID); got == nil || *got != "2026-12-10" {
			t.Fatalf("dirty marker = %v, want 2026-12-10 retained", got)
		}
		rows := store.dailyRows(valTrackerID)
		if len(rows) != 2 || !rows[1].Equity.Equal(mustDec(t, "42")) {
			t.Errorf("rows changed on build failure: %v", rows)
		}
		if rec.countContaining("delete_from:") != 0 || rec.countContaining("upsert:") != 0 {
			t.Errorf("tx writes occurred despite build failure: %v", rec.snapshot())
		}
	})

	t.Run("clear dirty failure rolls back rows", func(t *testing.T) {
		svc, store, _, _ := setup(t)
		store.failClear = errors.New("clear failed")
		if err := svc.Recompute(context.Background(), valTrackerID); err == nil {
			t.Fatal("Recompute succeeded despite clear failure")
		}
		if store.dirtyFrom(valTrackerID) == nil {
			t.Fatal("dirty marker not retained on clear failure")
		}
		if got := valRowDates(store.dailyRows(valTrackerID)); len(got) != 2 || got[0] != "2026-12-09" {
			t.Errorf("rows not rolled back: %v", got)
		}
	})

	t.Run("not found", func(t *testing.T) {
		tr := newValTracker(core.ModeLive)
		svc, _, _, _ := newValuationTestEnv(t, tr)
		err := svc.Recompute(context.Background(), "missing")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})
}

func TestValuationBackfillSelectsDirtyAndBehindTrackers(t *testing.T) {
	rec := &evalRecorder{}
	store := newFakeValuationStore(rec)
	market := newFakeMarket(rec, valHorizon)

	mk := func(id string, mode core.Mode) core.Tracker {
		t := newValTracker(mode)
		t.ID = id
		t.Key = id
		return t
	}
	ended := valTime(2026, 12, 10, 15, 0)
	rowsThrough := func(id string, last core.Date) {
		store.setDaily(id, core.DailyRow{TradeDate: last, Equity: mustDec(t, "1")})
	}

	dirtyLive := mk("dirty-live", core.ModeLive)
	dirtyLive.ValuationDirtyFrom = valDatePtr("2026-12-10")
	store.addTracker(dirtyLive)

	dirtyArchived := mk("dirty-archived", core.ModeLive)
	dirtyArchived.Archived = true
	dirtyArchived.ValuationDirtyFrom = valDatePtr("2026-12-05")
	store.addTracker(dirtyArchived)

	behindLive := mk("behind-live", core.ModeLive)
	store.addTracker(behindLive)
	rowsThrough("behind-live", "2026-12-10")

	upToDateLive := mk("uptodate-live", core.ModeLive)
	store.addTracker(upToDateLive)
	rowsThrough("uptodate-live", valHorizon)

	behindBacktest := mk("behind-backtest", core.ModeBacktest)
	behindBacktest.EndedAt = &ended
	store.addTracker(behindBacktest)
	rowsThrough("behind-backtest", "2026-12-05")

	upToDateBacktest := mk("uptodate-backtest", core.ModeBacktest)
	upToDateBacktest.EndedAt = &ended
	store.addTracker(upToDateBacktest)
	rowsThrough("uptodate-backtest", "2026-12-10")

	archivedBehind := mk("archived-behind", core.ModeLive)
	archivedBehind.Archived = true
	store.addTracker(archivedBehind)
	rowsThrough("archived-behind", "2026-12-10")

	futureLive := mk("future-live", core.ModeLive)
	futureLive.StartedAt = valTime(2027, 1, 5, 14, 30)
	store.addTracker(futureLive)

	failingDirty := mk("failing-dirty", core.ModeLive)
	failingDirty.ValuationDirtyFrom = valDatePtr("2026-12-01")
	store.addTracker(failingDirty)
	store.listEntriesErr["failing-dirty"] = errors.New("entries unavailable")

	svc := NewValuationService(store, ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return valNow },
		Logger: discardLogger(),
	})

	err := svc.Backfill(context.Background())
	if err == nil || !strings.Contains(err.Error(), "failing-dirty") {
		t.Fatalf("Backfill err = %v, want aggregated error mentioning failing-dirty", err)
	}

	// Dirty trackers (including archived) were recomputed and cleared.
	for _, id := range []string{"dirty-live", "dirty-archived"} {
		if store.dirtyFrom(id) != nil {
			t.Errorf("%s dirty marker not cleared", id)
		}
		if got := store.lockCounts[id]; got != 1 {
			t.Errorf("%s lock count = %d, want 1", id, got)
		}
	}

	// Behind-horizon trackers were recomputed through their expected horizon.
	if got := valRowDates(store.dailyRows("behind-live")); got[len(got)-1] != valHorizon {
		t.Errorf("behind-live last row = %s, want %s", got[len(got)-1], valHorizon)
	}
	if got := store.lockCounts["behind-live"]; got != 1 {
		t.Errorf("behind-live lock count = %d, want 1", got)
	}
	if got := valRowDates(store.dailyRows("behind-backtest")); got[len(got)-1] != "2026-12-10" {
		t.Errorf("behind-backtest last row = %s, want 2026-12-10", got[len(got)-1])
	}
	if got := store.lockCounts["behind-backtest"]; got != 1 {
		t.Errorf("behind-backtest lock count = %d, want 1", got)
	}

	// Up-to-date, archived-behind and future trackers were skipped.
	for _, id := range []string{"uptodate-live", "uptodate-backtest", "archived-behind", "future-live"} {
		if got := store.lockCounts[id]; got != 0 {
			t.Errorf("%s lock count = %d, want 0 (skipped)", id, got)
		}
	}
	if got := valRowDates(store.dailyRows("archived-behind")); len(got) != 1 || got[0] != "2026-12-10" {
		t.Errorf("archived-behind rows changed: %v", got)
	}

	// Failed tracker kept its dirty marker; others were still processed.
	if d := store.dirtyFrom("failing-dirty"); d == nil || *d != "2026-12-01" {
		t.Errorf("failing-dirty marker = %v, want 2026-12-01 retained", d)
	}

	// Retrying after the failure clears succeeds and returns nil.
	delete(store.listEntriesErr, "failing-dirty")
	recBefore := rec.countContaining("lock_tracker:uptodate-live")
	if err := svc.Backfill(context.Background()); err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if store.dirtyFrom("failing-dirty") != nil {
		t.Error("failing-dirty marker not cleared after successful retry")
	}
	if got := store.lockCounts["failing-dirty"]; got != 1 {
		t.Errorf("failing-dirty lock count = %d, want 1 after retry", got)
	}
	if rec.countContaining("lock_tracker:uptodate-live") != recBefore {
		t.Error("up-to-date tracker recomputed on second Backfill")
	}
}

func TestValuationBackfillListError(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, store, _, _ := newValuationTestEnv(t, tr)
	store.listTrackersErr = errors.New("list failed")
	if err := svc.Backfill(context.Background()); err == nil || !strings.Contains(err.Error(), "list failed") {
		t.Fatalf("Backfill err = %v, want list failure", err)
	}
}

func TestValuationServiceLastCompletedSessionProvider(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	svc, _, market, _ := newValuationTestEnv(t, tr)
	got, err := svc.LastCompletedSession(context.Background())
	if err != nil {
		t.Fatalf("LastCompletedSession: %v", err)
	}
	if got != valHorizon {
		t.Errorf("date = %s, want %s", got, valHorizon)
	}
	if !market.lastNow.Equal(valNow) {
		t.Errorf("now passed = %v, want %v", market.lastNow, valNow)
	}
	market.lastErr = errors.New("calendar down")
	if _, err := svc.LastCompletedSession(context.Background()); err == nil {
		t.Fatal("LastCompletedSession error not propagated")
	}
}

func TestValuationRecomputeRetriesWhenLedgerChangesBeforeLock(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	tr.ValuationDirtyFrom = valDatePtr("2026-12-10")
	svc, store, market, rec := newValuationTestEnv(t, tr)
	market.closes = map[string]decimal.Decimal{
		"AAPL": mustDec(t, "100"),
		"BAD":  mustDec(t, "60"),
	}
	store.setEntries(valTrackerID, valEntry("e-1", "AAPL", "10", "100"))

	// Concurrent mutation between pre-fetch and lock: the first lock sees a
	// new BAD entry that was not part of the prefetched symbols/marks.
	injected := false
	store.onLock = func(string) {
		if injected {
			return
		}
		injected = true
		store.entries[valTrackerID] = append(store.entries[valTrackerID], valEntry("e-2", "BAD", "1", "50"))
		rec.add("inject_entry:BAD")
	}

	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	if got := store.lockCounts[valTrackerID]; got != 2 {
		t.Fatalf("lock count = %d, want 2 (rejected snapshot then retry)", got)
	}
	if market.barsCalls != 2 {
		t.Fatalf("DailyBars calls = %d, want 2 (retry refetches marks)", market.barsCalls)
	}
	if got := strings.Join(market.lastSymbols, ","); got != "AAPL,BAD" {
		t.Fatalf("retry symbols = %s, want AAPL,BAD", got)
	}
	if rec.countContaining("rollback:"+valTrackerID) != 1 {
		t.Errorf("expected first attempt rollback, events=%v", rec.snapshot())
	}
	if store.dirtyFrom(valTrackerID) != nil {
		t.Fatal("dirty marker set after successful retry")
	}
	row := valRowAt(t, store.dailyRows(valTrackerID), "2026-12-10")
	// 10*100 (AAPL) + 1*60 (BAD) = 1060; BAD must use its fetched mark, not NO_MARK.
	assertValDec(t, "positions with retried BAD mark", row.PositionsValue, "1060")
	if containsString(row.Flags, "NO_MARK:BAD") {
		t.Errorf("flags = %v, BAD mark should have been fetched on retry", row.Flags)
	}
	if rec.countContaining("upsert:"+valTrackerID) != 1 {
		t.Errorf("expected one upsert after retry, events=%v", rec.snapshot())
	}
	if rec.countContaining("clear_dirty:"+valTrackerID) != 1 {
		t.Errorf("expected one clear_dirty after retry, events=%v", rec.snapshot())
	}
}

func TestValuationRecomputeSnapshotRetryExhaustionLeavesDirty(t *testing.T) {
	tr := newValTracker(core.ModeLive)
	tr.ValuationDirtyFrom = valDatePtr("2026-12-10")
	svc, store, _, rec := newValuationTestEnv(t, tr)
	store.setDaily(valTrackerID,
		core.DailyRow{TradeDate: "2026-12-09", Equity: mustDec(t, "42")},
		core.DailyRow{TradeDate: "2026-12-10", Equity: mustDec(t, "42")},
	)
	// Every lock observes one more symbol than the preceding pre-fetch, so
	// coverage keeps failing and the bounded retry loop must give up.
	injected := 0
	store.onLock = func(string) {
		injected++
		id := fmt.Sprintf("e-new-%d", injected)
		store.entries[valTrackerID] = append(store.entries[valTrackerID],
			valEntry(id, fmt.Sprintf("NEW%d", injected), "1", "10"))
	}

	err := svc.Recompute(context.Background(), valTrackerID)
	if err == nil {
		t.Fatal("Recompute succeeded despite permanent snapshot mismatch")
	}
	if !errors.Is(err, errLedgerSnapshotStale) {
		t.Errorf("err = %v, want wrapped errLedgerSnapshotStale", err)
	}
	if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Errorf("err = %v, want bounded retry exhaustion message", err)
	}
	if got := store.lockCounts[valTrackerID]; got != valuationRecomputeMaxAttempts {
		t.Errorf("lock count = %d, want %d", got, valuationRecomputeMaxAttempts)
	}
	if got := store.dirtyFrom(valTrackerID); got == nil || *got != "2026-12-10" {
		t.Fatalf("dirty marker = %v, want 2026-12-10 retained", got)
	}
	if rec.countContaining("upsert:") != 0 || rec.countContaining("clear_dirty:") != 0 || rec.countContaining("delete_") != 0 {
		t.Errorf("writes occurred on rejected snapshots: %v", rec.snapshot())
	}
	rows := store.dailyRows(valTrackerID)
	if len(rows) != 2 || !rows[1].Equity.Equal(mustDec(t, "42")) {
		t.Errorf("rows changed on exhausted retries: %v", rows)
	}
}

func TestValuationRecomputeBacktestCalendarExcludesNow(t *testing.T) {
	tr := newValTracker(core.ModeBacktest)
	tr.StartedAt = valTime(2015, 1, 5, 14, 30)
	ended := valTime(2015, 1, 30, 15, 0)
	tr.EndedAt = &ended
	svc, store, market, _ := newValuationTestEnv(t, tr)
	if err := svc.Recompute(context.Background(), valTrackerID); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	// Raw range is 2015-01-05..2015-01-30; no now (2026-12-20) extension.
	if market.lastEnsureFrom != "2014-12-01" {
		t.Errorf("EnsureSessions from = %s, want 2014-12-01 (first - 35d)", market.lastEnsureFrom)
	}
	if market.lastEnsureTo != "2015-02-13" {
		t.Errorf("EnsureSessions to = %s, want 2015-02-13 (ended + 14d), not now+14", market.lastEnsureTo)
	}
	if market.lastEnsureTo >= "2026-01-01" {
		t.Errorf("backtest calendar extended into present: %s", market.lastEnsureTo)
	}
	if market.lastCalls != 0 {
		t.Errorf("LastCompletedSession calls = %d, want 0 for backtest", market.lastCalls)
	}
	rows := store.dailyRows(valTrackerID)
	if got := valRowDates(rows); got[0] != "2015-01-05" || got[len(got)-1] != "2015-01-30" {
		t.Fatalf("row dates = %s..%s, want 2015-01-05..2015-01-30", got[0], got[len(got)-1])
	}
}

func TestMemoryCalendarLookup(t *testing.T) {
	sessions := []clients.Session{
		svcCalendarSession("2026-12-04"), // Friday
		svcCalendarSession("2026-12-05"), // Saturday
		svcCalendarSession("2026-12-06"), // Sunday
		svcCalendarSession("2026-12-07"), // Monday
	}
	cal, err := newMemoryCalendar(sessions)
	if err != nil {
		t.Fatalf("newMemoryCalendar: %v", err)
	}
	day, ok := cal.Session("2026-12-05")
	if !ok || day.IsTradingDay {
		t.Errorf("Saturday session = %+v ok=%v, want non-trading", day, ok)
	}
	if _, ok := cal.Session("2026-12-08"); ok {
		t.Error("unfetched date reported as present")
	}
	next, ok := cal.NextTradingDay("2026-12-04")
	if !ok || next != "2026-12-07" {
		t.Errorf("NextTradingDay(Fri) = %s ok=%v, want 2026-12-07", next, ok)
	}
	if _, ok := cal.NextTradingDay("2026-12-07"); ok {
		t.Error("NextTradingDay past calendar end should be false")
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
