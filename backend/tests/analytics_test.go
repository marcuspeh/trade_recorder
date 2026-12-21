package tests

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func findPositionBySymbol(t *testing.T, list []any, symbol string) map[string]any {
	t.Helper()
	for _, raw := range list {
		m := asMap(t, raw, "position")
		if m["symbol"] == symbol {
			return m
		}
	}
	t.Fatalf("position %s not found in %v", symbol, list)
	return nil
}

func findTradeByEntryID(t *testing.T, list []any, entryID string) map[string]any {
	t.Helper()
	for _, raw := range list {
		m := asMap(t, raw, "trade")
		if m["entry_id"] == entryID {
			return m
		}
	}
	t.Fatalf("trade for entry %s not found in %v", entryID, list)
	return nil
}

func findOverviewTracker(t *testing.T, list []any, id string) map[string]any {
	t.Helper()
	for _, raw := range list {
		m := asMap(t, raw, "overview tracker")
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("overview tracker %s not found in %v", id, list)
	return nil
}

func analyticsJSONGet(t *testing.T, env *testEnv, path string) map[string]any {
	t.Helper()
	rec := env.do(http.MethodGet, path, nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	return decodeObject(t, rec)
}

func TestAnalyticsPositionsEndpoint(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("positions-live")

	asOf := time.Date(2026, 12, 18, 21, 30, 0, 0, time.UTC)
	env.marks.Set("AAPL", core.Mark{Price: mustDec(t, "105"), Date: "2026-12-18", AsOf: &asOf})

	// AAPL: partially closed lot with levels; MSFT: open lot without levels or mark.
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "AAPL", "side": "LONG", "quantity": 10, "price": 100,
		"executed_at": fmtTime(tEntryTime), "commission": 1.5,
		"stop_loss": 90, "take_profit": 120, "notes": "lot note", "tags": []string{"x"},
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	aaplEntryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity": 4, "price": 105, "executed_at": fmtTime(tExit1),
		"entry_id": aaplEntryID, "reason": "MANUAL",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "MSFT", "side": "LONG", "quantity": 5, "price": 200,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/positions", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	positions := asSlice(t, decodeObject(t, rec)["positions"], "positions")
	if len(positions) != 2 {
		t.Fatalf("positions len = %d, want 2: %s", len(positions), rec.Body.String())
	}
	// Sorted by symbol: AAPL then MSFT.
	aapl := asMap(t, positions[0], "positions[0]")
	assertString(t, aapl, "entry_id", aaplEntryID)
	assertString(t, aapl, "symbol", "AAPL")
	assertString(t, aapl, "side", "LONG")
	assertString(t, aapl, "status", "PARTIALLY_CLOSED")
	assertNum(t, aapl, "quantity", "10")
	assertNum(t, aapl, "remaining_quantity", "6")
	assertNum(t, aapl, "entry_price", "100")
	assertString(t, aapl, "entry_time", fmtTime(tEntryTime))
	assertNum(t, aapl, "commission", "1.5")
	assertNum(t, aapl, "initial_sl", "90")
	assertNum(t, aapl, "initial_tp", "120")
	assertNum(t, aapl, "current_sl", "90")
	assertNum(t, aapl, "current_tp", "120")
	assertString(t, aapl, "source", "manual")
	assertString(t, aapl, "notes", "lot note")
	if tags := asSlice(t, aapl["tags"], "tags"); len(tags) != 1 || tags[0] != "x" {
		t.Fatalf("tags = %v, want [x]", aapl["tags"])
	}
	assertNum(t, aapl, "mark", "105")
	assertString(t, aapl, "mark_date", "2026-12-18")
	assertString(t, aapl, "mark_as_of", fmtTime(asOf))
	// (105-100)*6 = 30; R = 5/10 = 0.5; planned 20/10 = 2; current |120-105|/|105-90| = 1.
	assertNum(t, aapl, "unrealized_pnl", "30")
	assertNum(t, aapl, "unrealized_r", "0.5")
	assertNum(t, aapl, "planned_rr", "2")
	assertNum(t, aapl, "current_rr", "1")
	assertNum(t, aapl, "distance_to_sl", "15")
	assertNum(t, aapl, "distance_to_sl_pct", "14.285714285714")
	assertNum(t, aapl, "distance_to_tp", "15")
	assertNum(t, aapl, "distance_to_tp_pct", "14.285714285714")
	if ws, ok := aapl["warnings"].([]any); !ok || len(ws) != 0 {
		t.Fatalf("AAPL warnings = %#v, want []", aapl["warnings"])
	}

	msft := asMap(t, positions[1], "positions[1]")
	assertString(t, msft, "symbol", "MSFT")
	assertString(t, msft, "status", "OPEN")
	assertNull(t, msft, "mark")
	assertNull(t, msft, "mark_date")
	assertNull(t, msft, "mark_as_of")
	assertNull(t, msft, "unrealized_pnl")
	assertNull(t, msft, "unrealized_r")
	assertNull(t, msft, "planned_rr")
	assertNull(t, msft, "current_rr")
	assertNull(t, msft, "distance_to_sl")
	assertNull(t, msft, "distance_to_sl_pct")
	assertNull(t, msft, "distance_to_tp")
	assertNull(t, msft, "distance_to_tp_pct")
	warnings := asSlice(t, msft["warnings"], "warnings")
	foundMissingMark := false
	for _, w := range warnings {
		if w == "MISSING_MARK" {
			foundMissingMark = true
		}
	}
	if !foundMissingMark {
		t.Fatalf("MSFT warnings = %v, want MISSING_MARK", warnings)
	}

	// Unknown tracker -> 404; tracker with no lots -> empty array not null.
	rec = env.do(http.MethodGet, "/api/v1/trackers/missing/positions", nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")

	emptyID := env.createTracker("positions-empty")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+emptyID+"/positions", nil)
	assertStatus(t, rec, http.StatusOK)
	if list, ok := decodeObject(t, rec)["positions"].([]any); !ok || len(list) != 0 {
		t.Fatalf("empty positions = %#v, want []", decodeObject(t, rec)["positions"])
	}
}

func TestAnalyticsTradesEndpointAndFilters(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("trades-live")

	// Closed trade: entry 10 @ 100, SL 90 / TP 120, PATCH SL -> 95, exits
	// 4 @ 105 (MANUAL, comm 1) and 6 @ 120 (TP, comm 2).
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "AAPL", "side": "LONG", "quantity": 10, "price": 100,
		"executed_at": fmtTime(tEntryTime), "stop_loss": 90, "take_profit": 120,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	closedID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+closedID, map[string]any{"stop_loss": 95}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity": 4, "price": 105, "executed_at": fmtTime(tExit1),
		"commission": 1, "entry_id": closedID, "reason": "MANUAL",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity": 6, "price": 120, "executed_at": fmtTime(tExit2),
		"commission": 2, "entry_id": closedID, "reason": "TP",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	// Open trade: MSFT short entered 2026-12-11.
	msftAt := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "MSFT", "side": "SHORT", "quantity": 5, "price": 200,
		"executed_at": fmtTime(msftAt),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	openID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/trades", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	trades := asSlice(t, decodeObject(t, rec)["trades"], "trades")
	if len(trades) != 2 {
		t.Fatalf("trades len = %d, want 2: %s", len(trades), rec.Body.String())
	}
	// Ordered entry_time DESC: MSFT (12-11) before AAPL (12-10).
	assertString(t, asMap(t, trades[0], "trades[0]"), "entry_id", openID)
	assertString(t, asMap(t, trades[1], "trades[1]"), "entry_id", closedID)

	closed := findTradeByEntryID(t, trades, closedID)
	assertString(t, closed, "symbol", "AAPL")
	assertString(t, closed, "side", "LONG")
	assertString(t, closed, "status", "CLOSED")
	assertString(t, closed, "kind", "closed")
	assertNum(t, closed, "quantity", "10")
	assertNum(t, closed, "remaining_quantity", "0")
	assertNum(t, closed, "entry_price", "100")
	assertString(t, closed, "entry_time", fmtTime(tEntryTime))
	assertNum(t, closed, "entry_commission", "0")
	assertNum(t, closed, "exit_commission", "3")
	assertNum(t, closed, "total_commission", "3")
	assertNum(t, closed, "initial_sl", "90")
	assertNum(t, closed, "initial_tp", "120")
	assertNum(t, closed, "current_sl", "95")
	assertNum(t, closed, "current_tp", "120")
	assertString(t, closed, "source", "manual")
	assertNull(t, closed, "notes")
	if tags, ok := closed["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("closed tags = %#v, want []", closed["tags"])
	}
	exits := asSlice(t, closed["exits"], "exits")
	if len(exits) != 2 {
		t.Fatalf("closed exits = %d, want 2", len(exits))
	}
	ex0 := asMap(t, exits[0], "exits[0]")
	assertString(t, ex0, "reason", "MANUAL")
	assertNum(t, ex0, "realized_pnl", "19") // 4*(105-100) - 1
	ex1 := asMap(t, exits[1], "exits[1]")
	assertString(t, ex1, "reason", "TP")
	assertNum(t, ex1, "realized_pnl", "118") // 6*(120-100) - 2
	hist := asSlice(t, closed["history"], "history")
	if len(hist) != 1 {
		t.Fatalf("closed history = %d, want 1", len(hist))
	}
	h0 := asMap(t, hist[0], "history[0]")
	assertString(t, h0, "field", "SL")
	assertNum(t, h0, "old_price", "90")
	assertNum(t, h0, "new_price", "95")
	assertString(t, h0, "source", "user")
	assertNum(t, closed, "realized_pnl", "137") // 19 + 118
	assertNum(t, closed, "realized_r", "1.37")  // 137 / (10 * 10)
	assertNum(t, closed, "planned_rr", "2")     // 20 / 10
	assertString(t, closed, "close_time", fmtTime(tExit2))
	assertString(t, closed, "close_date", "2026-12-16")
	// 2026-12-16 16:00 UTC - 2026-12-10 15:30 UTC = 6d 30m = 520200s.
	assertNum(t, closed, "holding_duration_seconds", "520200")

	open := findTradeByEntryID(t, trades, openID)
	assertString(t, open, "symbol", "MSFT")
	assertString(t, open, "side", "SHORT")
	assertString(t, open, "status", "OPEN")
	assertString(t, open, "kind", "open")
	assertNum(t, open, "realized_pnl", "0")
	assertNull(t, open, "realized_r")
	assertNull(t, open, "planned_rr")
	assertNull(t, open, "close_time")
	assertNull(t, open, "close_date")
	assertNull(t, open, "holding_duration_seconds")
	if ex, ok := open["exits"].([]any); !ok || len(ex) != 0 {
		t.Fatalf("open exits = %#v, want []", open["exits"])
	}
	if hs, ok := open["history"].([]any); !ok || len(hs) != 0 {
		t.Fatalf("open history = %#v, want []", open["history"])
	}

	// Filters.
	tradeIDs := func(query string) []string {
		rec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/trades"+query, nil)
		assertStatus(t, rec, http.StatusOK)
		list := asSlice(t, decodeObject(t, rec)["trades"], "trades")
		out := make([]string, 0, len(list))
		for _, raw := range list {
			out = append(out, assertStringField(t, asMap(t, raw, "trade"), "entry_id"))
		}
		return out
	}
	assertIDs := func(name string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: ids = %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: ids = %v, want %v", name, got, want)
			}
		}
	}
	assertIDs("symbol=aapl", tradeIDs("?symbol=aapl"), []string{closedID})
	assertIDs("side=SHORT", tradeIDs("?side=SHORT"), []string{openID})
	assertIDs("status=closed", tradeIDs("?status=closed"), []string{closedID})
	assertIDs("status=OPEN", tradeIDs("?status=OPEN"), []string{openID})
	assertIDs("status=closed,open", tradeIDs("?status=closed,open"), []string{openID, closedID})
	assertIDs("status=PARTIALLY_CLOSED", tradeIDs("?status=PARTIALLY_CLOSED"), []string{})
	assertIDs("reason=TP", tradeIDs("?reason=TP"), []string{closedID})
	assertIDs("reason=SL", tradeIDs("?reason=SL"), []string{})
	assertIDs("closed date filter", tradeIDs("?from=2026-12-16&to=2026-12-16"), []string{closedID})
	assertIDs("open entry date filter", tradeIDs("?from=2026-12-11&to=2026-12-11"), []string{openID})
	assertIDs("rfc3339 date filter", tradeIDs("?from=2026-12-16T15:00:00Z&to=2026-12-16T15:00:00Z"), []string{closedID})

	// Invalid parameters -> 400 validation_error with the offending field.
	for _, tc := range []struct {
		query string
		field string
	}{
		{"?side=up", "side"},
		{"?reason=trail", "reason"},
		{"?status=done", "status"},
		{"?from=nope", "from"},
		{"?to=2026-13-01", "to"},
		{"?from=2026-12-17&to=2026-12-16", "to"},
	} {
		rec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/trades"+tc.query, nil)
		requireValidationError(t, rec, tc.field)
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/missing/trades", nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
}

func TestAnalyticsEquityEndpoint(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("equity-live")
	env.daily.Set(trackerID,
		// Unsorted on purpose; service sorts ascending.
		core.DailyRow{TradeDate: "2026-12-17", Cash: mustDec(t, "0"), PositionsValue: mustDec(t, "990"), Equity: mustDec(t, "990"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "-0.1")},
		core.DailyRow{TradeDate: "2026-12-14", Cash: mustDec(t, "0"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "0"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0"), Flags: []string{"MISSING_MARK:AAPL"}},
		core.DailyRow{TradeDate: "2026-12-16", Cash: mustDec(t, "0"), PositionsValue: mustDec(t, "1100"), Equity: mustDec(t, "1100"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.1")},
		core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "1000"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "1000"), ExternalFlow: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
	)

	rec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	body := decodeObject(t, rec)
	assertString(t, body, "range_return_basis", "full_history")
	rows := asSlice(t, body["rows"], "rows")
	if len(rows) != 4 {
		t.Fatalf("rows len = %d, want 4: %s", len(rows), rec.Body.String())
	}
	r0 := asMap(t, rows[0], "rows[0]")
	assertString(t, r0, "trade_date", "2026-12-14")
	assertNum(t, r0, "cash", "0")
	assertNum(t, r0, "positions_value", "0")
	assertNum(t, r0, "equity", "0")
	assertNum(t, r0, "external_flow", "0")
	assertNum(t, r0, "daily_return", "0")
	assertNum(t, r0, "cumulative_twr", "0")
	assertNum(t, r0, "drawdown", "0")
	if flags := asSlice(t, r0["flags"], "flags"); len(flags) != 1 || flags[0] != "MISSING_MARK:AAPL" {
		t.Fatalf("rows[0] flags = %v, want [MISSING_MARK:AAPL]", r0["flags"])
	}
	r1 := asMap(t, rows[1], "rows[1]")
	assertString(t, r1, "trade_date", "2026-12-15")
	assertNum(t, r1, "external_flow", "1000")
	if flags, ok := r1["flags"].([]any); !ok || len(flags) != 0 {
		t.Fatalf("rows[1] flags = %#v, want []", r1["flags"])
	}
	r2 := asMap(t, rows[2], "rows[2]")
	assertString(t, r2, "trade_date", "2026-12-16")
	assertNum(t, r2, "daily_return", "0.1")
	assertNum(t, r2, "cumulative_twr", "0.1")
	assertNum(t, r2, "drawdown", "0")
	r3 := asMap(t, rows[3], "rows[3]")
	assertString(t, r3, "trade_date", "2026-12-17")
	assertNum(t, r3, "daily_return", "-0.1")
	assertNum(t, r3, "cumulative_twr", "-0.01") // 1.1 * 0.9 - 1
	assertNum(t, r3, "drawdown", "-0.1")        // 0.99 / 1.1 - 1

	// Range from the middle: derived TWR/drawdown start from the range start
	// and exclude the first selected day's return from the chain.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity?from=2026-12-16&to=2026-12-17", nil)
	assertStatus(t, rec, http.StatusOK)
	body = decodeObject(t, rec)
	assertString(t, body, "range_return_basis", "excludes_first_day_return")
	rows = asSlice(t, body["rows"], "rows")
	if len(rows) != 2 {
		t.Fatalf("range rows len = %d, want 2", len(rows))
	}
	first := asMap(t, rows[0], "rows[0]")
	assertString(t, first, "trade_date", "2026-12-16")
	assertNum(t, first, "daily_return", "0.1") // stored value preserved
	assertNum(t, first, "cumulative_twr", "0")
	assertNum(t, first, "drawdown", "0")
	second := asMap(t, rows[1], "rows[1]")
	assertNum(t, second, "cumulative_twr", "-0.1")
	assertNum(t, second, "drawdown", "-0.1")

	// Single-day range starts at zero.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity?from=2026-12-17&to=2026-12-17", nil)
	assertStatus(t, rec, http.StatusOK)
	single := asSlice(t, decodeObject(t, rec)["rows"], "rows")
	if len(single) != 1 {
		t.Fatalf("single-day rows = %d, want 1", len(single))
	}
	one := asMap(t, single[0], "row")
	assertNum(t, one, "cumulative_twr", "0")
	assertNum(t, one, "drawdown", "0")

	// Validation and 404.
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity?from=bad", nil), "from")
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity?to=bad", nil), "to")
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/equity?from=2026-12-18&to=2026-12-17", nil), "to")
	requireErrorEnvelope(t, env.do(http.MethodGet, "/api/v1/trackers/missing/equity", nil), http.StatusNotFound, "not_found")

	// Tracker without daily rows returns an empty, non-null series.
	emptyID := env.createTracker("equity-empty")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+emptyID+"/equity", nil)
	assertStatus(t, rec, http.StatusOK)
	emptyBody := decodeObject(t, rec)
	assertString(t, emptyBody, "range_return_basis", "full_history")
	if rows, ok := emptyBody["rows"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty equity rows = %#v, want []", emptyBody["rows"])
	}
}

func TestAnalyticsStatsEndpoint(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("stats-live")
	env.daily.Set(trackerID,
		core.DailyRow{TradeDate: "2026-12-14", Cash: mustDec(t, "0"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "0"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "0"), PositionsValue: mustDec(t, "1000"), Equity: mustDec(t, "1000"), ExternalFlow: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-16", Cash: mustDec(t, "550"), PositionsValue: mustDec(t, "550"), Equity: mustDec(t, "1100"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.1")},
		core.DailyRow{TradeDate: "2026-12-17", Cash: mustDec(t, "990"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "990"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "-0.1")},
	)
	entryAt := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	exitAt := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	// Closed winning trade: 10 AAPL @ 100 -> 10 @ 110, SL 90 / TP 120.
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "AAPL", "side": "LONG", "quantity": 10, "price": 100,
		"executed_at": fmtTime(entryAt), "stop_loss": 90, "take_profit": 120,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity": 10, "price": 110, "executed_at": fmtTime(exitAt),
		"entry_id": entryID, "reason": "TP",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	// The AAPL lot closes on 12-16; the MSFT lot entered 12-16 keeps a lot
	// open on 12-16 and 12-17.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "MSFT", "side": "LONG", "quantity": 5, "price": 110,
		"executed_at": fmtTime(exitAt),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	body := decodeObject(t, rec)
	perf := asMap(t, body["performance"], "performance")
	// Open-lot days: 12-15 (AAPL), 12-16 (MSFT; AAPL closed on 12-16), 12-17
	// (MSFT) -> 3/4.
	assertNum(t, perf, "starting_value", "0")
	assertNum(t, perf, "ending_value", "990")
	assertNum(t, perf, "net_deposits", "1000")
	assertNum(t, perf, "trading_days", "4")
	assertNum(t, perf, "total_return", "-0.01")
	assertString(t, perf, "range_return_basis", "full_history")
	assertNull(t, perf, "cagr") // starting value is 0
	assertNotNilNum(t, perf, "volatility")
	assertNotNilNum(t, perf, "sharpe")
	assertNotNilNum(t, perf, "sortino")
	assertNum(t, perf, "max_drawdown", "0.1")
	assertString(t, perf, "max_drawdown_peak_date", "2026-12-16")
	assertString(t, perf, "max_drawdown_trough_date", "2026-12-17")
	monthly := asSlice(t, perf["monthly_returns"], "monthly_returns")
	if len(monthly) != 1 {
		t.Fatalf("monthly returns = %d, want 1", len(monthly))
	}
	m0 := asMap(t, monthly[0], "monthly[0]")
	assertString(t, m0, "month", "2026-12")
	assertNum(t, m0, "return", "-0.01")
	assertNum(t, perf, "exposure", "0.75")
	// Mean positions_value/equity over days with equity > 0: (1 + 0.5 + 0) / 3.
	assertNum(t, perf, "avg_fraction_invested", "0.5")

	ts := asMap(t, body["trade_stats"], "trade_stats")
	assertNum(t, ts, "total_trades", "1")
	assertNum(t, ts, "wins", "1")
	assertNum(t, ts, "losses", "0")
	assertNum(t, ts, "scratches", "0")
	assertNum(t, ts, "win_rate", "1")
	assertNum(t, ts, "gross_profit", "100")
	assertNum(t, ts, "gross_loss", "0")
	assertNum(t, ts, "net_realized_pnl", "100")
	assertNull(t, ts, "profit_factor")
	assertNum(t, ts, "average_win", "100")
	assertNull(t, ts, "average_loss")
	assertNull(t, ts, "payoff_ratio")
	assertNum(t, ts, "expectancy", "100")
	assertNum(t, ts, "expectancy_r", "1")
	assertNum(t, ts, "average_realized_r", "1")
	assertNum(t, ts, "average_planned_rr", "2")
	rDist := asMap(t, ts["r_distribution"], "r_distribution")
	for key, want := range map[string]string{
		"below_neg_2": "0", "neg_2_to_neg_1": "0", "neg_1_to_0": "0",
		"zero_to_1": "0", "one_to_2": "1", "two_to_3": "0", "three_and_up": "0",
	} {
		assertNum(t, rDist, key, want)
	}
	assertNum(t, ts, "max_consecutive_wins", "1")
	assertNum(t, ts, "max_consecutive_losses", "0")
	assertNum(t, ts, "average_holding_duration_seconds", "86400")
	long := asMap(t, ts["long"], "long")
	assertNum(t, long, "count", "1")
	assertNum(t, long, "win_rate", "1")
	assertNum(t, long, "net_pnl", "100")
	short := asMap(t, ts["short"], "short")
	assertNum(t, short, "count", "0")
	assertNull(t, short, "win_rate")
	assertNum(t, short, "net_pnl", "0")
	reasons := asMap(t, ts["exit_reasons"], "exit_reasons")
	tp := asMap(t, reasons["TP"], "TP")
	assertNum(t, tp, "count", "1")
	assertNum(t, tp, "net_pnl", "100")
	for _, key := range []string{"SL", "MANUAL", "UNKNOWN"} {
		rm := asMap(t, reasons[key], key)
		assertNum(t, rm, "count", "0")
		assertNum(t, rm, "net_pnl", "0")
	}

	// Range stats: 12-16..12-17 excludes the first selected day's return.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats?from=2026-12-16&to=2026-12-17", nil)
	assertStatus(t, rec, http.StatusOK)
	ranged := decodeObject(t, rec)
	rperf := asMap(t, ranged["performance"], "performance")
	assertString(t, rperf, "range_return_basis", "excludes_first_day_return")
	assertNum(t, rperf, "trading_days", "2")
	assertNum(t, rperf, "starting_value", "1100")
	assertNum(t, rperf, "ending_value", "990")
	assertNum(t, rperf, "net_deposits", "0")
	assertNum(t, rperf, "total_return", "-0.1")
	assertNum(t, rperf, "exposure", "1")
	assertNum(t, rperf, "avg_fraction_invested", "0.25") // (0.5 + 0) / 2
	rts := asMap(t, ranged["trade_stats"], "trade_stats")
	assertNum(t, rts, "total_trades", "1")

	// No rows: nullable metrics are null, arrays/objects still present.
	emptyID := env.createTracker("stats-empty")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+emptyID+"/stats", nil)
	assertStatus(t, rec, http.StatusOK)
	empty := decodeObject(t, rec)
	eperf := asMap(t, empty["performance"], "performance")
	assertNull(t, eperf, "starting_value")
	assertNull(t, eperf, "ending_value")
	assertNum(t, eperf, "net_deposits", "0")
	assertNum(t, eperf, "trading_days", "0")
	assertNull(t, eperf, "total_return")
	assertString(t, eperf, "range_return_basis", "full_history")
	assertNull(t, eperf, "cagr")
	assertNull(t, eperf, "volatility")
	assertNull(t, eperf, "sharpe")
	assertNull(t, eperf, "sortino")
	assertNum(t, eperf, "max_drawdown", "0")
	assertNull(t, eperf, "max_drawdown_peak_date")
	assertNull(t, eperf, "max_drawdown_trough_date")
	if monthly, ok := eperf["monthly_returns"].([]any); !ok || len(monthly) != 0 {
		t.Fatalf("empty monthly_returns = %#v, want []", eperf["monthly_returns"])
	}
	assertNum(t, eperf, "exposure", "0")
	assertNull(t, eperf, "avg_fraction_invested")
	ets := asMap(t, empty["trade_stats"], "trade_stats")
	assertNum(t, ets, "total_trades", "0")
	assertNull(t, ets, "win_rate")
	assertNull(t, ets, "profit_factor")
	assertNull(t, ets, "average_win")
	assertNull(t, ets, "expectancy")
	assertNull(t, ets, "average_holding_duration_seconds")
	if rd, ok := ets["r_distribution"].(map[string]any); !ok || len(rd) != 7 {
		t.Fatalf("empty r_distribution = %#v", ets["r_distribution"])
	}

	// Validation, 404 and calendar failure (500).
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats?from=bad", nil), "from")
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats?from=2026-12-18&to=2026-12-17", nil), "to")
	requireErrorEnvelope(t, env.do(http.MethodGet, "/api/v1/trackers/missing/stats", nil), http.StatusNotFound, "not_found")

	env.calendar.SetErr(errors.New("calendar unavailable"))
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/stats", nil)
	requireErrorEnvelope(t, rec, http.StatusInternalServerError, "internal_error")
	env.calendar.SetErr(nil)
}

func assertNotNilNum(t *testing.T, m map[string]any, key string) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	if _, ok := v.(interface{ String() string }); !ok {
		t.Fatalf("field %q = %#v, want JSON number", key, v)
	}
}

