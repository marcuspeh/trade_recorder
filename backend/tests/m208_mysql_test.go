package tests

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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

// m208PriceSource is a fake market-data PriceSource for the M2-08 production
// wiring tests (real CachedSource + market_days/daily_closes + real
// ValuationService + LedgerService trigger). Sessions are regular weekdays
// with a 16:00 America/New_York close; DailyBars honors closeFor and returns
// an overall error when down.
type m208PriceSource struct {
	mu       sync.Mutex
	down     bool
	closeFor func(symbol string, date core.Date) decimal.Decimal
}

func (p *m208PriceSource) setDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
}

func (p *m208PriceSource) Session(_ context.Context, date time.Time) (clients.Session, error) {
	p.mu.Lock()
	down := p.down
	p.mu.Unlock()
	if down {
		return clients.Session{}, errors.New("m208PriceSource: market data unavailable")
	}
	d := core.Date(date.Format(core.DateLayout))
	sess := backfillSession(d)
	sess.Date = d
	return sess, nil
}

func (p *m208PriceSource) DailyBars(_ context.Context, symbols []string, from, to time.Time) (map[string][]clients.Bar, map[string]error, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return nil, nil, errors.New("m208PriceSource: market data unavailable")
	}
	fromDate := core.Date(from.Format(core.DateLayout))
	toDate := core.Date(to.Format(core.DateLayout))
	out := make(map[string][]clients.Bar, len(symbols))
	for _, sym := range symbols {
		norm := strings.ToUpper(strings.TrimSpace(sym))
		bars := make([]clients.Bar, 0)
		for d := fromDate; d <= toDate; {
			if backfillSession(d).IsTradingDay {
				closePrice := decimal.NewFromInt(100)
				if p.closeFor != nil {
					closePrice = p.closeFor(norm, d)
				}
				bars = append(bars, clients.Bar{TradeDate: d, Close: closePrice})
			}
			day, err := time.Parse(core.DateLayout, string(d))
			if err != nil {
				break
			}
			d = core.Date(day.AddDate(0, 0, 1).Format(core.DateLayout))
		}
		out[norm] = bars
	}
	return out, map[string]error{}, nil
}

var _ clients.PriceSource = (*m208PriceSource)(nil)

type m208Env struct {
	*mysqlEnv
	valuation *services.ValuationService
	source    *m208PriceSource
	cached    *clients.CachedSource
}

// openM208Env builds the production wiring from main over real MySQL: shared
// CachedSource from NewCachedValuationService drives both the ledger's
// calendar-aware effective dates and valuation/analytics; LedgerService's
// trigger is the real synchronous ValuationService.
func openM208Env(t *testing.T, source *m208PriceSource, now time.Time) *m208Env {
	t.Helper()
	settings, db := openMySQLTestDB(t)
	store := services.NewStore(db)
	valSvc, cached := services.NewCachedValuationService(db, source, services.ValuationServiceConfig{
		Now:    func() time.Time { return now },
		Logger: discardLogger(),
	})
	ledger := services.NewLedgerService(store, services.Config{
		Now:      func() time.Time { return now },
		Trigger:  valSvc,
		Calendar: cached,
		Logger:   discardLogger(),
	})
	analytics := services.NewAnalyticsService(services.NewSQLAnalyticsStore(db), services.AnalyticsServiceConfig{
		Calendar: cached,
		Logger:   discardLogger(),
	})
	router := api.NewRouter(api.Deps{
		Service:     ledger,
		Analytics:   analytics,
		LastSession: valSvc,
		DB:          db,
		Logger:      discardLogger(),
		Idempotency: middleware.NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db)),
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &m208Env{
		mysqlEnv: &mysqlEnv{
			t: t, settings: settings, db: db, store: store,
			ledger: ledger, server: server, client: server.Client(),
		},
		valuation: valSvc,
		source:    source,
		cached:    cached,
	}
}

