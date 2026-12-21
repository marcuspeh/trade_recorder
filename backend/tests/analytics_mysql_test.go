package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/api"
	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// --- helpers shared by the analytics integration tests ---

func analyticsDeposit(t *testing.T, env *mysqlEnv, trackerID, amount string, at time.Time) string {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type":        "DEPOSIT",
		"amount":      amount,
		"occurred_at": fmtTime(at),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	return assertStringField(t, decodeObject(t, rec), "id")
}

func analyticsEntry(t *testing.T, env *mysqlEnv, trackerID, symbol, side string, qty, price any, at time.Time, sl, tp any) string {
	t.Helper()
	body := map[string]any{
		"symbol":      symbol,
		"side":        side,
		"quantity":    qty,
		"price":       price,
		"executed_at": fmtTime(at),
	}
	if sl != nil {
		body["stop_loss"] = sl
	}
	if tp != nil {
		body["take_profit"] = tp
	}
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", body, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	return assertStringField(t, decodeObject(t, rec), "id")
}

func analyticsExit(t *testing.T, env *mysqlEnv, trackerID string, qty, price any, at time.Time, entryID, reason string) string {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    qty,
		"price":       price,
		"executed_at": fmtTime(at),
		"entry_id":    entryID,
		"reason":      reason,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	allocs := asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
	return assertStringField(t, asMap(t, allocs[0], "allocation"), "id")
}