func TestAnalyticsOverviewEndpointCombinedSums(t *testing.T) {
	env := newTestEnv(t)

	// Two live trackers, one archived live tracker and one backtest tracker.
	t1 := env.createTracker("ov-live-1")
	// Name T2 distinctly via PUT with started_at.
	rec := env.do(http.MethodPut, "/api/v1/trackers/ov-live-2", trackerUpsertBody("live", "Second Live"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	t2 := assertStringField(t, decodeObject(t, rec), "id")
	t3 := env.createTracker("ov-archived")
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+t3, map[string]any{"archived": true}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodPut, "/api/v1/trackers/ov-backtest", trackerUpsertBody("backtest", "Backtest"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	t4 := assertStringField(t, decodeObject(t, rec), "id")

	// Combined rows: T1 grows 1000 -> 1100 on 12-16; T2 deposits 500 on 12-15
	// and stays flat; T3/T4 must be excluded.
	env.daily.Set(t1,
		core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "1000"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "1000"), ExternalFlow: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-16", Cash: mustDec(t, "1100"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "1100"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.1")},
	)
	env.daily.Set(t2,
		core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "500"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "500"), ExternalFlow: mustDec(t, "500"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-16", Cash: mustDec(t, "500"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "500"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
	)
	env.daily.Set(t3, core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "9999"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "9999"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0")})
	env.daily.Set(t4, core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "777"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "777"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0")})

	env.marks.Set("MSFT", core.Mark{Price: mustDec(t, "105"), Date: "2026-12-16"})

	// T1: closed winning trade AAPL 10 @ 100 -> 10 @ 110.
	entryAt := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	exitAt := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+t1+"/entries", map[string]any{
		"symbol": "AAPL", "side": "LONG", "quantity": 10, "price": 100,
		"executed_at": fmtTime(entryAt), "stop_loss": 90, "take_profit": 110,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	aaplID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+t1+"/exits", map[string]any{
		"quantity": 10, "price": 110, "executed_at": fmtTime(exitAt),
		"entry_id": aaplID, "reason": "TP",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	// T2: MSFT lot 5 @ 100, partial exit 2 @ 110 on 12-16 (realized 20,
	// 3 remaining; still an open lot, not a closed trade). Mark 105 ->
	// unrealized (105-100)*3 = 15.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+t2+"/entries", map[string]any{
		"symbol": "MSFT", "side": "LONG", "quantity": 5, "price": 100,
		"executed_at": fmtTime(entryAt),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	msftEntryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+t2+"/exits", map[string]any{
		"quantity": 2, "price": 110, "executed_at": fmtTime(exitAt),
		"entry_id": msftEntryID, "reason": "MANUAL",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	// Clear dirty markers so stale/status reflect a settled state.
	env.store.ResetSetup(false, t1, t2, t3, t4)

	rec = env.do(http.MethodGet, "/api/v1/overview", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	body := decodeObject(t, rec)
	assertString(t, body, "mode", "live")
	perf := asMap(t, body["performance"], "performance")
	assertNum(t, perf, "starting_value", "1500")
	assertNum(t, perf, "ending_value", "1600")
	assertNum(t, perf, "net_deposits", "1500")
	assertNum(t, perf, "trading_days", "2")
	// Combined daily returns: 12-15 0, 12-16 (1600-0)/1500 - 1 = 0.066666666667.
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
	pos := asMap(t, openPositions[0], "open_positions[0]")
	assertString(t, pos, "symbol", "MSFT")
	assertString(t, pos, "status", "PARTIALLY_CLOSED")
	assertNum(t, pos, "remaining_quantity", "3")
	assertNum(t, pos, "mark", "105")
	assertNum(t, pos, "unrealized_pnl", "15")

	series := asSlice(t, body["equity_series"], "equity_series")
	if len(series) != 2 {
		t.Fatalf("equity_series len = %d, want 2", len(series))
	}
	s0 := asMap(t, series[0], "series[0]")
	assertString(t, s0, "trade_date", "2026-12-15")
	assertNum(t, s0, "cash", "1500")
	assertNum(t, s0, "equity", "1500")
	assertNum(t, s0, "external_flow", "1500")
	assertNum(t, s0, "daily_return", "0")
	assertNum(t, s0, "cumulative_twr", "0")
	assertNum(t, s0, "drawdown", "0")
	if flags, ok := s0["flags"].([]any); !ok || len(flags) != 0 {
		t.Fatalf("series[0] flags = %#v, want []", s0["flags"])
	}
	s1 := asMap(t, series[1], "series[1]")
	assertString(t, s1, "trade_date", "2026-12-16")
	assertNum(t, s1, "cash", "1600")
	assertNum(t, s1, "equity", "1600")
	assertNum(t, s1, "external_flow", "0")
	assertNum(t, s1, "daily_return", "0.066666666667")
	assertNum(t, s1, "cumulative_twr", "0.066666666667")
	assertNum(t, s1, "drawdown", "0")

	// The combined series equals the per-date sum of the included trackers'
	// equity endpoints (and the excluded trackers contribute nothing).
	eq1Body := decodeObject(t, env.do(http.MethodGet, "/api/v1/trackers/"+t1+"/equity", nil))
	eq2Body := decodeObject(t, env.do(http.MethodGet, "/api/v1/trackers/"+t2+"/equity", nil))
	eq1 := asSlice(t, eq1Body["rows"], "rows")
	eq2 := asSlice(t, eq2Body["rows"], "rows")
	for i := range series {
		row := asMap(t, series[i], "series")
		date := row["trade_date"].(string)
		sumEquity, sumFlow, sumCash := mustDec(t, "0"), mustDec(t, "0"), mustDec(t, "0")
		for _, rawRows := range [][]any{eq1, eq2} {
			for _, raw := range rawRows {
				r := asMap(t, raw, "row")
				if r["trade_date"] == date {
					sumEquity = sumEquity.Add(mustDec(t, fieldString(t, r, "equity")))
					sumFlow = sumFlow.Add(mustDec(t, fieldString(t, r, "external_flow")))
					sumCash = sumCash.Add(mustDec(t, fieldString(t, r, "cash")))
				}
			}
		}
		for key, want := range map[string]decimal.Decimal{"equity": sumEquity, "external_flow": sumFlow, "cash": sumCash} {
			got := mustDec(t, fieldString(t, row, key))
			if !got.Equal(want) {
				t.Errorf("overview series %s %s = %s, want sum %s", date, key, got, want)
			}
		}
	}

	trackers := asSlice(t, body["trackers"], "trackers")
	if len(trackers) != 2 {
		t.Fatalf("overview trackers len = %d, want 2 (live non-archived only): %v", len(trackers), trackers)
	}
	ot1 := findOverviewTracker(t, trackers, t1)
	assertString(t, ot1, "name", "Test Tracker")
	assertString(t, ot1, "mode", "live")
	assertString(t, ot1, "status", "active")
	assertBool(t, ot1, "stale", false)
	assertString(t, ot1, "last_valued_date", "2026-12-16")
	assertNum(t, ot1, "equity", "1100")
	assertNum(t, ot1, "cash", "1100")
	assertNum(t, ot1, "twr", "0.1")
	assertNum(t, ot1, "open_lots", "0")
	assertNum(t, ot1, "realized_pnl", "100")
	assertNum(t, ot1, "win_rate", "1")

	ot2 := findOverviewTracker(t, trackers, t2)
	assertString(t, ot2, "name", "Second Live")
	assertString(t, ot2, "mode", "live")
	assertString(t, ot2, "status", "active")
	assertNum(t, ot2, "equity", "500")
	assertNum(t, ot2, "cash", "500")
	assertNum(t, ot2, "twr", "0")
	assertNum(t, ot2, "open_lots", "1")
	// Partial-exit inconsistency case: the per-tracker overview row uses the
	// same TrackerSummary as /trackers and /trackers/{id}, so it includes the
	// partial exit's realized PnL even though combined trade_stats (closed
	// trades only) remains 100 from T1.
	assertNum(t, ot2, "realized_pnl", "20")
	assertNull(t, ot2, "win_rate")
	// Cross-check the dashboard rows against /trackers and /trackers/{id}.
	detail2 := analyticsJSONGet(t, env, "/api/v1/trackers/"+t2)
	assertNum(t, detail2, "equity", "500")
	assertNum(t, detail2, "cash", "500")
	assertNum(t, detail2, "twr", "0")
	assertNum(t, detail2, "open_lots", "1")
	assertNum(t, detail2, "realized_pnl", "20")
	assertNull(t, detail2, "win_rate")
	assertString(t, detail2, "last_valued_date", "2026-12-16")
	listBody := analyticsJSONGet(t, env, "/api/v1/trackers")
	listSummary := findTrackerByID(t, asSlice(t, listBody["trackers"], "trackers"), t2)
	assertNum(t, listSummary, "equity", "500")
	assertNum(t, listSummary, "twr", "0")
	assertNum(t, listSummary, "open_lots", "1")
	assertNum(t, listSummary, "realized_pnl", "20")
	assertNull(t, listSummary, "win_rate")
	assertString(t, listSummary, "last_valued_date", "2026-12-16")

	// Backtest mode selects only the non-archived backtest tracker.
	rec = env.do(http.MethodGet, "/api/v1/overview?mode=backtest", nil)
	assertStatus(t, rec, http.StatusOK)
	btBody := decodeObject(t, rec)
	assertString(t, btBody, "mode", "backtest")
	btSeries := asSlice(t, btBody["equity_series"], "equity_series")
	if len(btSeries) != 1 {
		t.Fatalf("backtest equity_series = %v, want one row", btBody["equity_series"])
	}
	assertNum(t, asMap(t, btSeries[0], "series"), "equity", "777")
	btTrackers := asSlice(t, btBody["trackers"], "trackers")
	if len(btTrackers) != 1 {
		t.Fatalf("backtest trackers = %d, want 1", len(btTrackers))
	}
	assertString(t, asMap(t, btTrackers[0], "tracker"), "id", t4)

	// Range filter: starts mid-history, so the range basis excludes the first
	// selected day's return and the series is trimmed to the range.
	rec = env.do(http.MethodGet, "/api/v1/overview?mode=live&from=2026-12-16&to=2026-12-16", nil)
	assertStatus(t, rec, http.StatusOK)
	rangeBody := decodeObject(t, rec)
	rperf := asMap(t, rangeBody["performance"], "performance")
	assertString(t, rperf, "range_return_basis", "excludes_first_day_return")
	assertNum(t, rperf, "total_return", "0")
	assertNum(t, rperf, "trading_days", "1")
	rseries := asSlice(t, rangeBody["equity_series"], "equity_series")
	if len(rseries) != 1 {
		t.Fatalf("range equity_series = %d, want 1", len(rseries))
	}
	rr := asMap(t, rseries[0], "series")
	assertNum(t, rr, "cumulative_twr", "0")
	assertNum(t, rr, "drawdown", "0")
	// Range does not restrict per-tracker rows: they still match /trackers.
	rtrackers := asSlice(t, rangeBody["trackers"], "trackers")
	ro1 := findOverviewTracker(t, rtrackers, t1)
	assertNum(t, ro1, "equity", "1100")
	assertNum(t, ro1, "twr", "0.1")
	assertNum(t, ro1, "realized_pnl", "100")
	assertNum(t, ro1, "win_rate", "1")
	assertString(t, ro1, "last_valued_date", "2026-12-16")
	ro2 := findOverviewTracker(t, rtrackers, t2)
	assertNum(t, ro2, "equity", "500")
	assertNum(t, ro2, "twr", "0")
	assertNum(t, ro2, "realized_pnl", "20")
	assertNull(t, ro2, "win_rate")

	// A range that excludes T1's close date (12-16) zeroes the combined
	// trade stats, while per-tracker rows still report full-history summary
	// values (realized 100, win_rate 1, TWR 0.1).
	rec = env.do(http.MethodGet, "/api/v1/overview?mode=live&from=2026-12-15&to=2026-12-15", nil)
	assertStatus(t, rec, http.StatusOK)
	dayBody := decodeObject(t, rec)
	dts := asMap(t, dayBody["trade_stats"], "trade_stats")
	assertNum(t, dts, "total_trades", "0")
	assertNum(t, dts, "net_realized_pnl", "0")
	assertNull(t, dts, "win_rate")
	dseries := asSlice(t, dayBody["equity_series"], "equity_series")
	if len(dseries) != 1 {
		t.Fatalf("day equity_series = %d, want 1", len(dseries))
	}
	dtrackers := asSlice(t, dayBody["trackers"], "trackers")
	do1 := findOverviewTracker(t, dtrackers, t1)
	assertNum(t, do1, "equity", "1100")
	assertNum(t, do1, "twr", "0.1")
	assertNum(t, do1, "open_lots", "0")
	assertNum(t, do1, "realized_pnl", "100")
	assertNum(t, do1, "win_rate", "1")
	assertString(t, do1, "last_valued_date", "2026-12-16")
	do2 := findOverviewTracker(t, dtrackers, t2)
	assertNum(t, do2, "realized_pnl", "20")
	assertNull(t, do2, "win_rate")

	// Invalid mode and range -> 400.
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/overview?mode=paper", nil), "mode")
	requireValidationError(t, env.do(http.MethodGet, "/api/v1/overview?from=2026-12-17&to=2026-12-16", nil), "to")

	// Empty overview: non-null empty collections and zero/null metrics.
	emptyEnv := newTestEnv(t)
	rec = emptyEnv.do(http.MethodGet, "/api/v1/overview", nil)
	assertStatus(t, rec, http.StatusOK)
	emptyBody := decodeObject(t, rec)
	assertString(t, emptyBody, "mode", "live")
	assertNum(t, emptyBody, "open_lots", "0")
	for _, key := range []string{"open_positions", "equity_series", "trackers"} {
		if arr, ok := emptyBody[key].([]any); !ok || len(arr) != 0 {
			t.Fatalf("empty overview %s = %#v, want []", key, emptyBody[key])
		}
	}
	eperf := asMap(t, emptyBody["performance"], "performance")
	assertNull(t, eperf, "starting_value")
	assertNull(t, eperf, "total_return")
	assertNum(t, eperf, "trading_days", "0")
	ets := asMap(t, emptyBody["trade_stats"], "trade_stats")
	assertNum(t, ets, "total_trades", "0")
}

func fieldString(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	n, ok := v.(interface{ String() string })
	if !ok {
		t.Fatalf("field %q = %#v, want JSON number", key, v)
	}
	return n.String()
}

func TestAnalyticsTrackerDetailAndListSummary(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("summary-live")
	env.daily.Set(trackerID,
		core.DailyRow{TradeDate: "2026-12-15", Cash: mustDec(t, "1000"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "1000"), ExternalFlow: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-16", Cash: mustDec(t, "1100"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "1100"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.1")},
	)
	entryAt := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	exitAt := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol": "AAPL", "side": "LONG", "quantity": 10, "price": 100,
		"executed_at": fmtTime(entryAt),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity": 10, "price": 110, "executed_at": fmtTime(exitAt),
		"entry_id": entryID, "reason": "TP",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	assertNum(t, detail, "cash", "1100")
	assertNum(t, detail, "equity", "1100")
	assertNum(t, detail, "twr", "0.1")
	assertNum(t, detail, "open_lots", "0")
	assertNum(t, detail, "realized_pnl", "100")
	assertNum(t, detail, "win_rate", "1")
	assertString(t, detail, "last_valued_date", "2026-12-16")

	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	list := asSlice(t, decodeObject(t, rec)["trackers"], "trackers")
	sum := findTrackerByID(t, list, trackerID)
	assertNum(t, sum, "equity", "1100")
	assertNum(t, sum, "twr", "0.1")
	assertNum(t, sum, "open_lots", "0")
	assertNum(t, sum, "realized_pnl", "100")
	assertNum(t, sum, "win_rate", "1")
	assertString(t, sum, "last_valued_date", "2026-12-16")
}
