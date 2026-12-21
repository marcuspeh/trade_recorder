package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// --- fakes ---

type fakeAnalyticsCalendar struct {
	calls       int
	lastFrom    core.Date
	lastTo      core.Date
	err         error
	custom      map[core.Date]clients.Session
	sessionFunc func(core.Date) clients.Session
}

func (c *fakeAnalyticsCalendar) EnsureSessions(_ context.Context, from, to core.Date) ([]clients.Session, error) {
	c.calls++
	c.lastFrom, c.lastTo = from, to
	if c.err != nil {
		return nil, c.err
	}
	dates := svcDateRange(from, to)
	out := make([]clients.Session, 0, len(dates))
	for _, d := range dates {
		if c.custom != nil {
			if sess, ok := c.custom[d]; ok {
				out = append(out, sess)
				continue
			}
		}
		if c.sessionFunc != nil {
			out = append(out, c.sessionFunc(d))
			continue
		}
		out = append(out, svcCalendarSession(d))
	}
	return out, nil
}

type fakeAnalyticsStore struct {
	trackers map[string]core.Tracker
	order    []string
	entries  map[string][]core.Entry
	exits    map[string][]core.Exit
	rows     map[string][]core.DailyRow
	history  map[string][]core.EntrySLTPHistory
	marks    map[string]core.Mark

	getTrackerErr error
	listErr       error
	entriesErr    error
	exitsErr      error
	rowsErr       error
	historyErr    error
	marksErr      error

	listCalls      int
	lastListFilter TrackerFilter
	lastSymbols    []string
}

func newFakeAnalyticsStore() *fakeAnalyticsStore {
	return &fakeAnalyticsStore{
		trackers: make(map[string]core.Tracker),
		entries:  make(map[string][]core.Entry),
		exits:    make(map[string][]core.Exit),
		rows:     make(map[string][]core.DailyRow),
		history:  make(map[string][]core.EntrySLTPHistory),
		marks:    make(map[string]core.Mark),
	}
}

func (f *fakeAnalyticsStore) addTracker(t core.Tracker) {
	f.trackers[t.ID] = t
	f.order = append(f.order, t.ID)
}

