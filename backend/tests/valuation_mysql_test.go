package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/api"
	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// --- deterministic market-data fake for integration tests ---

type valMkt struct {
	mu sync.Mutex

	horizon   core.Date
	ensureErr error
	lastErr   error
	dailyErr  error

	symErrs map[string]error
	closes  map[string]decimal.Decimal

	ensureCalls int
	lastCalls   int
	barsCalls   int

	lastEnsureFrom, lastEnsureTo core.Date
	lastBarsFrom, lastBarsTo     core.Date
	lastSymbols                  []string
}

func newValMkt(horizon core.Date) *valMkt {
	return &valMkt{
		horizon: horizon,
		closes:  map[string]decimal.Decimal{},
	}
}

func (m *valMkt) setHorizon(d core.Date) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.horizon = d
}

func (m *valMkt) clearCalls() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureCalls, m.lastCalls, m.barsCalls = 0, 0, 0
}

func valNY() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		return time.UTC
	}
	return loc
}

func valSession(date core.Date) clients.Session {
	t, err := time.ParseInLocation(core.DateLayout, string(date), valNY())
	if err != nil {
		return clients.Session{Date: date, Status: "holiday"}
	}
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return clients.Session{Date: date, Status: "weekend"}
	}
	closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 16, 0, 0, 0, valNY()).UTC()
	return clients.Session{
		Date:            date,
		Status:          "regular",
		IsTradingDay:    true,
		SessionCloseUTC: &closeUTC,
	}
}