func (e *m208Env) createTracker(key string, mode core.Mode, started time.Time, ended *time.Time) string {
	e.t.Helper()
	body := map[string]any{
		"mode":       string(mode),
		"name":       "M208 " + key,
		"started_at": fmtTime(started),
	}
	if ended != nil {
		body["ended_at"] = fmtTime(*ended)
	}
	rec := e.do(http.MethodPut, "/api/v1/trackers/"+key, body, withActor("framework"))
	assertStatus(e.t, rec, http.StatusCreated)
	return assertStringField(e.t, decodeObject(e.t, rec), "id")
}

func (e *m208Env) dailyRows(trackerID string) []core.DailyRow {
	e.t.Helper()
	rows, err := repositories.NewDailyRepo(e.db).List(context.Background(), trackerID, nil, nil)
	if err != nil {
		e.t.Fatalf("list tracker_daily: %v", err)
	}
	return rows
}

func (e *m208Env) row(t *testing.T, trackerID, date string) core.DailyRow {
	t.Helper()
	return valDailyRowAt(t, e.dailyRows(trackerID), core.Date(date))
}

func (e *m208Env) lastRow(t *testing.T, trackerID string) core.DailyRow {
	t.Helper()
	rows := e.dailyRows(trackerID)
	if len(rows) == 0 {
		t.Fatalf("tracker %s has no tracker_daily rows", trackerID)
	}
	return rows[len(rows)-1]
}

func m208StatNum(t *testing.T, stats map[string]any, section, key, want string) {
	t.Helper()
	assertNum(t, asMap(t, stats[section], section), key, want)
}