func analyticsGetJSON(t *testing.T, env *mysqlEnv, path string) map[string]any {
	t.Helper()
	rec := env.do(http.MethodGet, path, nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	return decodeObject(t, rec)
}

func analyticsDailyRow(t *testing.T, env *valEnv, trackerID, date string) core.DailyRow {
	t.Helper()
	return valDailyRowAt(t, env.dailyRows(trackerID), core.Date(date))
}

func analyticsFindTrade(t *testing.T, trades []any, entryID string) map[string]any {
	t.Helper()
	for _, raw := range trades {
		m := asMap(t, raw, "trade")
		if m["entry_id"] == entryID {
			return m
		}
	}
	t.Fatalf("trade for entry %s not found", entryID)
	return nil
}

func analyticsFindOverviewRow(t *testing.T, rows []any, id string) map[string]any {
	t.Helper()
	for _, raw := range rows {
		m := asMap(t, raw, "overview tracker")
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("overview tracker %s not found", id)
	return nil
}

// --- PRD §12 item 4: edit/delete rebuilds affected daily rows and stats ---

func TestIntegrationAnalyticsEditDeleteRebuildsDailyAndStats(t *testing.T) {
	market := newValMkt("2026-12-18")
	market.closes["AAPL"] = mustDec(t, "100")
	env := openValEnv(t, market, tNow, nil, nil)
	ctx := context.Background()

	trackerID := env.createTracker("ana-edit", core.ModeLive, tStarted, nil)
	analyticsDeposit(t, env.mysqlEnv, trackerID, "2000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, trackerID)

	// Latest mark from daily_closes (analytics reads marks from this cache,
	// independent of the valMkt fake used for valuation).
	fetchedAt := time.Date(2026, 12, 18, 21, 5, 0, 0, time.UTC)
	if err := repositories.NewDailyCloseRepo(env.db).UpsertBatch(ctx, []models.DailyClose{{
		Symbol:    "AAPL",
		TradeDate: "2026-12-18",
		Close:     mustDec(t, "110"),
		FetchedAt: fetchedAt,
	}}); err != nil {
		t.Fatalf("seed daily_closes: %v", err)
	}

	entryAt := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	entryID := analyticsEntry(t, env.mysqlEnv, trackerID, "AAPL", "LONG", 10, 100, entryAt, 90, 120)
	assertDirtyFromNull(t, env.db, trackerID)

	// Open position before any exit: 10 remaining, marked at 110 from
	// daily_closes (unrealized +10/share, R = 10/10 = 1, planned R:R 2).
	positions := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions len = %d, want 1", len(positions))
	}
	pos := asMap(t, positions[0], "position")
	assertString(t, pos, "entry_id", entryID)
	assertString(t, pos, "symbol", "AAPL")
	assertString(t, pos, "status", "OPEN")
	assertNum(t, pos, "remaining_quantity", "10")
	assertNum(t, pos, "mark", "110")
	assertString(t, pos, "mark_date", "2026-12-18")
	assertString(t, pos, "mark_as_of", fmtTime(fetchedAt))
	assertNum(t, pos, "unrealized_pnl", "100")
	assertNum(t, pos, "unrealized_r", "1")
	assertNum(t, pos, "planned_rr", "2")
	assertNum(t, pos, "current_rr", "0.5") // |120-110| / |110-90|

	// Partial exit 4 @ 115 on 12-15: realized 60; 6 remaining.
	exit1ID := analyticsExit(t, env.mysqlEnv, trackerID, 4, 115, tExit1, entryID, "MANUAL")
	assertDirtyFromNull(t, env.db, trackerID)
	row := analyticsDailyRow(t, env, trackerID, "2026-12-15")
	assertValMoney(t, "12-15 cash after partial exit", row.Cash, "1460")
	assertValMoney(t, "12-15 positions after partial exit", row.PositionsValue, "600")
	assertValMoney(t, "12-15 equity after partial exit", row.Equity, "2060")
	assertValMoney(t, "12-15 return after partial exit", row.DailyReturn, "0.03")

	rec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats", nil)
	assertStatus(t, rec, http.StatusOK)
	stats := decodeObject(t, rec)
	perf := asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "starting_value", "0")
	assertNum(t, perf, "ending_value", "2060")
	assertNum(t, perf, "net_deposits", "2000")
	assertNum(t, perf, "trading_days", "14")
	assertNum(t, perf, "total_return", "0.03")
	// Open lot days: 12-10..12-15 (partial exit leaves 6 open) = 4 of 14.
	assertNum(t, perf, "exposure", "0.285714285714")
	ts := asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "0") // partial exits are not closed trades
	assertNum(t, ts, "net_realized_pnl", "0")
	assertNull(t, ts, "win_rate")

	// Trades endpoint: one partially closed open trade with its exit and fees.
	trades := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	if len(trades) != 1 {
		t.Fatalf("trades len = %d, want 1", len(trades))
	}
	trade := analyticsFindTrade(t, trades, entryID)
	assertString(t, trade, "status", "PARTIALLY_CLOSED")
	assertString(t, trade, "kind", "open")
	assertNum(t, trade, "remaining_quantity", "6")
	assertNum(t, trade, "realized_pnl", "60")
	assertNum(t, trade, "realized_r", "0.6") // 60 / (10 * 10)
	assertNum(t, trade, "planned_rr", "2")
	assertNull(t, trade, "close_time")
	if exits := asSlice(t, trade["exits"], "exits"); len(exits) != 1 {
		t.Fatalf("trade exits = %d, want 1", len(exits))
	}

	// Equity endpoint: 14 rows; 12-15 cumulative TWR 0.03, no drawdown.
	eq := analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/equity")
	assertString(t, eq, "range_return_basis", "full_history")
	eqRows := asSlice(t, eq["rows"], "rows")
	if len(eqRows) != 14 {
		t.Fatalf("equity rows = %d, want 14", len(eqRows))
	}
	eq15 := asMap(t, eqRows[13], "rows[13]") // 2026-12-18
	assertString(t, eq15, "trade_date", "2026-12-18")
	assertNum(t, eq15, "equity", "2060")
	assertNum(t, eq15, "cumulative_twr", "0.03")
	assertNum(t, eq15, "drawdown", "0")

	// Final exit 6 @ 120 on 12-16 closes the trade (realized 180, R 1.8).
	exit2ID := analyticsExit(t, env.mysqlEnv, trackerID, 6, 120, tExit2, entryID, "TP")
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-16")
	assertValMoney(t, "12-16 equity after final exit", row.Equity, "2180")

	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "2180")
	assertNum(t, perf, "total_return", "0.09")
	// Final exit effective 12-16 closes the lot, so 12-16 is not an open-lot day.
	assertNum(t, perf, "exposure", "0.285714285714")
	ts = asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "1")
	assertNum(t, ts, "wins", "1")
	assertNum(t, ts, "win_rate", "1")
	assertNum(t, ts, "net_realized_pnl", "180")
	assertNum(t, ts, "average_realized_r", "1.8")
	assertNum(t, ts, "average_planned_rr", "2")
	reasons := asMap(t, ts["exit_reasons"], "exit_reasons")
	assertNum(t, asMap(t, reasons["MANUAL"], "MANUAL"), "count", "1")
	assertNum(t, asMap(t, reasons["MANUAL"], "MANUAL"), "net_pnl", "60")
	assertNum(t, asMap(t, reasons["TP"], "TP"), "count", "1")
	assertNum(t, asMap(t, reasons["TP"], "TP"), "net_pnl", "120")

	trades = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	closedTrade := analyticsFindTrade(t, trades, entryID)
	assertString(t, closedTrade, "status", "CLOSED")
	assertString(t, closedTrade, "kind", "closed")
	assertNum(t, closedTrade, "realized_pnl", "180")
	assertNum(t, closedTrade, "realized_r", "1.8")
	assertString(t, closedTrade, "close_date", "2026-12-16")
	assertNum(t, closedTrade, "holding_duration_seconds", "520200") // 12-10 15:30 -> 12-16 16:00
	if exits := asSlice(t, closedTrade["exits"], "exits"); len(exits) != 2 {
		t.Fatalf("closed trade exits = %d, want 2", len(exits))
	}

	// Edit historical exit1 price 115 -> 118: daily rows and stats rebuild.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exit1ID, map[string]any{"price": 118}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-15")
	assertValMoney(t, "12-15 equity after exit edit", row.Equity, "2072")
	assertValMoney(t, "12-15 cash after exit edit", row.Cash, "1472")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "2192")
	assertNum(t, perf, "total_return", "0.096")
	ts = asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "net_realized_pnl", "192")
	assertNum(t, ts, "average_realized_r", "1.92")

	// Delete final exit: remaining restores to 6; trade stats drop to zero
	// closed trades and daily rows are rebuilt through the horizon.
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+exit2ID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-16")
	assertValMoney(t, "12-16 equity after exit delete", row.Equity, "2072")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "2072")
	assertNum(t, perf, "total_return", "0.036")
	ts = asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "0")
	assertNum(t, ts, "net_realized_pnl", "0")
	positions = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions after exit delete = %d, want 1", len(positions))
	}
	assertNum(t, asMap(t, positions[0], "position"), "remaining_quantity", "6")

	// Delete the remaining exit: entry reopens with all 10 remaining.
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+exit1ID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "2000")
	assertNum(t, perf, "total_return", "0")
	ts = asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "0")
	positions = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions after reopening = %d, want 1", len(positions))
	}
	pos = asMap(t, positions[0], "position")
	assertString(t, pos, "status", "OPEN")
	assertNum(t, pos, "remaining_quantity", "10")

	// Edit the entry price 100 -> 110: daily rows and stats rebuild.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"price": 110}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-10")
	assertValMoney(t, "12-10 cash after entry edit", row.Cash, "900")
	assertValMoney(t, "12-10 positions after entry edit", row.PositionsValue, "1000")
	assertValMoney(t, "12-10 equity after entry edit", row.Equity, "1900")
	assertValMoney(t, "12-10 return after entry edit", row.DailyReturn, "-0.05")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "1900")
	assertNum(t, perf, "total_return", "-0.05")
	assertNum(t, perf, "exposure", "0.5")
	trades = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	trade = analyticsFindTrade(t, trades, entryID)
	assertNum(t, trade, "entry_price", "110")
	assertNum(t, trade, "planned_rr", "0.5") // |120-110| / |110-90|

	// Delete the entry: positions and entry cash disappear from daily rows.
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+entryID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-10")
	assertValMoney(t, "12-10 cash after entry delete", row.Cash, "2000")
	assertValMoney(t, "12-10 positions after entry delete", row.PositionsValue, "0")
	assertValMoney(t, "12-10 equity after entry delete", row.Equity, "2000")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "2000")
	assertNum(t, perf, "total_return", "0")
	assertNum(t, perf, "exposure", "0")
	ts = asMap(t, stats["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "0")
	positions = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 0 {
		t.Fatalf("positions after entry delete = %d, want 0", len(positions))
	}
	trades = asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/trades")["trades"], "trades")
	if len(trades) != 0 {
		t.Fatalf("trades after entry delete = %d, want 0", len(trades))
	}

	// Edit the historical cash flow 2000 -> 3000.
	cfs := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/cash-flows")["cash_flows"], "cash_flows")
	cfID := assertStringField(t, asMap(t, cfs[0], "cash flow"), "id")
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+cfID, map[string]any{"amount": 3000}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-02")
	assertValMoney(t, "12-02 external after cf edit", row.ExternalFlow, "3000")
	assertValMoney(t, "12-02 equity after cf edit", row.Equity, "3000")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "3000")
	assertNum(t, perf, "net_deposits", "3000")
	assertNum(t, perf, "total_return", "0")

	// Delete the cash flow: equity returns to zero across the series.
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+cfID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	assertDirtyFromNull(t, env.db, trackerID)
	row = analyticsDailyRow(t, env, trackerID, "2026-12-02")
	assertValMoney(t, "12-02 equity after cf delete", row.Equity, "0")
	stats = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/stats")
	perf = asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "0")
	assertNum(t, perf, "net_deposits", "0")
	assertNum(t, perf, "total_return", "0")
	assertNull(t, perf, "avg_fraction_invested")

	// Read endpoints still behave after the mutations.
	eq = analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/equity")
	if rows := asSlice(t, eq["rows"], "rows"); len(rows) != 14 {
		t.Fatalf("final equity rows = %d, want 14", len(rows))
	}
	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	entries := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+trackerID+"/entries?status=CLOSED&symbol=AAPL")["entries"], "entries")
	if len(entries) != 0 {
		t.Fatalf("filtered entries after delete = %d, want 0", len(entries))
	}
}