func valDayRange(from, to core.Date) []core.Date {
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

func (m *valMkt) EnsureSessions(_ context.Context, from, to core.Date) ([]clients.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureCalls++
	m.lastEnsureFrom, m.lastEnsureTo = from, to
	if m.ensureErr != nil {
		return nil, m.ensureErr
	}
	dates := valDayRange(from, to)
	out := make([]clients.Session, 0, len(dates))
	for _, d := range dates {
		out = append(out, valSession(d))
	}
	return out, nil
}

// Session implements services.EffectiveDateSource for the ledger's
// calendar-aware effective trade dates. date is a UTC-midnight date marker of
// the New York calendar date (clients.CachedSource.Session convention).
func (m *valMkt) Session(_ context.Context, date time.Time) (clients.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ensureErr != nil {
		return clients.Session{}, m.ensureErr
	}
	d := core.Date(date.Format(core.DateLayout))
	sess := valSession(d)
	sess.Date = d
	return sess, nil
}

func (m *valMkt) LastCompletedSession(_ context.Context, _ time.Time) (core.Date, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastCalls++
	if m.lastErr != nil {
		return "", m.lastErr
	}
	if !m.horizon.Valid() {
		return "", errors.New("valMkt: no horizon")
	}
	return m.horizon, nil
}

func (m *valMkt) DailyBars(_ context.Context, symbols []string, from, to time.Time) (map[string][]clients.Bar, map[string]error, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.barsCalls++
	fromDate := core.Date(from.Format(core.DateLayout))
	toDate := core.Date(to.Format(core.DateLayout))
	m.lastBarsFrom, m.lastBarsTo = fromDate, toDate
	m.lastSymbols = append([]string(nil), symbols...)
	if m.dailyErr != nil {
		return nil, nil, m.dailyErr
	}
	out := make(map[string][]clients.Bar, len(symbols))
	errs := make(map[string]error)
	for _, sym := range symbols {
		if err, ok := m.symErrs[sym]; ok {
			errs[sym] = err
			out[sym] = []clients.Bar{}
			continue
		}
		closes := m.closes[sym]
		if closes.IsZero() {
			closes = decimal.NewFromInt(100)
		}
		bars := make([]clients.Bar, 0)
		for _, d := range valDayRange(fromDate, toDate) {
			if !valSession(d).IsTradingDay {
				continue
			}
			bars = append(bars, clients.Bar{TradeDate: d, Close: closes})
		}
		out[sym] = bars
	}
	return out, errs, nil
}

var _ services.MarketDataSource = (*valMkt)(nil)

// --- integration env over real MySQL ---

type valEnv struct {
	*mysqlEnv
	valuation *services.ValuationService
	market    *valMkt
	now       time.Time
}

// openValEnv builds the full stack over real MySQL with a real
// SQLValuationStore and LedgerService wired to the valuation trigger. wrapStore
// and trigger allow failure/crash-recovery injection; both may be nil.
func openValEnv(
	t *testing.T,
	market *valMkt,
	now time.Time,
	wrapStore func(services.ValuationStore) services.ValuationStore,
	trigger func(*services.ValuationService) services.ValuationTrigger,
) *valEnv {
	t.Helper()
	settings, db := openMySQLTestDB(t)
	store := services.NewStore(db)
	var valStore services.ValuationStore = services.NewSQLValuationStore(db)
	if wrapStore != nil {
		valStore = wrapStore(valStore)
	}
	valSvc := services.NewValuationService(valStore, services.ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return now },
		Logger: discardLogger(),
	})
	var trig services.ValuationTrigger = valSvc
	if trigger != nil {
		trig = trigger(valSvc)
	}
	ledger := services.NewLedgerService(store, services.Config{
		Now:      func() time.Time { return now },
		Trigger:  trig,
		Calendar: market,
		Logger:   discardLogger(),
	})
	idem := middleware.NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	analytics := services.NewAnalyticsService(services.NewSQLAnalyticsStore(db), services.AnalyticsServiceConfig{
		Calendar: market,
		Logger:   discardLogger(),
	})
	router := api.NewRouter(api.Deps{
		Service:     ledger,
		Analytics:   analytics,
		LastSession: valSvc,
		DB:          db,
		Logger:      discardLogger(),
		Idempotency: idem,
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &valEnv{
		mysqlEnv: &mysqlEnv{
			t: t, settings: settings, db: db, store: store,
			ledger: ledger, server: server, client: server.Client(),
		},
		valuation: valSvc,
		market:    market,
		now:       now,
	}
}

func (e *valEnv) createTracker(key string, mode core.Mode, started time.Time, ended *time.Time) string {
	e.t.Helper()
	body := map[string]any{
		"mode":       string(mode),
		"name":       "Val " + key,
		"started_at": fmtTime(started),
	}
	if ended != nil {
		body["ended_at"] = fmtTime(*ended)
	}
	rec := e.do(http.MethodPut, "/api/v1/trackers/"+key, body, withActor("framework"))
	assertStatus(e.t, rec, http.StatusCreated)
	return assertStringField(e.t, decodeObject(e.t, rec), "id")
}

func (e *valEnv) dailyRows(trackerID string) []core.DailyRow {
	e.t.Helper()
	rows, err := repositories.NewDailyRepo(e.db).List(context.Background(), trackerID, nil, nil)
	if err != nil {
		e.t.Fatalf("list tracker_daily: %v", err)
	}
	return rows
}

func valDailyRowAt(t *testing.T, rows []core.DailyRow, date core.Date) core.DailyRow {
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

func assertValMoney(t *testing.T, label string, got decimal.Decimal, want string) {
	t.Helper()
	w, err := decimal.NewFromString(want)
	if err != nil {
		t.Fatalf("%s: bad expected decimal %q: %v", label, want, err)
	}
	if !got.Equal(w) {
		t.Errorf("%s = %s, want %s", label, got, want)
	}
}

func valRowDateStrings(rows []core.DailyRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = string(r.TradeDate)
	}
	return out
}

func valCreateDeposit(t *testing.T, env *valEnv, trackerID, amount string, at time.Time) string {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type":        "DEPOSIT",
		"amount":      json.Number(amount),
		"occurred_at": fmtTime(at),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	return assertStringField(t, decodeObject(t, rec), "id")
}

func valCreateEntry(t *testing.T, env *valEnv, trackerID, symbol, side string, qty, price any, at time.Time) string {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      symbol,
		"side":        side,
		"quantity":    qty,
		"price":       price,
		"executed_at": fmtTime(at),
		"commission":  0,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	return assertStringField(t, decodeObject(t, rec), "id")
}

// --- failure/counting store wrappers ---

type countingValStore struct {
	services.ValuationStore
	mu    sync.Mutex
	locks map[string]int
}

func (s *countingValStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx services.ValuationTx, tracker *core.Tracker) error) error {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = make(map[string]int)
	}
	s.locks[trackerID]++
	s.mu.Unlock()
	return s.ValuationStore.WithTrackerTx(ctx, trackerID, fn)
}