func TestIntegrationM208MutationsReflectedSynchronously(t *testing.T) {
	source := &m208PriceSource{
		closeFor: func(symbol string, date core.Date) decimal.Decimal {
			if symbol == "AAPL" && date >= "2026-12-18" {
				return decimal.NewFromInt(110)
			}
			return decimal.NewFromInt(100)
		},
	}
	env := openM208Env(t, source, tNow)
	me := env.mysqlEnv

	trackerID := env.createTracker("m208-live", core.ModeLive, tStarted, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	if rows := env.dailyRows(trackerID); len(rows) != 14 {
		t.Fatalf("initial rows = %d, want 14", len(rows))
	}

	// Deposit 2000 on 12-02, entry 10 AAPL @ 100 on 12-10.
	analyticsDeposit(t, me, trackerID, "2000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	entryAt := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	entryID := analyticsEntry(t, me, trackerID, "AAPL", "LONG", 10, 100, entryAt, nil, nil)
	assertDirtyFromNull(t, env.db, trackerID)

	// Immediately after the entry response the series/stats/positions/trades
	// already reflect it (no separate scheduler tick): 12-18 mark 110.
	if row := env.lastRow(t, trackerID); row.TradeDate != "2026-12-18" {
		t.Fatalf("last row date = %s, want 2026-12-18", row.TradeDate)
	}
	row := env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after entry", row.Cash, "1000")
	assertValMoney(t, "12-18 positions after entry", row.PositionsValue, "1100")
	assertValMoney(t, "12-18 equity after entry", row.Equity, "2100")

	eq := analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/equity")
	eqRows := asSlice(t, eq["rows"], "rows")
	lastEq := asMap(t, eqRows[len(eqRows)-1], "last equity row")
	assertString(t, lastEq, "trade_date", "2026-12-18")
	assertNum(t, lastEq, "equity", "2100")
	assertNum(t, lastEq, "cash", "1000")
	assertNum(t, lastEq, "positions_value", "1100")

	stats := analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "2100")

	positions := asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions len = %d, want 1", len(positions))
	}
	pos := asMap(t, positions[0], "position")
	assertString(t, pos, "entry_id", entryID)
	assertNum(t, pos, "remaining_quantity", "10")
	assertNum(t, pos, "mark", "110")
	assertNum(t, pos, "unrealized_pnl", "100")

	trades := asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	if len(trades) != 1 {
		t.Fatalf("trades len = %d, want 1", len(trades))
	}
	trade := analyticsFindTrade(t, trades, entryID)
	assertString(t, trade, "status", "OPEN")
	assertNum(t, trade, "entry_price", "100")

	// Edit entry price 100 -> 105: cash 950, positions 10*110=1100, equity 2050.
	rec := env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"price": 105}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after entry edit", row.Cash, "950")
	assertValMoney(t, "12-18 equity after entry edit", row.Equity, "2050")
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "2050")
	trades = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	assertNum(t, analyticsFindTrade(t, trades, entryID), "entry_price", "105")

	// Partial exit 4 @ 108 on 12-15: cash 950+432=1382, positions 6*110=660,
	// equity 2042; trade realized PnL 4*(108-105)=12.
	exitID := analyticsExit(t, me, trackerID, 4, 108, tExit1, entryID, "MANUAL")
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after exit", row.Cash, "1382")
	assertValMoney(t, "12-18 positions after exit", row.PositionsValue, "660")
	assertValMoney(t, "12-18 equity after exit", row.Equity, "2042")
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "2042")
	positions = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions after partial exit = %d, want 1", len(positions))
	}
	assertNum(t, asMap(t, positions[0], "position"), "remaining_quantity", "6")
	trades = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	trade = analyticsFindTrade(t, trades, entryID)
	assertString(t, trade, "status", "PARTIALLY_CLOSED")
	assertNum(t, trade, "remaining_quantity", "6")
	assertNum(t, trade, "realized_pnl", "12")

	// Edit exit price 108 -> 110: cash 1390, equity 2050, realized 20.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"price": 110}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after exit edit", row.Cash, "1390")
	assertValMoney(t, "12-18 equity after exit edit", row.Equity, "2050")
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "2050")
	trades = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	trade = analyticsFindTrade(t, trades, entryID)
	assertNum(t, trade, "realized_pnl", "20")
	assertNum(t, trade, "remaining_quantity", "6")

	// Delete exit: entry reopens with 10 remaining, cash 950, equity 2050.
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+exitID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after exit delete", row.Cash, "950")
	assertValMoney(t, "12-18 positions after exit delete", row.PositionsValue, "1100")
	assertValMoney(t, "12-18 equity after exit delete", row.Equity, "2050")
	positions = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions after exit delete = %d, want 1", len(positions))
	}
	assertNum(t, asMap(t, positions[0], "position"), "remaining_quantity", "10")
	trades = asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	trade = analyticsFindTrade(t, trades, entryID)
	assertString(t, trade, "status", "OPEN")
	assertNum(t, trade, "realized_pnl", "0")

	// Delete entry: positions/trades disappear; deposit-only equity 2000.
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+entryID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 cash after entry delete", row.Cash, "2000")
	assertValMoney(t, "12-18 positions after entry delete", row.PositionsValue, "0")
	assertValMoney(t, "12-18 equity after entry delete", row.Equity, "2000")
	if got := len(asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")); got != 0 {
		t.Fatalf("positions after entry delete = %d, want 0", got)
	}
	if got := len(asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")); got != 0 {
		t.Fatalf("trades after entry delete = %d, want 0", got)
	}
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "2000")

	// Edit cash flow 2000 -> 3000, then delete it.
	cfs := asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/cash-flows")["cash_flows"], "cash_flows")
	if len(cfs) != 1 {
		t.Fatalf("cash flows len = %d, want 1", len(cfs))
	}
	cfID := assertStringField(t, asMap(t, cfs[0], "cash flow"), "id")
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+cfID, map[string]any{"amount": 3000}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 equity after cash flow edit", row.Equity, "3000")
	row = env.row(t, trackerID, "2026-12-02")
	assertValMoney(t, "12-02 external after cash flow edit", row.ExternalFlow, "3000")
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "3000")
	m208StatNum(t, stats, "performance", "net_deposits", "3000")

	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+cfID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = env.row(t, trackerID, "2026-12-18")
	assertValMoney(t, "12-18 equity after cash flow delete", row.Equity, "0")
	stats = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/stats")
	m208StatNum(t, stats, "performance", "ending_value", "0")
}