// --- PRD §12 item 6: aggregate live dashboard equals sum of trackers ---

func TestIntegrationAnalyticsOverviewAggregateRealTrackers(t *testing.T) {
	market := newValMkt("2026-12-18")
	market.closes["AAPL"] = mustDec(t, "100")
	market.closes["MSFT"] = mustDec(t, "100")
	env := openValEnv(t, market, tNow, nil, nil)
	ctx := context.Background()

	// Live tracker A: deposit 1000 on 12-02, buy 10 AAPL @ 100 on 12-10, close
	// 10 @ 110 on 12-15 (realized +100, TWR +10%).
	aID := env.createTracker("ov-a", core.ModeLive, tStarted, nil)
	analyticsDeposit(t, env.mysqlEnv, aID, "1000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	aEntry := analyticsEntry(t, env.mysqlEnv, aID, "AAPL", "LONG", 10, 100,
		time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC), 90, 110)
	analyticsExit(t, env.mysqlEnv, aID, 10, 110, tExit1, aEntry, "TP")
	assertDirtyFromNull(t, env.db, aID)

	// Live tracker B (starts later on 12-03): deposit 500 on 12-03, buy 3 MSFT
	// @ 100 on 12-11 and hold (one open lot; flat TWR).
	bStart := time.Date(2026, 12, 3, 14, 30, 0, 0, time.UTC)
	bID := env.createTracker("ov-b", core.ModeLive, bStart, nil)
	analyticsDeposit(t, env.mysqlEnv, bID, "500", time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC))
	analyticsEntry(t, env.mysqlEnv, bID, "MSFT", "LONG", 3, 100,
		time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC), nil, nil)
	assertDirtyFromNull(t, env.db, bID)

	// Archived live tracker C and backtest tracker D must not contribute to
	// the live overview.
	cID := env.createTracker("ov-c-archived", core.ModeLive, tStarted, nil)
	analyticsDeposit(t, env.mysqlEnv, cID, "9999", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	rec := env.do(http.MethodPatch, "/api/v1/trackers/"+cID, map[string]any{"archived": true}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)

	dEnded := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	dID := env.createTracker("ov-d-backtest", core.ModeBacktest, tStarted, &dEnded)
	analyticsDeposit(t, env.mysqlEnv, dID, "777", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	assertDirtyFromNull(t, env.db, dID)

	// Latest mark for the pooled open MSFT lot.
	if err := repositories.NewDailyCloseRepo(env.db).UpsertBatch(ctx, []models.DailyClose{{
		Symbol:    "MSFT",
		TradeDate: "2026-12-18",
		Close:     mustDec(t, "105"),
		FetchedAt: time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC),
	}}); err != nil {
		t.Fatalf("seed daily_closes: %v", err)
	}

	body := analyticsGetJSON(t, env.mysqlEnv, "/api/v1/overview?mode=live")
	assertString(t, body, "mode", "live")

	// Per-tracker equity endpoints for the sum comparison.
	eqA := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+aID+"/equity")["rows"], "rows")
	eqB := asSlice(t, analyticsGetJSON(t, env.mysqlEnv, "/api/v1/trackers/"+bID+"/equity")["rows"], "rows")

	// Combined equity series: union of dates (12-01..12-18, 14 trading days),
	// each column equal to the sum across included trackers (absent = 0).
	series := asSlice(t, body["equity_series"], "equity_series")
	if len(series) != 14 {
		t.Fatalf("overview equity_series len = %d, want 14", len(series))
	}
	combinedByDate := make(map[string]map[string]any, len(series))
	for _, raw := range series {
		row := asMap(t, raw, "series row")
		combinedByDate[assertStringField(t, row, "trade_date")] = row
	}
	aByDate := make(map[string]map[string]any)
	for _, raw := range eqA {
		row := asMap(t, raw, "A row")
		aByDate[assertStringField(t, row, "trade_date")] = row
	}
	bByDate := make(map[string]map[string]any)
	for _, raw := range eqB {
		row := asMap(t, raw, "B row")
		bByDate[assertStringField(t, row, "trade_date")] = row
	}
	for date, combined := range combinedByDate {
		sum := map[string]decimal.Decimal{
			"cash": mustDec(t, "0"), "positions_value": mustDec(t, "0"),
			"equity": mustDec(t, "0"), "external_flow": mustDec(t, "0"),
		}
		for _, row := range []map[string]any{aByDate[date], bByDate[date]} {
			if row == nil {
				continue
			}
			for key := range sum {
				raw, ok := row[key]
				if !ok {
					t.Fatalf("tracker row missing %s: %v", key, row)
				}
				n, ok := raw.(interface{ String() string })
				if !ok {
					t.Fatalf("tracker row %s = %#v, want number", key, raw)
				}
				sum[key] = sum[key].Add(mustDec(t, n.String()))
			}
		}
		for key, want := range sum {
			if got := mustDec(t, fieldString(t, combined, key)); !got.Equal(want) {
				t.Errorf("combined %s %s = %s, want sum %s", date, key, got, want)
			}
		}
	}
	// Spot-check combined values and flows on the key dates.
	c12_02 := combinedByDate["2026-12-02"]
	assertNum(t, c12_02, "equity", "1000")
	assertNum(t, c12_02, "external_flow", "1000")
	c12_03 := combinedByDate["2026-12-03"]
	assertNum(t, c12_03, "equity", "1500")
	assertNum(t, c12_03, "external_flow", "500")
	c12_15 := combinedByDate["2026-12-15"]
	assertNum(t, c12_15, "equity", "1600")
	assertNum(t, c12_15, "daily_return", "0.066666666667")
	assertNum(t, c12_15, "cumulative_twr", "0.066666666667")
	c12_18 := combinedByDate["2026-12-18"]
	assertNum(t, c12_18, "cash", "1300")           // A 1100 + B 200
	assertNum(t, c12_18, "positions_value", "300") // B 3 × 100
	assertNum(t, c12_18, "equity", "1600")

	// Combined performance is computed over the summed columns: TWR differs
	// from the sum of the per-tracker TWRs (0.1 + 0).
	perf := asMap(t, body["performance"], "performance")
	assertNum(t, perf, "starting_value", "0")
	assertNum(t, perf, "ending_value", "1600")
	assertNum(t, perf, "net_deposits", "1500")
	assertNum(t, perf, "trading_days", "14")
	assertNum(t, perf, "total_return", "0.066666666667")
	assertString(t, perf, "range_return_basis", "full_history")

	ts := asMap(t, body["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "1")
	assertNum(t, ts, "wins", "1")
	assertNum(t, ts, "net_realized_pnl", "100")
	assertNum(t, ts, "win_rate", "1")

	assertNum(t, body, "open_lots", "1")
	openPositions := asSlice(t, body["open_positions"], "open_positions")
	if len(openPositions) != 1 {
		t.Fatalf("open_positions len = %d, want 1", len(openPositions))
	}
	op := asMap(t, openPositions[0], "open position")
	assertString(t, op, "symbol", "MSFT")
	assertNum(t, op, "remaining_quantity", "3")
	assertNum(t, op, "mark", "105")
	assertString(t, op, "mark_date", "2026-12-18")
	assertNum(t, op, "unrealized_pnl", "15")

	// Per-tracker summary rows include name, mode, status, equity, TWR, open
	// lots, realized PnL, win rate, cash, and last update.
	trackers := asSlice(t, body["trackers"], "trackers")
	if len(trackers) != 2 {
		t.Fatalf("overview trackers len = %d, want 2 (archived/backtest excluded)", len(trackers))
	}
	otA := analyticsFindOverviewRow(t, trackers, aID)
	assertString(t, otA, "name", "Val ov-a")
	assertString(t, otA, "mode", "live")
	assertString(t, otA, "status", "active")
	assertBool(t, otA, "stale", false)
	assertString(t, otA, "last_valued_date", "2026-12-18")
	assertNum(t, otA, "equity", "1100")
	assertNum(t, otA, "cash", "1100")
	assertNum(t, otA, "twr", "0.1")
	assertNum(t, otA, "open_lots", "0")
	assertNum(t, otA, "realized_pnl", "100")
	assertNum(t, otA, "win_rate", "1")

	otB := analyticsFindOverviewRow(t, trackers, bID)
	assertString(t, otB, "name", "Val ov-b")
	assertString(t, otB, "mode", "live")
	assertString(t, otB, "status", "active")
	assertString(t, otB, "last_valued_date", "2026-12-18")
	assertNum(t, otB, "equity", "500")
	assertNum(t, otB, "cash", "200")
	assertNum(t, otB, "twr", "0")
	assertNum(t, otB, "open_lots", "1")
	assertNum(t, otB, "realized_pnl", "0")
	assertNull(t, otB, "win_rate")

	// Backtest overview includes the non-archived backtest tracker only.
	bt := analyticsGetJSON(t, env.mysqlEnv, "/api/v1/overview?mode=backtest")
	assertString(t, bt, "mode", "backtest")
	btTrackers := asSlice(t, bt["trackers"], "trackers")
	if len(btTrackers) != 1 || asMap(t, btTrackers[0], "tracker")["id"] != dID {
		t.Fatalf("backtest overview trackers = %v, want [%s]", bt["trackers"], dID)
	}
	btPerf := asMap(t, bt["performance"], "performance")
	assertNum(t, btPerf, "ending_value", "777")
	assertNum(t, btPerf, "net_deposits", "777")
	btSeries := asSlice(t, bt["equity_series"], "equity_series")
	if len(btSeries) != 8 {
		t.Fatalf("backtest equity_series len = %d, want 8 (12-01..12-10)", len(btSeries))
	}
	assertString(t, asMap(t, btSeries[len(btSeries)-1], "last"), "trade_date", "2026-12-10")

	// Range filter on the live overview: from 12-16 excludes the first
	// selected day's return and trims the series.
	ranged := analyticsGetJSON(t, env.mysqlEnv, "/api/v1/overview?mode=live&from=2026-12-16&to=2026-12-18")
	rPerf := asMap(t, ranged["performance"], "performance")
	assertString(t, rPerf, "range_return_basis", "excludes_first_day_return")
	assertNum(t, rPerf, "total_return", "0")
	assertNum(t, rPerf, "trading_days", "3")
	rSeries := asSlice(t, ranged["equity_series"], "equity_series")
	if len(rSeries) != 3 {
		t.Fatalf("range equity_series len = %d, want 3", len(rSeries))
	}
	r0 := asMap(t, rSeries[0], "range row 0")
	assertString(t, r0, "trade_date", "2026-12-16")
	assertNum(t, r0, "cumulative_twr", "0")
	assertNum(t, r0, "drawdown", "0")
}

// --- PRD §12 item 7: live tracker backfills missing daily closes after downtime ---

type backfillBarCall struct {
	from, to core.Date
	symbols  []string
}

type backfillPriceSource struct {
	mu         sync.Mutex
	barCalls   []backfillBarCall
	sessCalls  int
	closeAfter func(symbol string, date core.Date) decimal.Decimal
}

func backfillSession(date core.Date) clients.Session {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.UTC
	}
	t, err := time.ParseInLocation(core.DateLayout, string(date), loc)
	if err != nil {
		return clients.Session{Date: date, Status: "holiday"}
	}
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return clients.Session{Date: date, Status: "weekend"}
	}
	closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 16, 0, 0, 0, loc).UTC()
	return clients.Session{Date: date, Status: "regular", IsTradingDay: true, SessionCloseUTC: &closeUTC}
}