func (s *countingValStore) lockCount(trackerID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locks[trackerID]
}

type failValStore struct {
	services.ValuationStore
	failUpsert error
	failClear  error
}

func (s *failValStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx services.ValuationTx, tracker *core.Tracker) error) error {
	return s.ValuationStore.WithTrackerTx(ctx, trackerID, func(tx services.ValuationTx, tracker *core.Tracker) error {
		return fn(&failValTx{ValuationTx: tx, failUpsert: s.failUpsert, failClear: s.failClear}, tracker)
	})
}

type failValTx struct {
	services.ValuationTx
	failUpsert error
	failClear  error
}

func (t *failValTx) UpsertDailyRows(ctx context.Context, rows []core.DailyRow) error {
	if t.failUpsert != nil {
		return t.failUpsert
	}
	return t.ValuationTx.UpsertDailyRows(ctx, rows)
}

func (t *failValTx) ClearDirtyFrom(ctx context.Context, trackerID string) error {
	if t.failClear != nil {
		return t.failClear
	}
	return t.ValuationTx.ClearDirtyFrom(ctx, trackerID)
}

// --- tests ---

func TestIntegrationValuationRecomputeEditDelete(t *testing.T) {
	market := newValMkt("2026-12-18")
	market.closes["AAPL"] = mustDec(t, "100")
	env := openValEnv(t, market, tNow, nil, nil)
	ctx := context.Background()

	// Create tracker: initial dirty marker triggers recompute through the live
	// horizon (2026-12-18), flat zero rows from dedicated NY start date.
	trackerID := env.createTracker("val-live", core.ModeLive, tStarted, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	rows := env.dailyRows(trackerID)
	if got := valRowDateStrings(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-18" {
		t.Fatalf("initial row dates = %v, want 2026-12-01..2026-12-18", got)
	}
	assertValMoney(t, "12-01 equity", valDailyRowAt(t, rows, "2026-12-01").Equity, "0")

	// Deposit 1000 on 2026-12-02.
	cfID := valCreateDeposit(t, env, trackerID, "1000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	assertValMoney(t, "12-02 external", valDailyRowAt(t, rows, "2026-12-02").ExternalFlow, "1000")
	assertValMoney(t, "12-02 equity", valDailyRowAt(t, rows, "2026-12-02").Equity, "1000")
	assertValMoney(t, "12-01 equity after deposit", valDailyRowAt(t, rows, "2026-12-01").Equity, "0")

	// Entry 10 AAPL @ 100 on 2026-12-10 -> cash 1000-1000=0, positions 10*100=1000.
	entryID := valCreateEntry(t, env, trackerID, "aapl", "LONG", 10, 100, tEntryTime)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	dec9 := valDailyRowAt(t, rows, "2026-12-09")
	assertValMoney(t, "12-09 cash", dec9.Cash, "1000")
	assertValMoney(t, "12-09 positions", dec9.PositionsValue, "0")
	dec10 := valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 cash", dec10.Cash, "0")
	assertValMoney(t, "12-10 positions", dec10.PositionsValue, "1000")
	assertValMoney(t, "12-10 equity", dec10.Equity, "1000")
	assertValMoney(t, "12-10 return", dec10.DailyReturn, "0")

	// PATCH entry price 100 -> 110: cash 1000-1100=-100, equity 900.
	rec := env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"price": 110}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	dec10 = valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 cash after entry edit", dec10.Cash, "-100")
	assertValMoney(t, "12-10 equity after entry edit", dec10.Equity, "900")

	// Create exit: 4 @ 105 on 2026-12-15 -> cash -100+420=320, positions 6*100=600, equity 920.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       105,
		"executed_at": fmtTime(tExit1),
		"entry_id":    entryID,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	exitID := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	dec15 := valDailyRowAt(t, rows, "2026-12-15")
	assertValMoney(t, "12-15 cash", dec15.Cash, "320")
	assertValMoney(t, "12-15 positions", dec15.PositionsValue, "600")
	assertValMoney(t, "12-15 equity", dec15.Equity, "920")

	// PATCH exit price 105 -> 110: cash -100+440=340, positions 600, equity 940.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"price": 110}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	dec15 = valDailyRowAt(t, rows, "2026-12-15")
	assertValMoney(t, "12-15 cash after exit edit", dec15.Cash, "340")
	assertValMoney(t, "12-15 equity after exit edit", dec15.Equity, "940")

	// PATCH cash flow 1000 -> 2000: dirty moves back to 2026-12-02.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+cfID, map[string]any{"amount": 2000}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	assertValMoney(t, "12-02 external after edit", valDailyRowAt(t, rows, "2026-12-02").ExternalFlow, "2000")
	dec10 = valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 cash after deposit edit", dec10.Cash, "900")
	assertValMoney(t, "12-10 equity after deposit edit", dec10.Equity, "1900")
	dec15 = valDailyRowAt(t, rows, "2026-12-15")
	assertValMoney(t, "12-15 cash after deposit edit", dec15.Cash, "1340")
	assertValMoney(t, "12-15 positions after deposit edit", dec15.PositionsValue, "600")
	assertValMoney(t, "12-15 equity after deposit edit", dec15.Equity, "1940")

	// DELETE exit: remaining restores to 10, 12-15 cash 900, positions 1000, equity 1900.
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+exitID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	dec15 = valDailyRowAt(t, rows, "2026-12-15")
	assertValMoney(t, "12-15 cash after exit delete", dec15.Cash, "900")
	assertValMoney(t, "12-15 positions after exit delete", dec15.PositionsValue, "1000")
	assertValMoney(t, "12-15 equity after exit delete", dec15.Equity, "1900")

	// DELETE cash flow: 12-02 external 0; 12-10 cash -1100, equity -100.
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+cfID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	assertValMoney(t, "12-02 external after delete", valDailyRowAt(t, rows, "2026-12-02").ExternalFlow, "0")
	dec10 = valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 cash after deposit delete", dec10.Cash, "-1100")
	assertValMoney(t, "12-10 positions after deposit delete", dec10.PositionsValue, "1000")
	assertValMoney(t, "12-10 equity after deposit delete", dec10.Equity, "-100")

	// DELETE entry: positions and entry cash disappear.
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+entryID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if got := valRowDateStrings(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-18" {
		t.Fatalf("final row dates = %v, want 2026-12-01..2026-12-18", got)
	}
	dec10 = valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 cash after entry delete", dec10.Cash, "0")
	assertValMoney(t, "12-10 positions after entry delete", dec10.PositionsValue, "0")
	assertValMoney(t, "12-10 equity after entry delete", dec10.Equity, "0")

	// Sanity: no recompute errors and rows read back through the SQL repo.
	if _, err := repositories.NewDailyRepo(env.db).GetLastDate(ctx, trackerID); err != nil {
		t.Fatalf("GetLastDate: %v", err)
	}
}

func TestIntegrationValuationDirtyDeleteRemovesStaleRowsBeforeNewFirst(t *testing.T) {
	market := newValMkt("2026-12-18")
	market.closes["AAPL"] = mustDec(t, "100")
	env := openValEnv(t, market, tNow, nil, nil)

	trackerID := env.createTracker("val-shift", core.ModeLive, tStarted, nil)
	// Entry dated before started_at pulls the first valuation date back to 2026-11-25.
	entryAt := time.Date(2026, 11, 25, 15, 30, 0, 0, time.UTC)
	entryID := valCreateEntry(t, env, trackerID, "AAPL", "LONG", 1, 50, entryAt)
	assertDirtyFromNull(t, env.db, trackerID)
	rows := env.dailyRows(trackerID)
	if rows[0].TradeDate != "2026-11-25" {
		t.Fatalf("first row = %s, want 2026-11-25", rows[0].TradeDate)
	}
	assertValMoney(t, "11-25 positions", rows[0].PositionsValue, "100")

	// Deleting the early entry moves the first date back to started_at
	// (2026-12-01); rows before the new first must be removed.
	rec := env.do(http.MethodDelete, "/api/v1/entries/"+entryID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if rows[0].TradeDate != "2026-12-01" {
		t.Fatalf("first row after delete = %s, want 2026-12-01; dates=%v", rows[0].TradeDate, valRowDateStrings(rows))
	}
	for _, r := range rows {
		if r.TradeDate < "2026-12-01" {
			t.Errorf("stale row before new first remained: %s", r.TradeDate)
		}
	}
	assertValMoney(t, "12-01 positions after delete", rows[0].PositionsValue, "0")
}

func TestIntegrationValuationHorizonShrinkTrimsRowsAndFullRebuildRemovesStale(t *testing.T) {
	market := newValMkt("2026-12-18")
	env := openValEnv(t, market, tNow, nil, nil)
	ctx := context.Background()

	started := tStarted
	endedLong := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	trackerID := env.createTracker("val-backtest", core.ModeBacktest, started, &endedLong)
	assertDirtyFromNull(t, env.db, trackerID)
	rows := env.dailyRows(trackerID)
	if got := valRowDateStrings(rows); len(got) != 14 || got[len(got)-1] != "2026-12-18" {
		t.Fatalf("initial backtest rows = %v, want 2026-12-01..2026-12-18", got)
	}

	// Shrink ended_at to 2026-12-10: rows beyond the new horizon are trimmed.
	endedShort := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	rec := env.do(http.MethodPut, "/api/v1/trackers/val-backtest", map[string]any{
		"mode":       "backtest",
		"name":       "Val val-backtest",
		"started_at": fmtTime(started),
		"ended_at":   fmtTime(endedShort),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if got := valRowDateStrings(rows); len(got) != 8 || got[len(got)-1] != "2026-12-10" {
		t.Fatalf("shrunk rows = %v, want 2026-12-01..2026-12-10", got)
	}

	// Stale row written directly (simulating a partial/old write) with dirty nil
	// is removed by an explicit full-rebuild Recompute.
	if err := repositories.NewDailyRepo(env.db).UpsertBatch(ctx, []core.DailyRow{{
		TrackerID: trackerID,
		TradeDate: "2026-12-17",
		Cash:      decimal.Zero,
		Equity:    decimal.NewFromInt(7),
	}}); err != nil {
		t.Fatalf("insert stale row: %v", err)
	}
	if err := env.valuation.Recompute(ctx, trackerID); err != nil {
		t.Fatalf("explicit Recompute: %v", err)
	}
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if got := valRowDateStrings(rows); len(got) != 8 || got[len(got)-1] != "2026-12-10" {
		t.Fatalf("rows after full rebuild = %v, want 2026-12-01..2026-12-10 (stale 12-17 removed)", got)
	}
}

func TestIntegrationValuationFailureLeavesDirtyAndBackfillRecovers(t *testing.T) {
	ctx := context.Background()

	t.Run("calendar failure then startup backfill", func(t *testing.T) {
		market := newValMkt("2026-12-18")
		market.closes["AAPL"] = mustDec(t, "100")
		market.ensureErr = errors.New("calendar unavailable")
		env := openValEnv(t, market, tNow, nil, nil)

		// Writes succeed even though post-commit Recompute fails; dirty marker
		// remains and no tracker_daily rows are written.
		trackerID := env.createTracker("val-fail", core.ModeLive, tStarted, nil)
		assertDirtyFrom(t, env.db, trackerID, "2026-12-01")
		if rows := env.dailyRows(trackerID); len(rows) != 0 {
			t.Fatalf("rows after failed calendar recompute = %d, want 0", len(rows))
		}
		entryID := valCreateEntry(t, env, trackerID, "AAPL", "LONG", 10, 100, tEntryTime)
		_ = entryID
		assertDirtyFrom(t, env.db, trackerID, "2026-12-01")
		if rows := env.dailyRows(trackerID); len(rows) != 0 {
			t.Fatalf("rows after second failed recompute = %d, want 0", len(rows))
		}

		// Simulate process restart: a fresh ValuationService over the same
		// database and a healthy market recovers the dirty tracker on startup.
		market.ensureErr = nil
		restarted := services.NewValuationService(services.NewSQLValuationStore(env.db), services.ValuationServiceConfig{
			Market: market,
			Now:    func() time.Time { return tNow },
			Logger: discardLogger(),
		})
		if err := restarted.Backfill(ctx); err != nil {
			t.Fatalf("startup Backfill: %v", err)
		}
		assertDirtyFromNull(t, env.db, trackerID)
		rows := env.dailyRows(trackerID)
		if got := valRowDateStrings(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-18" {
			t.Fatalf("backfilled rows = %v, want 2026-12-01..2026-12-18", got)
		}
		dec10 := valDailyRowAt(t, rows, "2026-12-10")
		assertValMoney(t, "12-10 cash", dec10.Cash, "-1000")
		assertValMoney(t, "12-10 positions", dec10.PositionsValue, "1000")
		assertValMoney(t, "12-10 equity", dec10.Equity, "0")

		if err := restarted.Backfill(ctx); err != nil {
			t.Fatalf("second Backfill: %v", err)
		}
	})

	t.Run("crash between commit and recompute recovered on startup", func(t *testing.T) {
		market := newValMkt("2026-12-18")
		// Ledger writes with no valuation trigger mimic a crash after commit
		// and before Recompute runs.
		env := openValEnv(t, market, tNow, nil, func(*services.ValuationService) services.ValuationTrigger {
			return nil
		})
		noTriggerLedger := services.NewLedgerService(env.store, services.Config{
			Now:    func() time.Time { return tNow },
			Logger: discardLogger(),
		})
		tr, created, err := noTriggerLedger.UpsertTracker(ctx, "val-crash", services.TrackerInput{
			Mode:         core.ModeLive,
			Name:         "Crash",
			BaseCurrency: "USD",
			StartedAt:    tStarted,
		}, core.ActorFramework)
		if err != nil || !created {
			t.Fatalf("UpsertTracker: created=%v err=%v", created, err)
		}
		assertDirtyFrom(t, env.db, tr.ID, "2026-12-01")
		if rows := env.dailyRows(tr.ID); len(rows) != 0 {
			t.Fatalf("rows before backfill = %d, want 0", len(rows))
		}
		// New process ValuationService startup backfill picks up the dirty tracker.
		fresh := services.NewValuationService(services.NewSQLValuationStore(env.db), services.ValuationServiceConfig{
			Market: market,
			Now:    func() time.Time { return tNow },
			Logger: discardLogger(),
		})
		if err := fresh.Backfill(ctx); err != nil {
			t.Fatalf("Backfill: %v", err)
		}
		assertDirtyFromNull(t, env.db, tr.ID)
		if rows := env.dailyRows(tr.ID); len(rows) != 14 {
			t.Fatalf("rows after crash-recovery backfill = %d, want 14", len(rows))
		}
	})

	t.Run("store failure rolls back daily rows and dirty clear", func(t *testing.T) {
		market := newValMkt("2026-12-18")
		market.closes["AAPL"] = mustDec(t, "100")
		env := openValEnv(t, market, tNow, nil, nil)

		trackerID := env.createTracker("val-rollback", core.ModeLive, tStarted, nil)
		entryID := valCreateEntry(t, env, trackerID, "AAPL", "LONG", 10, 100, tEntryTime)
		baseline := env.dailyRows(trackerID)
		if len(baseline) != 14 {
			t.Fatalf("baseline rows = %d, want 14", len(baseline))
		}
		baseDec10 := valDailyRowAt(t, baseline, "2026-12-10")
		assertValMoney(t, "baseline 12-10 cash", baseDec10.Cash, "-1000")

		// PATCH entry price in a no-trigger ledger so the dirty marker stays set.
		noTrigger := services.NewLedgerService(env.store, services.Config{
			Now:    func() time.Time { return tNow },
			Logger: discardLogger(),
		})
		patch := services.EntryPatch{
			Price: services.Some(decimal.NewFromInt(120)),
		}
		if _, _, err := noTrigger.PatchEntry(ctx, entryID, patch, core.ActorUI); err != nil {
			t.Fatalf("PatchEntry: %v", err)
		}
		ctxDirty := "2026-12-10"
		assertDirtyFrom(t, env.db, trackerID, ctxDirty)

		for _, tc := range []struct {
			name string
			fail error
		}{
			{"upsert failure", errors.New("injected upsert failure")},
		} {
			failing := services.NewValuationService(&failValStore{
				ValuationStore: services.NewSQLValuationStore(env.db),
				failUpsert:     tc.fail,
			}, services.ValuationServiceConfig{
				Market: market,
				Now:    func() time.Time { return tNow },
				Logger: discardLogger(),
			})
			if err := failing.Recompute(ctx, trackerID); err == nil {
				t.Fatalf("%s: Recompute unexpectedly succeeded", tc.name)
			}
			assertDirtyFrom(t, env.db, trackerID, ctxDirty)
			rows := env.dailyRows(trackerID)
			if len(rows) != len(baseline) {
				t.Fatalf("%s: rows after rollback = %d, want %d", tc.name, len(rows), len(baseline))
			}
			assertValMoney(t, tc.name+": rolled-back 12-10 cash", valDailyRowAt(t, rows, "2026-12-10").Cash, "-1000")
		}

		// ClearDirtyFrom failure rolls back the replacement upsert too.
		failingClear := services.NewValuationService(&failValStore{
			ValuationStore: services.NewSQLValuationStore(env.db),
			failClear:      errors.New("injected clear failure"),
		}, services.ValuationServiceConfig{
			Market: market,
			Now:    func() time.Time { return tNow },
			Logger: discardLogger(),
		})
		if err := failingClear.Recompute(ctx, trackerID); err == nil {
			t.Fatal("Recompute succeeded despite ClearDirtyFrom failure")
		}
		assertDirtyFrom(t, env.db, trackerID, ctxDirty)
		rows := env.dailyRows(trackerID)
		if len(rows) != len(baseline) {
			t.Fatalf("rows after clear-failure rollback = %d, want %d", len(rows), len(baseline))
		}
		assertValMoney(t, "clear-failure: rolled-back 12-10 cash", valDailyRowAt(t, rows, "2026-12-10").Cash, "-1000")

		// A healthy service retries successfully and updates the rows.
		if err := env.valuation.Recompute(ctx, trackerID); err != nil {
			t.Fatalf("retry Recompute: %v", err)
		}
		assertDirtyFromNull(t, env.db, trackerID)
		updated := env.dailyRows(trackerID)
		assertValMoney(t, "retried 12-10 cash", valDailyRowAt(t, updated, "2026-12-10").Cash, "-1200")
		assertValMoney(t, "retried 12-10 positions", valDailyRowAt(t, updated, "2026-12-10").PositionsValue, "1000")
	})
}

func TestIntegrationValuationBackfillBehindHorizon(t *testing.T) {
	ctx := context.Background()
	market := newValMkt("2026-12-10")
	market.closes["AAPL"] = mustDec(t, "100")
	env := openValEnv(t, market, tNow, nil, nil)

	// Live tracker valued through the earlier horizon (2026-12-10).
	liveID := env.createTracker("bf-live", core.ModeLive, tStarted, nil)
	valCreateDeposit(t, env, liveID, "500", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, liveID)
	if rows := env.dailyRows(liveID); rows[len(rows)-1].TradeDate != "2026-12-10" {
		t.Fatalf("bf-live initial last row = %s, want 2026-12-10", rows[len(rows)-1].TradeDate)
	}

	// Archived live tracker (frozen; behind-horizon backfill must skip it).
	archivedID := env.createTracker("bf-archived", core.ModeLive, tStarted, nil)
	rec := env.do(http.MethodPatch, "/api/v1/trackers/"+archivedID, map[string]any{"archived": true}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)

	// Backtest tracker with ended_at 2026-12-18; truncate its rows so it is
	// clean (dirty nil) but behind its expected ended_at horizon.
	ended := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	btID := env.createTracker("bf-backtest", core.ModeBacktest, tStarted, &ended)
	assertDirtyFromNull(t, env.db, btID)
	if err := repositories.NewDailyRepo(env.db).DeleteFromDate(ctx, btID, "2026-12-15"); err != nil {
		t.Fatalf("truncate backtest rows: %v", err)
	}
	if rows := env.dailyRows(btID); rows[len(rows)-1].TradeDate != "2026-12-14" {
		t.Fatalf("bf-backtest truncated last row = %s, want 2026-12-14", rows[len(rows)-1].TradeDate)
	}

	// Advance the live horizon to 2026-12-18. Before Backfill the HTTP stale
	// indicator reports the live tracker behind expected session.
	market.setHorizon("2026-12-18")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+liveID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	assertString(t, detail, "last_valued_date", "2026-12-10")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "recompute_pending", false)
	assertBool(t, detail, "stale", true)

	// Startup backfill with a fresh service over the same DB.
	spy := &countingValStore{ValuationStore: services.NewSQLValuationStore(env.db)}
	fresh := services.NewValuationService(spy, services.ValuationServiceConfig{
		Market: market,
		Now:    func() time.Time { return tNow },
		Logger: discardLogger(),
	})
	if err := fresh.Backfill(ctx); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	assertDirtyFromNull(t, env.db, liveID)

	liveRows := env.dailyRows(liveID)
	if got := liveRows[len(liveRows)-1].TradeDate; got != "2026-12-18" {
		t.Errorf("bf-live last row after backfill = %s, want 2026-12-18", got)
	}
	assertValMoney(t, "bf-live 12-14 equity (extended flat)", valDailyRowAt(t, liveRows, "2026-12-14").Equity, "500")
	if got := spy.lockCount(liveID); got != 1 {
		t.Errorf("bf-live lock count = %d, want 1", got)
	}

	btRows := env.dailyRows(btID)
	if got := valRowDateStrings(btRows); len(got) != 14 || got[len(got)-1] != "2026-12-18" {
		t.Errorf("bf-backtest rows after backfill = %v, want 2026-12-01..2026-12-18", got)
	}
	if got := spy.lockCount(btID); got != 1 {
		t.Errorf("bf-backtest lock count = %d, want 1", got)
	}

	// Archived clean tracker was skipped.
	if got := spy.lockCount(archivedID); got != 0 {
		t.Errorf("bf-archived lock count = %d, want 0 (skipped)", got)
	}
	archRows := env.dailyRows(archivedID)
	if got := archRows[len(archRows)-1].TradeDate; got != "2026-12-10" {
		t.Errorf("bf-archived last row = %s, want frozen 2026-12-10", got)
	}

	// A second Backfill is a no-op for up-to-date trackers.
	if err := fresh.Backfill(ctx); err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if got := spy.lockCount(liveID); got != 1 {
		t.Errorf("bf-live lock count after second Backfill = %d, want 1", got)
	}
	if got := spy.lockCount(btID); got != 1 {
		t.Errorf("bf-backtest lock count after second Backfill = %d, want 1", got)
	}
	if got := spy.lockCount(archivedID); got != 0 {
		t.Errorf("bf-archived lock count after second Backfill = %d, want 0", got)
	}

	// Stale indicator clears after backfill.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+liveID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertString(t, detail, "last_valued_date", "2026-12-18")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "stale", false)

}