func TestIntegrationM208EffectiveDateUsesCachedCalendar(t *testing.T) {
	source := &m208PriceSource{}
	env := openM208Env(t, source, tNow)
	me := env.mysqlEnv

	trackerID := env.createTracker("m208-date", core.ModeLive, tStarted, nil)
	assertDirtyFromNull(t, env.db, trackerID)

	// 2026-12-10 22:00 UTC is 17:00 EST, after the regular close: the $500
	// deposit is effective Friday 2026-12-11, not 12-10.
	analyticsDeposit(t, me, trackerID, "500", time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	row10 := env.row(t, trackerID, "2026-12-10")
	assertValMoney(t, "12-10 external flow", row10.ExternalFlow, "0")
	assertValMoney(t, "12-10 equity", row10.Equity, "0")
	row11 := env.row(t, trackerID, "2026-12-11")
	assertValMoney(t, "12-11 external flow", row11.ExternalFlow, "500")
	assertValMoney(t, "12-11 equity", row11.Equity, "500")

	// Saturday deposit lands on Monday 2026-12-14.
	analyticsDeposit(t, me, trackerID, "200", time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	row14 := env.row(t, trackerID, "2026-12-14")
	assertValMoney(t, "12-14 external flow", row14.ExternalFlow, "200")
	assertValMoney(t, "12-14 equity", row14.Equity, "700")
}

func TestIntegrationM208HorizonShrinkTrimsTrailingRowsOnLastEventDelete(t *testing.T) {
	source := &m208PriceSource{}
	env := openM208Env(t, source, tNow)
	me := env.mysqlEnv

	// Backtest tracker without ended_at: the horizon is the latest event's
	// effective date, so deleting the latest event shrinks the horizon and
	// must delete trailing tracker_daily rows.
	trackerID := env.createTracker("m208-bt-shrink", core.ModeBacktest, tStarted, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	if rows := env.dailyRows(trackerID); len(rows) != 1 || rows[0].TradeDate != "2026-12-01" {
		t.Fatalf("initial backtest rows = %v, want only 2026-12-01", valRowDateStrings(rows))
	}

	cfID := analyticsDeposit(t, me, trackerID, "1000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	if last := env.lastRow(t, trackerID); last.TradeDate != "2026-12-02" {
		t.Fatalf("last row after deposit = %s, want 2026-12-02", last.TradeDate)
	}

	entryID := analyticsEntry(t, me, trackerID, "AAPL", "LONG", 10, 100, time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC), nil, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	if last := env.lastRow(t, trackerID); last.TradeDate != "2026-12-10" {
		t.Fatalf("last row after entry = %s, want 2026-12-10", last.TradeDate)
	}

	exitID := analyticsExit(t, me, trackerID, 4, 105, tExit1, entryID, "MANUAL")
	assertDirtyFromNull(t, env.db, trackerID)
	if last := env.lastRow(t, trackerID); last.TradeDate != "2026-12-15" {
		t.Fatalf("last row after exit = %s, want 2026-12-15", last.TradeDate)
	}

	// Delete the latest event (exit 12-15): rows beyond the new horizon 12-10
	// are removed immediately.
	rec := env.do(http.MethodDelete, "/api/v1/exits/"+exitID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows := env.dailyRows(trackerID)
	if last := env.lastRow(t, trackerID); last.TradeDate != "2026-12-10" {
		t.Fatalf("last row after exit delete = %s, want 2026-12-10 (%v)", last.TradeDate, valRowDateStrings(rows))
	}
	for _, r := range rows {
		if r.TradeDate > "2026-12-10" {
			t.Errorf("stale trailing row after exit delete: %s", r.TradeDate)
		}
	}

	// Delete the entry (12-10): horizon shrinks to the deposit date 12-02.
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+entryID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if len(rows) != 2 || rows[len(rows)-1].TradeDate != "2026-12-02" {
		t.Fatalf("rows after entry delete = %v, want 2026-12-01..2026-12-02", valRowDateStrings(rows))
	}

	// Delete the cash flow (12-02): horizon shrinks to started_at 12-01.
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+cfID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	rows = env.dailyRows(trackerID)
	if len(rows) != 1 || rows[0].TradeDate != "2026-12-01" {
		t.Fatalf("rows after cash flow delete = %v, want only 2026-12-01", valRowDateStrings(rows))
	}
}

func TestIntegrationM208MarketUnavailableWriteSucceedsThenBackfillHeals(t *testing.T) {
	ctx := context.Background()
	source := &m208PriceSource{}
	env := openM208Env(t, source, tNow)
	me := env.mysqlEnv

	trackerID := env.createTracker("m208-down", core.ModeLive, tStarted, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	analyticsDeposit(t, me, trackerID, "1000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)
	entryID := analyticsEntry(t, me, trackerID, "AAPL", "LONG", 10, 100, time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC), nil, nil)
	assertDirtyFromNull(t, env.db, trackerID)
	baseline := env.dailyRows(trackerID)
	baseline17 := valDailyRowAt(t, baseline, "2026-12-17")
	assertValMoney(t, "baseline 12-17 positions", baseline17.PositionsValue, "1000")
	assertValMoney(t, "baseline 12-17 equity", baseline17.Equity, "1000")

	// Market data service becomes unavailable and the 2026-12-16 calendar row
	// is not cached, so both the ledger's effective-date prefetch and the
	// synchronous recompute fail.
	source.setDown(true)
	if _, err := env.db.ExecContext(ctx, "DELETE FROM market_days WHERE trade_date = ?", "2026-12-16"); err != nil {
		t.Fatalf("delete market_days 12-16: %v", err)
	}

	// Exit 4 @ 100 at 2026-12-16 22:00 UTC (after close; true effective date
	// 12-17). The write succeeds with the NY-date fallback dirty marker 12-16.
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       100,
		"executed_at": fmtTime(time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)),
		"entry_id":    entryID,
		"reason":      "MANUAL",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	assertDirtyFrom(t, env.db, trackerID, "2026-12-16")

	// Recompute failed: existing tracker_daily rows are untouched (stale).
	row17 := env.row(t, trackerID, "2026-12-17")
	assertValMoney(t, "stale 12-17 positions after failed recompute", row17.PositionsValue, "1000")
	assertValMoney(t, "stale 12-17 equity after failed recompute", row17.Equity, "1000")

	// Tracker detail shows the stale indicator / pending recompute.
	detail := analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID)
	assertString(t, detail, "last_valued_date", "2026-12-18")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "recompute_pending", true)
	assertBool(t, detail, "stale", true)

	// mds recovers; the retry sweep (Backfill/DrainDirty) heals the tracker.
	source.setDown(false)
	if err := env.valuation.Backfill(ctx); err != nil {
		t.Fatalf("Backfill after recovery: %v", err)
	}
	assertDirtyFromNull(t, env.db, trackerID)

	// The exit's true effective date is 12-17: 12-16 still holds 10 shares,
	// 12-17 holds 6 shares + 400 cash. The earlier fallback dirty marker (12-16)
	// rebuilt the correct series.
	row16 := env.row(t, trackerID, "2026-12-16")
	assertValMoney(t, "12-16 positions after heal", row16.PositionsValue, "1000")
	row17 = env.row(t, trackerID, "2026-12-17")
	assertValMoney(t, "12-17 positions after heal", row17.PositionsValue, "600")
	assertValMoney(t, "12-17 cash after heal", row17.Cash, "400")
	assertValMoney(t, "12-17 equity after heal", row17.Equity, "1000")

	positions := asSlice(t, analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions after heal = %d, want 1", len(positions))
	}
	assertNum(t, asMap(t, positions[0], "position"), "remaining_quantity", "6")

	detail = analyticsGetJSON(t, me, "/api/v1/trackers/"+trackerID)
	assertBool(t, detail, "recompute_pending", false)
	assertBool(t, detail, "stale", false)
	assertString(t, detail, "last_valued_date", "2026-12-18")
}