func (p *backfillPriceSource) Session(_ context.Context, date time.Time) (clients.Session, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessCalls++
	return backfillSession(core.Date(date.Format(core.DateLayout))), nil
}

func (p *backfillPriceSource) DailyBars(_ context.Context, symbols []string, from, to time.Time) (map[string][]clients.Bar, map[string]error, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fromDate := core.Date(from.Format(core.DateLayout))
	toDate := core.Date(to.Format(core.DateLayout))
	p.barCalls = append(p.barCalls, backfillBarCall{from: fromDate, to: toDate, symbols: append([]string(nil), symbols...)})
	out := make(map[string][]clients.Bar, len(symbols))
	for _, sym := range symbols {
		out[sym] = []clients.Bar{}
		for d := fromDate; d <= toDate; {
			if backfillSession(d).IsTradingDay {
				closePrice := decimal.NewFromInt(100)
				if p.closeAfter != nil {
					closePrice = p.closeAfter(sym, d)
				}
				out[sym] = append(out[sym], clients.Bar{TradeDate: d, Close: closePrice})
			}
			t, err := time.Parse(core.DateLayout, string(d))
			if err != nil {
				break
			}
			d = core.Date(t.AddDate(0, 0, 1).Format(core.DateLayout))
		}
	}
	return out, map[string]error{}, nil
}