func (f *fakeAnalyticsStore) GetTrackerByID(_ context.Context, id string) (*core.Tracker, error) {
	if f.getTrackerErr != nil {
		return nil, f.getTrackerErr
	}
	t, ok := f.trackers[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := t
	return &cp, nil
}

func (f *fakeAnalyticsStore) ListTrackers(_ context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	f.listCalls++
	f.lastListFilter = filter
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]core.Tracker, 0, len(f.order))
	for _, id := range f.order {
		t := f.trackers[id]
		if filter.Mode != nil && t.Mode != *filter.Mode {
			continue
		}
		if filter.Archived != nil && t.Archived != *filter.Archived {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (f *fakeAnalyticsStore) ListEntriesByTracker(_ context.Context, trackerID string) ([]core.Entry, error) {
	if f.entriesErr != nil {
		return nil, f.entriesErr
	}
	return append([]core.Entry(nil), f.entries[trackerID]...), nil
}

func (f *fakeAnalyticsStore) ListExitsByTracker(_ context.Context, trackerID string) ([]core.Exit, error) {
	if f.exitsErr != nil {
		return nil, f.exitsErr
	}
	return append([]core.Exit(nil), f.exits[trackerID]...), nil
}

func (f *fakeAnalyticsStore) ListDailyRows(_ context.Context, trackerID string) ([]core.DailyRow, error) {
	if f.rowsErr != nil {
		return nil, f.rowsErr
	}
	return append([]core.DailyRow(nil), f.rows[trackerID]...), nil
}

func (f *fakeAnalyticsStore) ListHistoryByEntries(_ context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	out := make([]core.EntrySLTPHistory, 0)
	for _, id := range entryIDs {
		out = append(out, f.history[id]...)
	}
	return out, nil
}

func (f *fakeAnalyticsStore) LatestMarks(_ context.Context, symbols []string) (map[string]core.Mark, error) {
	f.lastSymbols = append([]string(nil), symbols...)
	if f.marksErr != nil {
		return nil, f.marksErr
	}
	out := make(map[string]core.Mark, len(symbols))
	for _, sym := range symbols {
		if mark, ok := f.marks[sym]; ok {
			out[sym] = mark
		}
	}
	return out, nil
}

func newAnalyticsTestService(store *fakeAnalyticsStore, cal *fakeAnalyticsCalendar) *AnalyticsService {
	if cal == nil {
		cal = &fakeAnalyticsCalendar{}
	}
	return NewAnalyticsService(store, AnalyticsServiceConfig{Calendar: cal, Logger: discardLogger()})
}

func anaTracker(id string, mode core.Mode, archived bool) core.Tracker {
	return core.Tracker{
		ID:           id,
		Key:          "key-" + id,
		Mode:         mode,
		Name:         "Tracker " + id,
		BaseCurrency: "USD",
		Archived:     archived,
		StartedAt:    valTime(2025, 1, 2, 14, 0),
	}
}

func anaEntry(id, symbol string, side core.Side, qty, remaining, price string, at time.Time) core.Entry {
	return core.Entry{
		ID:                id,
		TrackerID:         "T1",
		Symbol:            symbol,
		Side:              side,
		Quantity:          valDec(qty),
		RemainingQuantity: valDec(remaining),
		EntryPrice:        valDec(price),
		EntryTime:         at,
		Status:            core.EntryStatusOpen,
		Source:            core.SourceLive,
	}
}

func anaExit(id, entryID string, qty, price string, at time.Time, reason core.ExitReason, pnl string) core.Exit {
	return core.Exit{
		ID:           id,
		TrackerID:    "T1",
		EntryID:      entryID,
		Quantity:     valDec(qty),
		Price:        valDec(price),
		ExitTime:     at,
		Reason:       reason,
		ReasonSource: core.ReasonSourceManual,
		Source:       core.SourceLive,
		RealizedPnL:  valDec(pnl),
	}
}

func anaRow(date core.Date, cash, positions, equity, external, dailyReturn string) core.DailyRow {
	return core.DailyRow{
		TradeDate:      date,
		Cash:           valDec(cash),
		PositionsValue: valDec(positions),
		Equity:         valDec(equity),
		ExternalFlow:   valDec(external),
		DailyReturn:    valDec(dailyReturn),
	}
}

func requireValidationField(t *testing.T, err error, wantField string) {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want *ValidationError", err)
	}
	if ve.Field != wantField {
		t.Fatalf("validation field = %q, want %q (%v)", ve.Field, wantField, err)
	}
}

// --- positions ---

func TestAnalyticsPositionsMarksWarningsAndMissing(t *testing.T) {
	store := newFakeAnalyticsStore()
	store.addTracker(anaTracker("T1", core.ModeLive, false))
	asOf := valTime(2025, 1, 6, 21, 30)
	markDate := core.Date("2025-01-06")
	store.marks["AAPL"] = core.Mark{Price: valDec("105"), Date: markDate, AsOf: &asOf}

	closedAt := valTime(2025, 1, 5, 15, 0)
	entry := anaEntry("e1", "AAPL", core.SideLong, "10", "6", "100", valTime(2025, 1, 3, 15, 0))
	entry.InitialSL, entry.InitialTP = decPtrVal("90"), decPtrVal("120")
	entry.CurrentSL, entry.CurrentTP = decPtrVal("90"), decPtrVal("120")
	entry.Commission = valDec("1.5")
	entry.Notes = anaStrPtr("note")
	entry.Tags = []string{"tag"}
	short := anaEntry("e2", "MSFT", core.SideShort, "5", "5", "200", valTime(2025, 1, 4, 15, 0))
	closed := anaEntry("e3", "AAPL", core.SideLong, "2", "0", "100", closedAt)
	closed.DeletedAt = nil
	deleted := anaEntry("e4", "AAPL", core.SideLong, "2", "2", "100", closedAt)
	delAt := valTime(2025, 1, 5, 16, 0)
	deleted.DeletedAt = &delAt
	store.entries["T1"] = []core.Entry{entry, short, closed, deleted}

	svc := newAnalyticsTestService(store, nil)
	positions, err := svc.Positions(context.Background(), "T1")
	if err != nil {
		t.Fatalf("Positions: %v", err)
	}
	if len(positions) != 2 {
		t.Fatalf("positions len = %d, want 2", len(positions))
	}
	// Sorted by symbol: AAPL then MSFT.
	aapl := positions[0]
	if aapl.Symbol != "AAPL" || aapl.EntryID != "e1" {
		t.Fatalf("positions[0] = %s/%s, want AAPL/e1", aapl.Symbol, aapl.EntryID)
	}
	if aapl.Mark == nil || !aapl.Mark.Equal(valDec("105")) {
		t.Fatalf("AAPL mark = %v, want 105", aapl.Mark)
	}
	if aapl.MarkDate == nil || *aapl.MarkDate != markDate {
		t.Fatalf("AAPL mark date = %v, want %s", aapl.MarkDate, markDate)
	}
	if aapl.MarkAsOf == nil || !aapl.MarkAsOf.Equal(asOf) {
		t.Fatalf("AAPL mark as of = %v, want %s", aapl.MarkAsOf, asOf)
	}
	if aapl.UnrealizedPnL == nil || !aapl.UnrealizedPnL.Equal(valDec("30")) {
		t.Fatalf("AAPL unrealized pnl = %v, want 30", aapl.UnrealizedPnL)
	}
	if aapl.UnrealizedR == nil || !aapl.UnrealizedR.Equal(valDec("0.5")) {
		t.Fatalf("AAPL unrealized r = %v, want 0.5", aapl.UnrealizedR)
	}
	if aapl.PlannedRR == nil || !aapl.PlannedRR.Equal(valDec("2")) {
		t.Fatalf("AAPL planned rr = %v, want 2", aapl.PlannedRR)
	}
	if aapl.CurrentRR == nil || !aapl.CurrentRR.Equal(valDec("1")) {
		t.Fatalf("AAPL current rr = %v, want 1", aapl.CurrentRR)
	}
	if aapl.DistanceToSL == nil || !aapl.DistanceToSL.Equal(valDec("15")) {
		t.Fatalf("AAPL distance to sl = %v, want 15", aapl.DistanceToSL)
	}
	if aapl.DistanceToSLPct == nil || !aapl.DistanceToSLPct.Round(core.ReturnPlaces).Equal(valDec("14.285714285714")) {
		t.Fatalf("AAPL distance to sl pct = %v", aapl.DistanceToSLPct)
	}
	if aapl.DistanceToTP == nil || !aapl.DistanceToTP.Equal(valDec("15")) {
		t.Fatalf("AAPL distance to tp = %v, want 15", aapl.DistanceToTP)
	}
	if len(aapl.Warnings) != 0 {
		t.Fatalf("AAPL warnings = %v, want none", aapl.Warnings)
	}

	msft := positions[1]
	if msft.Symbol != "MSFT" || msft.Mark != nil || msft.UnrealizedPnL != nil {
		t.Fatalf("MSFT position should have no mark: %+v", msft)
	}
	if !containsWarning(msft.Warnings, core.WarnMissingMark) {
		t.Fatalf("MSFT warnings = %v, want MISSING_MARK", msft.Warnings)
	}
	if msft.UnrealizedR != nil || msft.CurrentRR != nil {
		t.Fatalf("MSFT mark-derived fields must be nil: %+v", msft)
	}
	if len(store.lastSymbols) != 2 || store.lastSymbols[0] != "AAPL" || store.lastSymbols[1] != "MSFT" {
		t.Fatalf("LatestMarks symbols = %v, want sorted [AAPL MSFT]", store.lastSymbols)
	}
}

func TestAnalyticsPositionsNotFoundAndMarkError(t *testing.T) {
	store := newFakeAnalyticsStore()
	svc := newAnalyticsTestService(store, nil)
	if _, err := svc.Positions(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Positions(missing) err = %v, want ErrNotFound", err)
	}
	store.addTracker(anaTracker("T1", core.ModeLive, false))
	store.entries["T1"] = []core.Entry{anaEntry("e1", "AAPL", core.SideLong, "1", "1", "10", valTime(2025, 1, 2, 15, 0))}
	store.marksErr = errors.New("marks unavailable")
	if _, err := svc.Positions(context.Background(), "T1"); err == nil || !errors.Is(err, store.marksErr) {
		t.Fatalf("Positions with marks error = %v, want wrapped marks error", err)
	}
	// No open lots -> no mark lookup and an empty, non-nil result.
	store.marksErr = nil
	store.entries["T1"] = nil
	positions, err := svc.Positions(context.Background(), "T1")
	if err != nil || positions == nil || len(positions) != 0 {
		t.Fatalf("Positions(no lots) = %#v, %v; want non-nil empty, nil", positions, err)
	}
}

func decPtrVal(s string) *decimal.Decimal {
	d := valDec(s)
	return &d
}

func anaStrPtr(s string) *string { return &s }

func containsWarning(ws []core.WarningCode, want core.WarningCode) bool {
	for _, w := range ws {
		if w == want {
			return true
		}
	}
	return false
}

// --- trades ---

func tradeFixtures() *fakeAnalyticsStore {
	store := newFakeAnalyticsStore()
	store.addTracker(anaTracker("T1", core.ModeLive, false))

	closed := anaEntry("eClosed", "AAPL", core.SideLong, "10", "0", "100", valTime(2025, 1, 10, 15, 30))
	closed.Commission = valDec("2")
	closed.InitialSL, closed.InitialTP = decPtrVal("90"), decPtrVal("120")
	closed.CurrentSL, closed.CurrentTP = decPtrVal("95"), decPtrVal("120")
	closed.Notes = anaStrPtr("closed note")
	closed.Tags = []string{"a", "b"}
	closed.OrderRef = anaStrPtr("ord-1")
	closed.ExternalID = anaStrPtr("ext-1")
	closed.Status = core.EntryStatusClosed

	partial := anaEntry("ePartial", "MSFT", core.SideShort, "5", "3", "200", valTime(2025, 1, 12, 15, 0))
	partial.Commission = valDec("3")
	partial.InitialSL, partial.InitialTP = decPtrVal("220"), decPtrVal("180")
	partial.CurrentSL, partial.CurrentTP = decPtrVal("220"), decPtrVal("180")
	partial.Status = core.EntryStatusPartiallyClosed

	open := anaEntry("eOpen", "NVDA", core.SideLong, "4", "4", "50", valTime(2025, 1, 18, 15, 0))
	open.Commission = valDec("3")

	deleted := anaEntry("eDeleted", "AAPL", core.SideLong, "1", "1", "10", valTime(2025, 1, 2, 15, 0))
	delAt := valTime(2025, 1, 3, 15, 0)
	deleted.DeletedAt = &delAt
	store.entries["T1"] = []core.Entry{closed, partial, open, deleted}

	x1 := anaExit("x1", "eClosed", "4", "105", valTime(2025, 1, 15, 16, 0), core.ExitReasonManual, "20")
	x1.Commission = valDec("1")
	r1 := valDec("0.5")
	x1.RealizedR = &r1
	x2 := anaExit("x2", "eClosed", "6", "120", valTime(2025, 1, 17, 16, 0), core.ExitReasonTP, "120")
	x2.Commission = valDec("2")
	r2 := valDec("3")
	x2.RealizedR = &r2
	x3 := anaExit("x3", "eClosed", "10", "100", valTime(2025, 1, 14, 16, 0), core.ExitReasonSL, "999")
	x3DelAt := valTime(2025, 1, 18, 16, 0)
	x3.DeletedAt = &x3DelAt
	x4 := anaExit("x4", "ePartial", "2", "180", valTime(2025, 1, 16, 16, 0), core.ExitReasonTP, "40")
	x4.Commission = valDec("1")
	store.exits["T1"] = []core.Exit{x3, x1, x4, x2}

	store.history["eClosed"] = []core.EntrySLTPHistory{
		{ID: "h2", EntryID: "eClosed", Field: core.SLTPFieldSL, OldPrice: decPtrVal("95"), NewPrice: decPtrVal("92"), ChangedAt: valTime(2025, 1, 12, 15, 0), Source: core.SLTPHistorySourceUser},
		{ID: "h1", EntryID: "eClosed", Field: core.SLTPFieldSL, OldPrice: decPtrVal("90"), NewPrice: decPtrVal("95"), ChangedAt: valTime(2025, 1, 11, 15, 0), Source: core.SLTPHistorySourceFramework},
	}
	return store
}

func TestAnalyticsTradesAllClosedAndOpenDetails(t *testing.T) {
	store := tradeFixtures()
	svc := newAnalyticsTestService(store, nil)
	trades, err := svc.Trades(context.Background(), "T1", TradeFilter{})
	if err != nil {
		t.Fatalf("Trades: %v", err)
	}
	if len(trades) != 3 {
		t.Fatalf("trades len = %d, want 3", len(trades))
	}
	// Ordered entry_time DESC: NVDA (01-18), MSFT (01-12), AAPL (01-10).
	if trades[0].Entry.ID != "eOpen" || trades[1].Entry.ID != "ePartial" || trades[2].Entry.ID != "eClosed" {
		t.Fatalf("order = %s, %s, %s", trades[0].Entry.ID, trades[1].Entry.ID, trades[2].Entry.ID)
	}

	open := trades[0]
	if open.Status != core.EntryStatusOpen {
		t.Errorf("open status = %s, want OPEN", open.Status)
	}
	if len(open.Exits) != 0 || open.History == nil || len(open.History) != 0 {
		t.Errorf("open exits/history = %v/%v, want empty non-nil", open.Exits, open.History)
	}
	if !open.RealizedPnL.IsZero() || open.RealizedR != nil || open.PlannedRR != nil {
		t.Errorf("open realized/planned = %s/%v/%v, want 0/nil/nil", open.RealizedPnL, open.RealizedR, open.PlannedRR)
	}
	if open.CloseTime != nil || open.CloseDate != nil || open.HoldingDuration != nil {
		t.Errorf("open close fields must be nil: %v %v %v", open.CloseTime, open.CloseDate, open.HoldingDuration)
	}
	if !open.EntryCommission.Equal(valDec("3")) || !open.ExitCommission.IsZero() || !open.TotalCommission.Equal(valDec("3")) {
		t.Errorf("open commissions = %s/%s/%s", open.EntryCommission, open.ExitCommission, open.TotalCommission)
	}

	partial := trades[1]
	if partial.Status != core.EntryStatusPartiallyClosed {
		t.Errorf("partial status = %s, want PARTIALLY_CLOSED", partial.Status)
	}
	if len(partial.Exits) != 1 || partial.Exits[0].ID != "x4" {
		t.Fatalf("partial exits = %+v, want [x4]", partial.Exits)
	}
	if !partial.RealizedPnL.Equal(valDec("40")) {
		t.Errorf("partial realized pnl = %s, want 40", partial.RealizedPnL)
	}
	if partial.RealizedR == nil || !partial.RealizedR.Equal(valDec("0.4")) {
		t.Errorf("partial realized r = %v, want 0.4", partial.RealizedR)
	}
	if partial.PlannedRR == nil || !partial.PlannedRR.Equal(valDec("1")) {
		t.Errorf("partial planned rr = %v, want 1", partial.PlannedRR)
	}
	if partial.CloseTime != nil || partial.CloseDate != nil || partial.HoldingDuration != nil {
		t.Errorf("partial close fields must be nil: %v %v %v", partial.CloseTime, partial.CloseDate, partial.HoldingDuration)
	}
	if !partial.EntryCommission.Equal(valDec("3")) || !partial.ExitCommission.Equal(valDec("1")) || !partial.TotalCommission.Equal(valDec("4")) {
		t.Errorf("partial commissions = %s/%s/%s", partial.EntryCommission, partial.ExitCommission, partial.TotalCommission)
	}

	closed := trades[2]
	if closed.Status != core.EntryStatusClosed {
		t.Errorf("closed status = %s, want CLOSED", closed.Status)
	}
	if len(closed.Exits) != 2 || closed.Exits[0].ID != "x1" || closed.Exits[1].ID != "x2" {
		t.Fatalf("closed exits = %+v, want [x1 x2]", closed.Exits)
	}
	if len(closed.History) != 2 || closed.History[0].ID != "h1" || closed.History[1].ID != "h2" {
		t.Fatalf("closed history = %+v, want sorted [h1 h2]", closed.History)
	}
	if !closed.RealizedPnL.Equal(valDec("140")) {
		t.Errorf("closed realized pnl = %s, want 140", closed.RealizedPnL)
	}
	if closed.RealizedR == nil || !closed.RealizedR.Equal(valDec("1.4")) {
		t.Errorf("closed realized r = %v, want 1.4", closed.RealizedR)
	}
	if closed.PlannedRR == nil || !closed.PlannedRR.Equal(valDec("2")) {
		t.Errorf("closed planned rr = %v, want 2", closed.PlannedRR)
	}
	if !closed.EntryCommission.Equal(valDec("2")) || !closed.ExitCommission.Equal(valDec("3")) || !closed.TotalCommission.Equal(valDec("5")) {
		t.Errorf("closed commissions = %s/%s/%s", closed.EntryCommission, closed.ExitCommission, closed.TotalCommission)
	}
	// Last active exit is 2025-01-17 16:00 UTC (11:00 ET) -> close date 2025-01-17.
	if closed.CloseTime == nil || !closed.CloseTime.Equal(valTime(2025, 1, 17, 16, 0)) {
		t.Errorf("closed close time = %v, want 2025-01-17T16:00Z", closed.CloseTime)
	}
	if closed.CloseDate == nil || *closed.CloseDate != "2025-01-17" {
		t.Errorf("closed close date = %v, want 2025-01-17", closed.CloseDate)
	}
	wantHold := valTime(2025, 1, 17, 16, 0).Sub(valTime(2025, 1, 10, 15, 30))
	if closed.HoldingDuration == nil || *closed.HoldingDuration != wantHold {
		t.Errorf("closed holding duration = %v, want %v", closed.HoldingDuration, wantHold)
	}
	if closed.Entry.Notes == nil || *closed.Entry.Notes != "closed note" || len(closed.Entry.Tags) != 2 {
		t.Errorf("closed entry notes/tags = %v/%v", closed.Entry.Notes, closed.Entry.Tags)
	}
}

func TestAnalyticsTradesFilters(t *testing.T) {
	store := tradeFixtures()
	svc := newAnalyticsTestService(store, nil)
	ctx := context.Background()
	ids := func(trades []Trade) []string {
		out := make([]string, len(trades))
		for i, tr := range trades {
			out[i] = tr.Entry.ID
		}
		return out
	}
	cases := []struct {
		name   string
		filter TradeFilter
		want   []string
	}{
		{"symbol normalized", TradeFilter{Symbol: "aapl"}, []string{"eClosed"}},
		{"side short", TradeFilter{Side: core.SideShort}, []string{"ePartial"}},
		{"status partially closed", TradeFilter{Statuses: []core.EntryStatus{core.EntryStatusPartiallyClosed}}, []string{"ePartial"}},
		{"status closed+open", TradeFilter{Statuses: []core.EntryStatus{core.EntryStatusClosed, core.EntryStatusOpen}}, []string{"eOpen", "eClosed"}},
		{"reason TP matches any exit", TradeFilter{Reason: core.ExitReasonTP}, []string{"ePartial", "eClosed"}},
		{"reason SL ignores deleted exit", TradeFilter{Reason: core.ExitReasonSL}, []string{}},
		{"closed date filter uses close date", TradeFilter{From: "2025-01-16", To: "2025-01-17"}, []string{"eClosed"}},
		{"open date filter uses entry date", TradeFilter{From: "2025-01-18", To: "2025-01-18"}, []string{"eOpen"}},
		{"partial date filter uses entry date", TradeFilter{From: "2025-01-12", To: "2025-01-12"}, []string{"ePartial"}},
		{"partial close date not used for open trades", TradeFilter{From: "2025-01-15", To: "2025-01-16"}, []string{}},
		{"combined filters", TradeFilter{Symbol: "MSFT", Side: core.SideShort, Reason: core.ExitReasonTP, Statuses: []core.EntryStatus{core.EntryStatusPartiallyClosed}, From: "2025-01-12", To: "2025-01-12"}, []string{"ePartial"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.Trades(ctx, "T1", tc.filter)
			if err != nil {
				t.Fatalf("Trades: %v", err)
			}
			gotIDs := ids(got)
			if len(gotIDs) != len(tc.want) {
				t.Fatalf("ids = %v, want %v", gotIDs, tc.want)
			}
			for i := range tc.want {
				if gotIDs[i] != tc.want[i] {
					t.Fatalf("ids = %v, want %v", gotIDs, tc.want)
				}
			}
		})
	}
}

func TestAnalyticsTradesValidationAndErrors(t *testing.T) {
	store := tradeFixtures()
	svc := newAnalyticsTestService(store, nil)
	ctx := context.Background()

	if _, err := svc.Trades(ctx, "missing", TradeFilter{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown tracker err = %v, want ErrNotFound", err)
	}
	for _, tc := range []struct {
		name   string
		filter TradeFilter
		field  string
	}{
		{"bad side", TradeFilter{Side: "UP"}, "side"},
		{"bad reason", TradeFilter{Reason: "TRAIL"}, "reason"},
		{"bad status", TradeFilter{Statuses: []core.EntryStatus{"DONE"}}, "status"},
		{"bad from", TradeFilter{From: "not-a-date"}, "from"},
		{"bad to", TradeFilter{To: "2025-13-40"}, "to"},
		{"from after to", TradeFilter{From: "2025-01-10", To: "2025-01-09"}, "to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Trades(ctx, "T1", tc.filter)
			requireValidationField(t, err, tc.field)
		})
	}
	store.exitsErr = errors.New("exits unavailable")
	if _, err := svc.Trades(ctx, "T1", TradeFilter{}); err == nil {
		t.Fatal("Trades with exits error should fail")
	}
	store.exitsErr = nil
	store.historyErr = errors.New("history unavailable")
	if _, err := svc.Trades(ctx, "T1", TradeFilter{}); err == nil {
		t.Fatal("Trades with history error should fail")
	}
}

// --- equity ---

func equityFixtures() *fakeAnalyticsStore {
	store := newFakeAnalyticsStore()
	store.addTracker(anaTracker("T1", core.ModeLive, false))
	store.rows["T1"] = []core.DailyRow{
		anaRow("2025-01-07", "8890", "2000", "10890", "0", "0.1"),
		anaRow("2025-01-03", "9000", "2000", "11000", "0", "0.1"),
		anaRow("2025-01-02", "10000", "0", "10000", "0", "0"),
		anaRow("2025-01-06", "8900", "1000", "9900", "0", "-0.1"),
	}
	return store
}

func TestAnalyticsEquityFullAndRangeFromStart(t *testing.T) {
	store := equityFixtures()
	svc := newAnalyticsTestService(store, nil)
	ctx := context.Background()

	full, err := svc.Equity(ctx, "T1", core.DateRange{})
	if err != nil {
		t.Fatalf("Equity: %v", err)
	}
	if full.RangeReturnBasis != core.RangeReturnBasisFullHistory {
		t.Errorf("basis = %s, want full_history", full.RangeReturnBasis)
	}
	if len(full.Rows) != 4 || len(full.Points) != 4 {
		t.Fatalf("full rows/points = %d/%d, want 4/4", len(full.Rows), len(full.Points))
	}
	wantDates := []core.Date{"2025-01-02", "2025-01-03", "2025-01-06", "2025-01-07"}
	for i, want := range wantDates {
		if full.Rows[i].TradeDate != want || full.Points[i].TradeDate != want {
			t.Fatalf("row[%d] date = %s/%s, want %s", i, full.Rows[i].TradeDate, full.Points[i].TradeDate, want)
		}
	}
	wantCum := []string{"0", "0.1", "-0.01", "0.089"}
	wantDD := []string{"0", "0", "-0.1", "-0.01"}
	for i := range wantCum {
		if !full.Points[i].CumulativeTWR.Round(core.ReturnPlaces).Equal(valDec(wantCum[i])) {
			t.Errorf("point[%d] cumulative = %s, want %s", i, full.Points[i].CumulativeTWR, wantCum[i])
		}
		if !full.Points[i].Drawdown.Round(core.ReturnPlaces).Equal(valDec(wantDD[i])) {
			t.Errorf("point[%d] drawdown = %s, want %s", i, full.Points[i].Drawdown, wantDD[i])
		}
	}

	mid, err := svc.Equity(ctx, "T1", core.DateRange{From: "2025-01-06", To: "2025-01-07"})
	if err != nil {
		t.Fatalf("Equity range: %v", err)
	}
	if mid.RangeReturnBasis != core.RangeReturnBasisExcludesFirstDay {
		t.Errorf("mid basis = %s, want excludes_first_day_return", mid.RangeReturnBasis)
	}
	if len(mid.Rows) != 2 || len(mid.Points) != 2 {
		t.Fatalf("mid rows/points = %d/%d, want 2/2", len(mid.Rows), len(mid.Points))
	}
	// First selected row is the base (cumulative 0, drawdown 0); its -10% daily
	// return is excluded from the chain and the next day chains +10%.
	if !mid.Points[0].CumulativeTWR.IsZero() || !mid.Points[0].Drawdown.IsZero() {
		t.Errorf("mid point[0] = %s/%s, want 0/0", mid.Points[0].CumulativeTWR, mid.Points[0].Drawdown)
	}
	if !mid.Points[1].CumulativeTWR.Round(core.ReturnPlaces).Equal(valDec("0.1")) {
		t.Errorf("mid point[1] cumulative = %s, want 0.1", mid.Points[1].CumulativeTWR)
	}
	if !mid.Points[1].Drawdown.IsZero() {
		t.Errorf("mid point[1] drawdown = %s, want 0", mid.Points[1].Drawdown)
	}
	if mid.Rows[0].DailyReturn.Round(core.ReturnPlaces).Equal(valDec("0")) {
		t.Errorf("mid row[0] daily_return should remain the stored -0.1")
	}

	// Range starting before the first row uses full-history basis.
	before, err := svc.Equity(ctx, "T1", core.DateRange{From: "2025-01-01", To: "2025-01-03"})
	if err != nil {
		t.Fatalf("Equity before-first range: %v", err)
	}
	if before.RangeReturnBasis != core.RangeReturnBasisFullHistory {
		t.Errorf("before basis = %s, want full_history", before.RangeReturnBasis)
	}
	if len(before.Rows) != 2 || !before.Points[1].CumulativeTWR.Round(core.ReturnPlaces).Equal(valDec("0.1")) {
		t.Errorf("before rows/points unexpected: %+v", before.Points)
	}

	// Range after the last row returns empty, non-nil slices.
	after, err := svc.Equity(ctx, "T1", core.DateRange{From: "2025-02-01"})
	if err != nil {
		t.Fatalf("Equity after-range: %v", err)
	}
	if after.Rows == nil || len(after.Rows) != 0 || after.Points == nil || len(after.Points) != 0 {
		t.Errorf("after range rows/points = %v/%v, want non-nil empty", after.Rows, after.Points)
	}
	if after.RangeReturnBasis != core.RangeReturnBasisExcludesFirstDay {
		t.Errorf("after basis = %s, want excludes_first_day_return", after.RangeReturnBasis)
	}
}

func TestAnalyticsEquityValidationAndNoRows(t *testing.T) {
	store := equityFixtures()
	svc := newAnalyticsTestService(store, nil)
	ctx := context.Background()

	if _, err := svc.Equity(ctx, "missing", core.DateRange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown tracker err = %v, want ErrNotFound", err)
	}
	_, err := svc.Equity(ctx, "T1", core.DateRange{From: "2025-01-10", To: "2025-01-09"})
	requireValidationField(t, err, "to")
	_, err = svc.Equity(ctx, "T1", core.DateRange{From: "bad"})
	requireValidationField(t, err, "from")
	_, err = svc.Equity(ctx, "T1", core.DateRange{To: "2025-99-99"})
	requireValidationField(t, err, "to")

	store.addTracker(anaTracker("T2", core.ModeLive, false))
	empty, err := svc.Equity(ctx, "T2", core.DateRange{})
	if err != nil {
		t.Fatalf("Equity no rows: %v", err)
	}
	if empty.Rows == nil || len(empty.Rows) != 0 || empty.Points == nil || len(empty.Points) != 0 {
		t.Errorf("no-rows equity = %v/%v, want non-nil empty", empty.Rows, empty.Points)
	}
	if empty.RangeReturnBasis != core.RangeReturnBasisFullHistory {
		t.Errorf("no-rows basis = %s, want full_history", empty.RangeReturnBasis)
	}
}

// --- stats ---

func statsFixtures() (*fakeAnalyticsStore, *fakeAnalyticsCalendar) {
	store := newFakeAnalyticsStore()
	store.addTracker(anaTracker("T1", core.ModeLive, false))
	// Equity is flat; positions_value varies for avg_fraction_invested.
	store.rows["T1"] = []core.DailyRow{
		anaRow("2025-01-02", "10000", "0", "10000", "0", "0"),
		anaRow("2025-01-03", "9000", "1000", "10000", "0", "0"),
		anaRow("2025-01-06", "9000", "1000", "10000", "0", "0"),
		anaRow("2025-01-07", "9500", "500", "10000", "0", "0"),
	}
	partial := anaEntry("ePartial", "AAPL", core.SideLong, "10", "6", "100", valTime(2025, 1, 3, 15, 0))
	partial.InitialSL, partial.InitialTP = decPtrVal("90"), decPtrVal("120")
	partial.CurrentSL, partial.CurrentTP = decPtrVal("90"), decPtrVal("120")
	store.entries["T1"] = []core.Entry{
		partial,
		anaEntry("eClosed", "MSFT", core.SideLong, "5", "0", "50", valTime(2025, 1, 6, 15, 0)),
	}
	closedEntry := store.entries["T1"][1]
	closedEntry.InitialSL, closedEntry.InitialTP = decPtrVal("45"), decPtrVal("60")
	store.entries["T1"][1] = closedEntry

	store.exits["T1"] = []core.Exit{
		anaExit("xPartial", "ePartial", "4", "105", valTime(2025, 1, 6, 15, 0), core.ExitReasonManual, "20"),
		anaExit("xClosed", "eClosed", "5", "60", valTime(2025, 1, 7, 15, 0), core.ExitReasonTP, "50"),
	}
	return store, &fakeAnalyticsCalendar{}
}

func TestAnalyticsStatsPerformanceTradeStatsAndExposure(t *testing.T) {
	store, cal := statsFixtures()
	svc := newAnalyticsTestService(store, cal)
	ctx := context.Background()

	res, err := svc.Stats(ctx, "T1", core.DateRange{})
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if cal.calls != 1 {
		t.Errorf("calendar calls = %d, want 1", cal.calls)
	}
	if cal.lastFrom != "2025-01-03" || cal.lastTo != "2025-01-21" {
		t.Errorf("calendar range = %s..%s, want 2025-01-03..2025-01-21", cal.lastFrom, cal.lastTo)
	}
	perf := res.Performance
	if perf.TradingDays != 4 {
		t.Errorf("trading days = %d, want 4", perf.TradingDays)
	}
	if perf.StartingValue == nil || !perf.StartingValue.Equal(valDec("10000")) ||
		perf.EndingValue == nil || !perf.EndingValue.Equal(valDec("10000")) {
		t.Errorf("start/end = %v/%v, want 10000/10000", perf.StartingValue, perf.EndingValue)
	}
	if perf.TotalReturn == nil || !perf.TotalReturn.Round(core.ReturnPlaces).IsZero() {
		t.Errorf("total return = %v, want 0", perf.TotalReturn)
	}
	// Open-lot counts: 01-02 none; 01-03 AAPL; 01-06 AAPL (MSFT entry too);
	// 01-07 AAPL (MSFT closed) -> 3 of 4 days have an open lot.
	if !perf.Exposure.Round(core.ReturnPlaces).Equal(valDec("0.75")) {
		t.Errorf("exposure = %s, want 0.75", perf.Exposure)
	}
	// Mean positions_value/equity = (0 + 0.1 + 0.1 + 0.05) / 4 = 0.0625.
	if perf.AvgFractionInvested == nil || !perf.AvgFractionInvested.Round(core.ReturnPlaces).Equal(valDec("0.0625")) {
		t.Errorf("avg fraction invested = %v, want 0.0625", perf.AvgFractionInvested)
	}

	ts := res.TradeStats
	if ts.TotalTrades != 1 || ts.Wins != 1 || ts.Losses != 0 || ts.Scratches != 0 {
		t.Errorf("trade counts = %+v", ts)
	}
	if ts.WinRate == nil || !ts.WinRate.Round(core.ReturnPlaces).Equal(valDec("1")) {
		t.Errorf("win rate = %v, want 1", ts.WinRate)
	}
	if !ts.NetRealizedPnL.Equal(valDec("50")) {
		t.Errorf("net realized pnl = %s, want 50", ts.NetRealizedPnL)
	}
	if ts.ProfitFactor != nil {
		t.Errorf("profit factor = %v, want nil with no losses", ts.ProfitFactor)
	}
	if ts.AverageRealizedR == nil || !ts.AverageRealizedR.Equal(valDec("2")) {
		t.Errorf("average realized r = %v, want 2", ts.AverageRealizedR)
	}
	if ts.AveragePlannedRR == nil || !ts.AveragePlannedRR.Equal(valDec("2")) {
		t.Errorf("average planned rr = %v, want 2", ts.AveragePlannedRR)
	}
	if ts.Long.Count != 1 || ts.Long.WinRate == nil || !ts.Long.WinRate.Equal(valDec("1")) {
		t.Errorf("long stats = %+v", ts.Long)
	}
	if ts.ExitReasons.TP.Count != 1 || !ts.ExitReasons.TP.NetPnL.Equal(valDec("50")) {
		t.Errorf("exit reasons = %+v", ts.ExitReasons)
	}

	// Range stats: performance filtered to 01-06..01-07 (first row return
	// excluded; exposure 1.0; avg fraction (0.1+0.05)/2 = 0.075); trades
	// filtered on close date 01-07 (still included).
	rngRes, err := svc.Stats(ctx, "T1", core.DateRange{From: "2025-01-06", To: "2025-01-07"})
	if err != nil {
		t.Fatalf("Stats range: %v", err)
	}
	if rngRes.Performance.TradingDays != 2 || rngRes.Performance.RangeReturnBasis != core.RangeReturnBasisExcludesFirstDay {
		t.Errorf("range perf = %d days basis %s", rngRes.Performance.TradingDays, rngRes.Performance.RangeReturnBasis)
	}
	if !rngRes.Performance.Exposure.Round(core.ReturnPlaces).Equal(valDec("1")) {
		t.Errorf("range exposure = %s, want 1", rngRes.Performance.Exposure)
	}
	if rngRes.Performance.AvgFractionInvested == nil || !rngRes.Performance.AvgFractionInvested.Round(core.ReturnPlaces).Equal(valDec("0.075")) {
		t.Errorf("range avg fraction = %v, want 0.075", rngRes.Performance.AvgFractionInvested)
	}
	if rngRes.TradeStats.TotalTrades != 1 {
		t.Errorf("range trades = %d, want 1 (closed 01-07)", rngRes.TradeStats.TotalTrades)
	}
	// Closed trades date filter uses close date: 01-02..01-03 excludes 01-07.
	early, err := svc.Stats(ctx, "T1", core.DateRange{From: "2025-01-02", To: "2025-01-03"})
	if err != nil {
		t.Fatalf("Stats early: %v", err)
	}
	if early.TradeStats.TotalTrades != 0 {
		t.Errorf("early trades = %d, want 0", early.TradeStats.TotalTrades)
	}
}

func TestAnalyticsStatsNoEntriesSkipsCalendarAndErrors(t *testing.T) {
	store := newFakeAnalyticsStore()
	store.addTracker(anaTracker("T1", core.ModeLive, false))
	store.rows["T1"] = []core.DailyRow{
		anaRow("2025-01-02", "1000", "0", "1000", "0", "0"),
		anaRow("2025-01-03", "1010", "0", "1010", "0", "0.01"),
	}
	cal := &fakeAnalyticsCalendar{err: errors.New("calendar unavailable")}
	svc := newAnalyticsTestService(store, cal)
	res, err := svc.Stats(context.Background(), "T1", core.DateRange{})
	if err != nil {
		t.Fatalf("Stats no entries: %v", err)
	}
	if cal.calls != 0 {
		t.Errorf("calendar calls = %d, want 0 without entries", cal.calls)
	}
	if !res.Performance.Exposure.IsZero() {
		t.Errorf("exposure = %s, want 0", res.Performance.Exposure)
	}
	if res.Performance.AvgFractionInvested == nil || !res.Performance.AvgFractionInvested.IsZero() {
		t.Errorf("avg fraction = %v, want 0 (positions_value is zero)", res.Performance.AvgFractionInvested)
	}
	if res.TradeStats.TotalTrades != 0 || res.TradeStats.WinRate != nil {
		t.Errorf("trade stats = %+v, want empty", res.TradeStats)
	}

	// With an entry the calendar failure propagates.
	store.entries["T1"] = []core.Entry{anaEntry("e1", "AAPL", core.SideLong, "1", "1", "10", valTime(2025, 1, 3, 15, 0))}
	if _, err := svc.Stats(context.Background(), "T1", core.DateRange{}); err == nil {
		t.Fatal("Stats should fail when calendar EnsureSessions fails")
	}

	if _, err := svc.Stats(context.Background(), "missing", core.DateRange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown tracker err = %v, want ErrNotFound", err)
	}
	_, err = svc.Stats(context.Background(), "T1", core.DateRange{From: "2025-01-05", To: "2025-01-01"})
	requireValidationField(t, err, "to")
}

// --- overview ---

func overviewFixtures() *fakeAnalyticsStore {
	store := newFakeAnalyticsStore()
	t1 := anaTracker("T1", core.ModeLive, false)
	t2 := anaTracker("T2", core.ModeLive, false)
	tArchived := anaTracker("T3", core.ModeLive, true)
	bt := anaTracker("T4", core.ModeBacktest, false)
	store.addTracker(t1)
	store.addTracker(t2)
	store.addTracker(tArchived)
	store.addTracker(bt)

	store.rows["T1"] = []core.DailyRow{
		anaRow("2025-01-02", "1000", "0", "1000", "1000", "0"),
		anaRow("2025-01-03", "1100", "0", "1100", "0", "0.1"),
	}
	store.rows["T2"] = []core.DailyRow{
		anaRow("2025-01-03", "500", "0", "500", "500", "0"),
	}
	store.rows["T3"] = []core.DailyRow{anaRow("2025-01-02", "9999", "0", "9999", "0", "0")}
	store.rows["T4"] = []core.DailyRow{anaRow("2025-01-02", "777", "0", "777", "0", "0")}

	closed := anaEntry("eClosed", "AAPL", core.SideLong, "10", "0", "100", valTime(2025, 1, 2, 15, 0))
	closed.TrackerID = "T1"
	closed.InitialSL, closed.InitialTP = decPtrVal("90"), decPtrVal("110")
	store.entries["T1"] = []core.Entry{
		closed,
		func() core.Entry {
			e := anaEntry("eOpen1", "MSFT", core.SideLong, "5", "5", "200", valTime(2025, 1, 2, 15, 30))
			e.TrackerID = "T1"
			return e
		}(),
	}
	store.exits["T1"] = []core.Exit{anaExit("x1", "eClosed", "10", "110", valTime(2025, 1, 3, 16, 0), core.ExitReasonTP, "100")}
	// T2 has a partially closed lot: qty 4, 2 exited (realized 20) leaving 2.
	// It is still an open lot (so not a closed trade for trade stats) but its
	// partial exit allocation contributes to TrackerSummary.RealizedPnL.
	store.entries["T2"] = []core.Entry{func() core.Entry {
		e := anaEntry("eOpen2", "NVDA", core.SideLong, "4", "2", "100", valTime(2025, 1, 3, 15, 0))
		e.TrackerID = "T2"
		return e
	}()}
	store.exits["T2"] = []core.Exit{
		anaExit("x2", "eOpen2", "2", "110", valTime(2025, 1, 3, 16, 0), core.ExitReasonManual, "20"),
	}
	store.exits["T2"][0].TrackerID = "T2"
	store.entries["T3"] = []core.Entry{func() core.Entry {
		e := anaEntry("eArchived", "AAPL", core.SideLong, "1", "1", "10", valTime(2025, 1, 2, 15, 0))
		e.TrackerID = "T3"
		return e
	}()}
	store.entries["T4"] = []core.Entry{func() core.Entry {
		e := anaEntry("eBt", "AAPL", core.SideLong, "1", "1", "10", valTime(2025, 1, 2, 15, 0))
		e.TrackerID = "T4"
		return e
	}()}
	store.marks["MSFT"] = core.Mark{Price: valDec("210"), Date: "2025-01-03"}
	return store
}

func TestAnalyticsOverviewLiveCombinedAndSummaries(t *testing.T) {
	store := overviewFixtures()
	cal := &fakeAnalyticsCalendar{}
	svc := newAnalyticsTestService(store, cal)

	res, err := svc.Overview(context.Background(), "", core.DateRange{})
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if res.Mode != core.ModeLive {
		t.Errorf("mode = %s, want live (default)", res.Mode)
	}
	if store.listCalls != 1 || store.lastListFilter.Mode == nil || *store.lastListFilter.Mode != core.ModeLive ||
		store.lastListFilter.Archived == nil || *store.lastListFilter.Archived {
		t.Errorf("ListTrackers filter = %+v, want mode=live archived=false", store.lastListFilter)
	}
	if len(res.Trackers) != 2 || res.Trackers[0].Tracker.ID != "T1" || res.Trackers[1].Tracker.ID != "T2" {
		t.Fatalf("trackers = %+v, want [T1 T2]", res.Trackers)
	}

	// Combined rows sum T1 and T2 (absent T2 on 01-02 contributes 0) and
	// compute combined daily returns: 01-02 0, 01-03 (1600-500)/1000-1 = 0.1.
	rows := res.Combined.CombinedRows
	if len(rows) != 2 {
		t.Fatalf("combined rows = %d, want 2", len(rows))
	}
	if rows[0].TradeDate != "2025-01-02" || !rows[0].Equity.Equal(valDec("1000")) || !rows[0].ExternalFlow.Equal(valDec("1000")) {
		t.Errorf("combined row[0] = %+v", rows[0])
	}
	if rows[1].TradeDate != "2025-01-03" || !rows[1].Equity.Equal(valDec("1600")) || !rows[1].ExternalFlow.Equal(valDec("500")) {
		t.Errorf("combined row[1] = %+v", rows[1])
	}
	if !rows[1].DailyReturn.Equal(valDec("0.1")) {
		t.Errorf("combined row[1] daily return = %s, want 0.1", rows[1].DailyReturn)
	}
	perf := res.Combined.Performance
	if perf.TotalReturn == nil || !perf.TotalReturn.Round(core.ReturnPlaces).Equal(valDec("0.1")) {
		t.Errorf("combined twr = %v, want 0.1", perf.TotalReturn)
	}
	if perf.EndingValue == nil || !perf.EndingValue.Equal(valDec("1600")) {
		t.Errorf("combined ending value = %v, want 1600", perf.EndingValue)
	}
	if !perf.NetDeposits.Equal(valDec("1500")) {
		t.Errorf("combined net deposits = %s, want 1500", perf.NetDeposits)
	}
	ts := res.Combined.TradeStats
	if ts.TotalTrades != 1 || ts.Wins != 1 || !ts.NetRealizedPnL.Equal(valDec("100")) {
		t.Errorf("combined trade stats = %+v", ts)
	}
	if res.Combined.OpenLotCount != 2 || len(res.Combined.OpenPositions) != 2 {
		t.Fatalf("combined open lots/positions = %d/%d, want 2/2", res.Combined.OpenLotCount, len(res.Combined.OpenPositions))
	}
	var msft, nvda core.OpenPosition
	for _, p := range res.Combined.OpenPositions {
		switch p.Symbol {
		case "MSFT":
			msft = p
		case "NVDA":
			nvda = p
		}
	}
	if msft.Mark == nil || !msft.Mark.Equal(valDec("210")) || msft.UnrealizedPnL == nil || !msft.UnrealizedPnL.Equal(valDec("50")) {
		t.Errorf("MSFT pooled position = %+v", msft)
	}
	if nvda.Mark != nil || !containsWarning(nvda.Warnings, core.WarnMissingMark) {
		t.Errorf("NVDA pooled position should be missing mark: %+v", nvda)
	}
	if len(store.lastSymbols) != 2 || store.lastSymbols[0] != "MSFT" || store.lastSymbols[1] != "NVDA" {
		t.Errorf("LatestMarks symbols = %v, want [MSFT NVDA] (only open-lot symbols)", store.lastSymbols)
	}

	// Per-tracker rows reuse the same TrackerSummary computation as
	// TrackerSummary/list/detail: full-history TWR, latest equity/cash, open
	// lots, realized PnL over all active exit allocations (including T2's
	// partial exit), and win rate over closed trades.
	s1 := res.Trackers[0].Summary
	if s1.Tracker.ID != "T1" || s1.OpenLots != 1 || s1.LatestDate == nil || *s1.LatestDate != "2025-01-03" {
		t.Errorf("T1 summary = %+v", s1)
	}
	if s1.LatestCash == nil || !s1.LatestCash.Equal(valDec("1100")) {
		t.Errorf("T1 latest cash = %v, want 1100", s1.LatestCash)
	}
	if s1.LatestEquity == nil || !s1.LatestEquity.Equal(valDec("1100")) {
		t.Errorf("T1 latest equity = %v, want 1100", s1.LatestEquity)
	}
	if s1.TWR == nil || !s1.TWR.Round(core.ReturnPlaces).Equal(valDec("0.1")) {
		t.Errorf("T1 twr = %v, want 0.1", s1.TWR)
	}
	if !s1.RealizedPnL.Equal(valDec("100")) {
		t.Errorf("T1 realized pnl = %s, want 100", s1.RealizedPnL)
	}
	if s1.WinRate == nil || !s1.WinRate.Round(core.ReturnPlaces).Equal(valDec("1")) {
		t.Errorf("T1 win rate = %v, want 1", s1.WinRate)
	}
	s2 := res.Trackers[1].Summary
	if s2.Tracker.ID != "T2" || s2.OpenLots != 1 || s2.LatestDate == nil || *s2.LatestDate != "2025-01-03" {
		t.Errorf("T2 summary = %+v", s2)
	}
	if s2.LatestCash == nil || !s2.LatestCash.Equal(valDec("500")) ||
		s2.LatestEquity == nil || !s2.LatestEquity.Equal(valDec("500")) {
		t.Errorf("T2 latest cash/equity = %v/%v, want 500/500", s2.LatestCash, s2.LatestEquity)
	}
	if s2.TWR == nil || !s2.TWR.IsZero() {
		t.Errorf("T2 twr = %v, want 0", s2.TWR)
	}
	// Partial-exit inconsistency case: the partial exit allocation (realized
	// 20) is in the tracker summary row even though T2 has no closed trades
	// (so combined trade_stats and win_rate ignore it).
	if !s2.RealizedPnL.Equal(valDec("20")) {
		t.Errorf("T2 realized pnl = %s, want 20 (partial exit included)", s2.RealizedPnL)
	}
	if s2.WinRate != nil {
		t.Errorf("T2 win rate = %v, want nil (no closed trades)", s2.WinRate)
	}
	// Overview rows match TrackerSummary field-for-field.
	direct, err := svc.TrackerSummary(context.Background(), res.Trackers[1].Tracker)
	if err != nil {
		t.Fatalf("TrackerSummary(T2): %v", err)
	}
	if !direct.RealizedPnL.Equal(s2.RealizedPnL) || direct.OpenLots != s2.OpenLots ||
		!direct.TWR.Round(core.ReturnPlaces).Equal(s2.TWR.Round(core.ReturnPlaces)) ||
		!direct.LatestCash.Equal(*s2.LatestCash) || !direct.LatestEquity.Equal(*s2.LatestEquity) {
		t.Errorf("overview T2 summary %+v != TrackerSummary %+v", s2, direct)
	}
}

func TestAnalyticsOverviewRangeAndModeAndErrors(t *testing.T) {
	store := overviewFixtures()
	svc := newAnalyticsTestService(store, &fakeAnalyticsCalendar{})
	ctx := context.Background()

	// Range starting on the combined series' second date excludes the first
	// selected day's return from the combined TWR chain; combined rows remain
	// the full union for the range-start decision.
	rngRes, err := svc.Overview(ctx, core.ModeLive, core.DateRange{From: "2025-01-03", To: "2025-01-03"})
	if err != nil {
		t.Fatalf("Overview range: %v", err)
	}
	if len(rngRes.Combined.CombinedRows) != 2 {
		t.Errorf("combined rows = %d, want full union 2", len(rngRes.Combined.CombinedRows))
	}
	if rngRes.Combined.Performance.RangeReturnBasis != core.RangeReturnBasisExcludesFirstDay {
		t.Errorf("range basis = %s, want excludes_first_day_return", rngRes.Combined.Performance.RangeReturnBasis)
	}
	if rngRes.Combined.Performance.TotalReturn == nil || !rngRes.Combined.Performance.TotalReturn.IsZero() {
		t.Errorf("range combined twr = %v, want 0 (first day return excluded)", rngRes.Combined.Performance.TotalReturn)
	}
	if rngRes.Combined.TradeStats.TotalTrades != 1 {
		t.Errorf("range trade stats trades = %d, want 1 (closed 01-03)", rngRes.Combined.TradeStats.TotalTrades)
	}
	// Per-tracker overview rows stay full-history TrackerSummary values and
	// are not restricted by the overview range.
	if rngRes.Trackers[0].Summary.TWR == nil || !rngRes.Trackers[0].Summary.TWR.Round(core.ReturnPlaces).Equal(valDec("0.1")) ||
		!rngRes.Trackers[0].Summary.RealizedPnL.Equal(valDec("100")) || rngRes.Trackers[0].Summary.WinRate == nil {
		t.Errorf("range overview T1 summary = %+v, want full-history twr 0.1, realized 100, win rate 1", rngRes.Trackers[0].Summary)
	}
	if !rngRes.Trackers[1].Summary.RealizedPnL.Equal(valDec("20")) || rngRes.Trackers[1].Summary.WinRate != nil {
		t.Errorf("range overview T2 summary = %+v, want full-history realized 20, nil win rate", rngRes.Trackers[1].Summary)
	}
	// A range excluding the closed trade's close date (01-03) zeroes the
	// combined trade stats while per-tracker summaries remain unchanged.
	earlyRes, err := svc.Overview(ctx, core.ModeLive, core.DateRange{From: "2025-01-02", To: "2025-01-02"})
	if err != nil {
		t.Fatalf("Overview early range: %v", err)
	}
	if earlyRes.Combined.TradeStats.TotalTrades != 0 {
		t.Errorf("early range combined trades = %d, want 0", earlyRes.Combined.TradeStats.TotalTrades)
	}
	if !earlyRes.Trackers[0].Summary.RealizedPnL.Equal(valDec("100")) || earlyRes.Trackers[0].Summary.WinRate == nil {
		t.Errorf("early range T1 summary = %+v, want full-history realized 100 and win rate 1", earlyRes.Trackers[0].Summary)
	}
	if earlyRes.Trackers[1].Summary.LatestDate == nil || *earlyRes.Trackers[1].Summary.LatestDate != "2025-01-03" {
		t.Errorf("early range T2 latest date = %v, want full-history 2025-01-03", earlyRes.Trackers[1].Summary.LatestDate)
	}

	// Backtest mode selects only non-archived backtest trackers.
	btRes, err := svc.Overview(ctx, core.ModeBacktest, core.DateRange{})
	if err != nil {
		t.Fatalf("Overview backtest: %v", err)
	}
	if len(btRes.Trackers) != 1 || btRes.Trackers[0].Tracker.ID != "T4" {
		t.Fatalf("backtest trackers = %+v, want [T4]", btRes.Trackers)
	}

	_, err = svc.Overview(ctx, core.Mode("paper"), core.DateRange{})
	requireValidationField(t, err, "mode")
	_, err = svc.Overview(ctx, core.ModeLive, core.DateRange{From: "2025-01-05", To: "2025-01-01"})
	requireValidationField(t, err, "to")

	store.listErr = errors.New("list failed")
	if _, err := svc.Overview(ctx, core.ModeLive, core.DateRange{}); err == nil {
		t.Fatal("Overview should propagate list error")
	}
	store.listErr = nil

	// Empty tracker set: non-nil empty collections.
	emptyStore := newFakeAnalyticsStore()
	emptySvc := newAnalyticsTestService(emptyStore, &fakeAnalyticsCalendar{})
	empty, err := emptySvc.Overview(ctx, core.ModeLive, core.DateRange{})
	if err != nil {
		t.Fatalf("Overview empty: %v", err)
	}
	if empty.Combined.CombinedRows == nil || len(empty.Combined.CombinedRows) != 0 ||
		empty.Combined.OpenPositions == nil || len(empty.Combined.OpenPositions) != 0 ||
		empty.Trackers == nil || len(empty.Trackers) != 0 {
		t.Errorf("empty overview collections = %+v", empty.Combined)
	}
}

// --- tracker summary ---

func TestAnalyticsTrackerSummary(t *testing.T) {
	store := newFakeAnalyticsStore()
	tracker := anaTracker("T1", core.ModeLive, false)
	store.addTracker(tracker)
	// Unsorted rows: service sorts by trade_date.
	store.rows["T1"] = []core.DailyRow{
		anaRow("2025-01-03", "110", "0", "110", "0", "0.1"),
		anaRow("2025-01-02", "100", "0", "100", "0", "0"),
	}
	closed := anaEntry("eClosed", "AAPL", core.SideLong, "10", "0", "100", valTime(2025, 1, 2, 15, 0))
	partial := anaEntry("ePartial", "MSFT", core.SideLong, "5", "3", "50", valTime(2025, 1, 2, 15, 0))
	open := anaEntry("eOpen", "NVDA", core.SideLong, "2", "2", "10", valTime(2025, 1, 2, 15, 0))
	store.entries["T1"] = []core.Entry{closed, partial, open}
	xClosed := anaExit("x1", "eClosed", "10", "120", valTime(2025, 1, 3, 15, 0), core.ExitReasonTP, "20")
	xPartial := anaExit("x2", "ePartial", "2", "60", valTime(2025, 1, 3, 15, 0), core.ExitReasonManual, "5")
	xDeleted := anaExit("x3", "eOpen", "2", "20", valTime(2025, 1, 3, 15, 0), core.ExitReasonManual, "999")
	delAt := valTime(2025, 1, 4, 15, 0)
	xDeleted.DeletedAt = &delAt
	store.exits["T1"] = []core.Exit{xClosed, xPartial, xDeleted}

	svc := newAnalyticsTestService(store, nil)
	sum, err := svc.TrackerSummary(context.Background(), tracker)
	if err != nil {
		t.Fatalf("TrackerSummary: %v", err)
	}
	if sum.LatestDate == nil || *sum.LatestDate != "2025-01-03" {
		t.Errorf("latest date = %v, want 2025-01-03", sum.LatestDate)
	}
	if sum.LatestCash == nil || !sum.LatestCash.Equal(valDec("110")) ||
		sum.LatestEquity == nil || !sum.LatestEquity.Equal(valDec("110")) {
		t.Errorf("latest cash/equity = %v/%v, want 110/110", sum.LatestCash, sum.LatestEquity)
	}
	if sum.TWR == nil || !sum.TWR.Round(core.ReturnPlaces).Equal(valDec("0.1")) {
		t.Errorf("twr = %v, want 0.1", sum.TWR)
	}
	if sum.OpenLots != 2 {
		t.Errorf("open lots = %d, want 2", sum.OpenLots)
	}
	if !sum.RealizedPnL.Equal(valDec("25")) {
		t.Errorf("realized pnl = %s, want 25 (partial exits included, deleted excluded)", sum.RealizedPnL)
	}
	if sum.WinRate == nil || !sum.WinRate.Round(core.ReturnPlaces).Equal(valDec("1")) {
		t.Errorf("win rate = %v, want 1", sum.WinRate)
	}

	// Multiple summaries preserve input order.
	sums, err := svc.TrackerSummaries(context.Background(), []core.Tracker{tracker, anaTracker("T2", core.ModeLive, false)})
	if err != nil {
		t.Fatalf("TrackerSummaries: %v", err)
	}
	if len(sums) != 2 || sums[0].Tracker.ID != "T1" || sums[1].Tracker.ID != "T2" {
		t.Fatalf("summaries = %+v", sums)
	}
	// No rows -> null latest/TWR, zero realized, nil win rate, non-nil metrics.
	empty := sums[1]
	if empty.LatestDate != nil || empty.LatestCash != nil || empty.LatestEquity != nil || empty.TWR != nil {
		t.Errorf("empty summary should have nil latest/twr: %+v", empty)
	}
	if !empty.RealizedPnL.IsZero() || empty.OpenLots != 0 || empty.WinRate != nil {
		t.Errorf("empty summary = %+v", empty)
	}
}

func TestAnalyticsTrackerSummaryErrors(t *testing.T) {
	store := newFakeAnalyticsStore()
	tracker := anaTracker("T1", core.ModeLive, false)
	svc := newAnalyticsTestService(store, nil)
	store.rowsErr = errors.New("rows failed")
	if _, err := svc.TrackerSummary(context.Background(), tracker); err == nil {
		t.Fatal("TrackerSummary should propagate rows error")
	}
	store.rowsErr = nil
	store.entriesErr = errors.New("entries failed")
	if _, err := svc.TrackerSummary(context.Background(), tracker); err == nil {
		t.Fatal("TrackerSummary should propagate entries error")
	}
	store.entriesErr = nil
	store.exitsErr = errors.New("exits failed")
	if _, err := svc.TrackerSummary(context.Background(), tracker); err == nil {
		t.Fatal("TrackerSummary should propagate exits error")
	}
}