func (p *backfillPriceSource) calls() []backfillBarCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]backfillBarCall(nil), p.barCalls...)
}

func (p *backfillPriceSource) resetCalls() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.barCalls = nil
}

func TestIntegrationAnalyticsLiveBackfillsMissingDailyCloses(t *testing.T) {
	settings, db := openMySQLTestDB(t)
	ctx := context.Background()

	// Clock starts after the 2026-12-10 session close and later advances past
	// the 2026-12-18 session (Saturday 2026-12-19), simulating downtime.
	var curNow = time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	now := func() time.Time { return curNow }

	source := &backfillPriceSource{
		closeAfter: func(_ string, d core.Date) decimal.Decimal {
			if d > "2026-12-10" {
				return decimal.NewFromInt(110)
			}
			return decimal.NewFromInt(100)
		},
	}
	store := services.NewStore(db)
	valSvc, cached := services.NewCachedValuationService(db, source, services.ValuationServiceConfig{
		Now:    now,
		Logger: discardLogger(),
	})
	ledger := services.NewLedgerService(store, services.Config{
		Now:      now,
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
	env := &mysqlEnv{
		t:        t,
		settings: settings,
		db:       db,
		store:    store,
		ledger:   ledger,
		server:   server,
		client:   server.Client(),
	}

	started := time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)
	rec := env.do(http.MethodPut, "/api/v1/trackers/bf-downtime", map[string]any{
		"mode":       "live",
		"name":       "Backfill Downtime",
		"started_at": fmtTime(started),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	trackerID := assertStringField(t, decodeObject(t, rec), "id")
	assertDirtyFromNull(t, env.db, trackerID)

	analyticsDeposit(t, env, trackerID, "1000", time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC))
	analyticsEntry(t, env, trackerID, "AAPL", "LONG", 10, 100,
		time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC), nil, nil)
	assertDirtyFromNull(t, env.db, trackerID)

	// Initial valuation through 2026-12-10 populated daily_closes through that
	// date (including lookback dates) and tracker_daily 12-01..12-10.
	dailyCloses := repositories.NewDailyCloseRepo(env.db)
	cachedRows, err := dailyCloses.GetRange(ctx, []string{"AAPL"}, "2026-11-01", "2027-01-15")
	if err != nil {
		t.Fatalf("load daily_closes: %v", err)
	}
	if len(cachedRows) == 0 {
		t.Fatal("expected initial daily_closes rows through the first horizon")
	}
	maxClose := core.Date("")
	for _, r := range cachedRows {
		if r.TradeDate > maxClose {
			maxClose = r.TradeDate
		}
	}
	if maxClose != "2026-12-10" {
		t.Fatalf("initial latest daily_closes date = %s, want 2026-12-10", maxClose)
	}

	rows, err := repositories.NewDailyRepo(env.db).List(ctx, trackerID, nil, nil)
	if err != nil {
		t.Fatalf("list tracker_daily: %v", err)
	}
	if got := valRowDateStrings(rows); len(got) != 8 || got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-10" {
		t.Fatalf("initial tracker_daily rows = %v, want 2026-12-01..2026-12-10", got)
	}
	assertValMoney(t, "12-10 positions", valDailyRowAt(t, rows, "2026-12-10").PositionsValue, "1000")

	// Writes after the initial valuation use only cached closes: no new
	// upstream bar fetch for the already-cached dates.
	source.resetCalls()

	// Downtime: clock advances to Saturday 2026-12-19, so the live horizon is
	// 2026-12-18 and closes for 12-11..12-18 are missing from the cache.
	curNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// Before backfill the detail reports stale with last_valued_date 12-10.
	detail := analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID)
	assertString(t, detail, "last_valued_date", "2026-12-10")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "stale", true)

	// Startup backfill recomputes the behind-horizon tracker, fetching only
	// the missing close dates from the upstream source.
	fresh := services.NewValuationService(services.NewSQLValuationStore(env.db), services.ValuationServiceConfig{
		Market: cached,
		Now:    now,
		Logger: discardLogger(),
	})
	if err := fresh.Backfill(ctx); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	assertDirtyFromNull(t, env.db, trackerID)

	barCalls := source.calls()
	if len(barCalls) != 1 {
		t.Fatalf("upstream DailyBars calls after downtime = %d, want 1 (missing range only): %+v", len(barCalls), barCalls)
	}
	call := barCalls[0]
	if call.from != "2026-12-11" || call.to != "2026-12-18" {
		t.Errorf("backfill bar range = %s..%s, want 2026-12-11..2026-12-18", call.from, call.to)
	}
	if len(call.symbols) != 1 || call.symbols[0] != "AAPL" {
		t.Errorf("backfill symbols = %v, want [AAPL]", call.symbols)
	}

	// daily_closes now has the missing dates with the new closes; earlier
	// cached rows are untouched.
	seeded, err := dailyCloses.GetRange(ctx, []string{"AAPL"}, "2026-12-11", "2026-12-18")
	if err != nil {
		t.Fatalf("load backfilled daily_closes: %v", err)
	}
	if len(seeded) != 6 {
		t.Fatalf("backfilled daily_closes rows = %d, want 6 trading days (12-11..12-18)", len(seeded))
	}
	for _, r := range seeded {
		if !r.Close.Equal(mustDec(t, "110")) {
			t.Errorf("backfilled close %s = %s, want 110", r.TradeDate, r.Close)
		}
	}
	oldRow, err := repositories.NewDailyCloseRepo(env.db).GetRange(ctx, []string{"AAPL"}, "2026-12-10", "2026-12-10")
	if err != nil || len(oldRow) != 1 || !oldRow[0].Close.Equal(mustDec(t, "100")) {
		t.Fatalf("cached 12-10 close changed: %+v, %v", oldRow, err)
	}

	// tracker_daily was extended through 12-18 using the backfilled marks.
	rows, err = repositories.NewDailyRepo(env.db).List(ctx, trackerID, nil, nil)
	if err != nil {
		t.Fatalf("list tracker_daily after backfill: %v", err)
	}
	if got := valRowDateStrings(rows); len(got) != 14 || got[0] != "2026-12-01" || got[len(got)-1] != "2026-12-18" {
		t.Fatalf("backfilled tracker_daily rows = %v, want 2026-12-01..2026-12-18", got)
	}
	dec10 := valDailyRowAt(t, rows, "2026-12-10")
	assertValMoney(t, "12-10 positions", dec10.PositionsValue, "1000")
	assertValMoney(t, "12-10 equity", dec10.Equity, "1000")
	dec11 := valDailyRowAt(t, rows, "2026-12-11")
	assertValMoney(t, "12-11 positions (backfilled mark 110)", dec11.PositionsValue, "1100")
	assertValMoney(t, "12-11 equity", dec11.Equity, "1100")
	assertValMoney(t, "12-11 daily return", dec11.DailyReturn, "0.1")
	dec18 := valDailyRowAt(t, rows, "2026-12-18")
	assertValMoney(t, "12-18 equity", dec18.Equity, "1100")

	// Read endpoints reflect the backfilled rows and marks.
	detail = analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID)
	assertString(t, detail, "last_valued_date", "2026-12-18")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "stale", false)

	eq := analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID+"/equity")
	eqRows := asSlice(t, eq["rows"], "rows")
	if len(eqRows) != 14 {
		t.Fatalf("equity rows = %d, want 14", len(eqRows))
	}
	lastEq := asMap(t, eqRows[len(eqRows)-1], "last equity row")
	assertString(t, lastEq, "trade_date", "2026-12-18")
	assertNum(t, lastEq, "equity", "1100")
	assertNum(t, lastEq, "cumulative_twr", "0.1")
	assertNum(t, lastEq, "drawdown", "0")

	stats := analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID+"/stats")
	perf := asMap(t, stats["performance"], "performance")
	assertNum(t, perf, "ending_value", "1100")
	assertNum(t, perf, "net_deposits", "1000")
	assertNum(t, perf, "trading_days", "14")
	assertNum(t, perf, "total_return", "0.1")
	// Entry effective 12-02 -> 13 of 14 trading days have an open lot.
	assertNum(t, perf, "exposure", "0.928571428571")

	positions := asSlice(t, analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID+"/positions")["positions"], "positions")
	if len(positions) != 1 {
		t.Fatalf("positions len = %d, want 1", len(positions))
	}
	pos := asMap(t, positions[0], "position")
	assertNum(t, pos, "mark", "110")
	assertString(t, pos, "mark_date", "2026-12-18")
	assertNum(t, pos, "unrealized_pnl", "100")

	trades := analyticsGetJSON(t, env, "/api/v1/trackers/"+trackerID+"/trades")
	if tradeList := asSlice(t, trades["trades"], "trades"); len(tradeList) != 1 {
		t.Fatalf("trades len = %d, want 1", len(tradeList))
	}

	// A second Backfill is a no-op and fetches nothing further.
	source.resetCalls()
	if err := fresh.Backfill(ctx); err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if got := source.calls(); len(got) != 0 {
		t.Fatalf("second Backfill fetched bars: %+v", got)
	}
}
