package tests

import (
	"net/http"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func findTrackerByID(t *testing.T, list []any, id string) map[string]any {
	t.Helper()
	for _, raw := range list {
		m := asMap(t, raw, "tracker")
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("tracker %s not found in list", id)
	return nil
}

func TestTrackerUpsertUserFieldsListAndSummary(t *testing.T) {
	env := newTestEnv(t)

	// PUT creates (201).
	rec := env.do(http.MethodPut, "/api/v1/trackers/upsert-key", map[string]any{
		"mode":           "live",
		"name":           "First",
		"strategy_name":  "s1",
		"run_id":         "r1",
		"broker_account": "DU1",
		"base_currency":  "usd",
		"started_at":     fmtTime(tStarted),
		"meta":           map[string]any{"a": 1},
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	created := decodeObject(t, rec)
	trackerID := assertStringField(t, created, "id")
	assertString(t, created, "key", "upsert-key")
	assertString(t, created, "base_currency", "USD")
	meta := asMap(t, created["meta"], "meta")
	assertNum(t, meta, "a", "1")
	createdAt := assertStringField(t, created, "created_at")
	assertBool(t, created, "recompute_pending", true)

	// PATCH user-owned fields (200), audited as ui.
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+trackerID, map[string]any{
		"notes":    "hello",
		"tags":     []string{"x", "y"},
		"archived": true,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertString(t, patched, "notes", "hello")
	if tags := asSlice(t, patched["tags"], "tags"); len(tags) != 2 || tags[0] != "x" || tags[1] != "y" {
		t.Fatalf("tags = %#v, want [x y]", patched["tags"])
	}
	assertBool(t, patched, "archived", true)

	// PUT same key updates framework fields (200) and preserves user fields.
	rec = env.do(http.MethodPut, "/api/v1/trackers/upsert-key", map[string]any{
		"mode":           "live",
		"name":           "Renamed",
		"strategy_name":  "s2",
		"run_id":         nil,
		"broker_account": nil,
		"base_currency":  "EUR",
		"started_at":     fmtTime(tStarted),
		"ended_at":       fmtTime(tStarted.Add(time.Hour)),
		"meta":           map[string]any{"b": 2},
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	updated := decodeObject(t, rec)
	assertString(t, updated, "id", trackerID)
	assertString(t, updated, "name", "Renamed")
	assertString(t, updated, "strategy_name", "s2")
	assertNull(t, updated, "run_id")
	assertNull(t, updated, "broker_account")
	assertString(t, updated, "base_currency", "EUR")
	assertString(t, updated, "ended_at", fmtTime(tStarted.Add(time.Hour)))
	assertString(t, updated, "notes", "hello")
	assertBool(t, updated, "archived", true)
	assertString(t, updated, "created_at", createdAt)
	meta = asMap(t, updated["meta"], "meta")
	assertNum(t, meta, "b", "2")
	if tags := asSlice(t, updated["tags"], "tags"); len(tags) != 2 {
		t.Fatalf("tags after upsert = %#v, want 2 preserved", updated["tags"])
	}

	// Tracker audit trail.
	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=tracker&entity_id="+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	audits := asSlice(t, decodeObject(t, rec)["audit"], "audit")
	if len(audits) != 3 {
		t.Fatalf("tracker audits = %d, want 3: %s", len(audits), rec.Body.String())
	}
	for i, want := range []struct{ action, actor string }{
		{"CREATE", "framework"},
		{"UPDATE", "ui"},
		{"UPDATE", "framework"},
	} {
		a := asMap(t, audits[i], "audit")
		assertString(t, a, "action", want.action)
		assertString(t, a, "actor", want.actor)
	}

	// Second tracker: backtest, archived, tags cleared with null.
	rec = env.do(http.MethodPut, "/api/v1/trackers/bt-key", trackerUpsertBody("backtest", "Backtest"))
	assertStatus(t, rec, http.StatusCreated)
	tracker2 := decodeObject(t, rec)
	tracker2ID := assertStringField(t, tracker2, "id")
	assertNull(t, tracker2, "meta")
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+tracker2ID, map[string]any{
		"archived": true,
		"tags":     []string{"a"},
	})
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+tracker2ID, map[string]any{"tags": nil})
	assertStatus(t, rec, http.StatusOK)
	if tags, ok := decodeObject(t, rec)["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("cleared tags = %#v, want []", decodeObject(t, rec)["tags"])
	}

	// Add lots to tracker1: one open entry, one partially closed with realized PnL 20.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryRequestBody("SPY", "LONG", 5, 100, tEntryTime), withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    5,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entry2ID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    2,
		"price":       110,
		"executed_at": fmtTime(tExit1),
		"entry_id":    entry2ID,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	// List without daily rows: summary equity/twr/last_valued_date are null, not 0.
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	list := asSlice(t, decodeObject(t, rec)["trackers"], "trackers")
	if len(list) != 2 {
		t.Fatalf("trackers len = %d, want 2", len(list))
	}
	s1 := findTrackerByID(t, list, trackerID)
	assertNull(t, s1, "equity")
	assertNull(t, s1, "twr")
	assertNull(t, s1, "last_valued_date")
	assertNum(t, s1, "open_lots", "2") // open + partially closed
	assertNum(t, s1, "realized_pnl", "20")
	assertBool(t, s1, "recompute_pending", true)
	s2 := findTrackerByID(t, list, tracker2ID)
	assertNull(t, s2, "equity")
	assertNull(t, s2, "twr")
	assertNum(t, s2, "open_lots", "0")
	assertNum(t, s2, "realized_pnl", "0")
	assertBool(t, s2, "archived", true)

	// Filters.
	filterLen := func(query string) int {
		rec := env.do(http.MethodGet, "/api/v1/trackers"+query, nil)
		assertStatus(t, rec, http.StatusOK)
		return len(asSlice(t, decodeObject(t, rec)["trackers"], "trackers"))
	}
	if n := filterLen("?mode=live"); n != 1 {
		t.Fatalf("mode=live len = %d, want 1", n)
	}
	if n := filterLen("?mode=backtest"); n != 1 {
		t.Fatalf("mode=backtest len = %d, want 1", n)
	}
	if n := filterLen("?archived=true"); n != 2 {
		t.Fatalf("archived=true len = %d, want 2", n)
	}
	if n := filterLen("?archived=false"); n != 0 {
		t.Fatalf("archived=false len = %d, want 0", n)
	}
	if n := filterLen("?mode=live&archived=false"); n != 0 {
		t.Fatalf("mode=live&archived=false len = %d, want 0", n)
	}
	if n := filterLen("?mode=live&archived=true"); n != 1 {
		t.Fatalf("mode=live&archived=true len = %d, want 1", n)
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers?mode=live", nil)
	assertStatus(t, rec, http.StatusOK)
	if got := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["trackers"], "trackers")[0], "tracker"), "id"); got != trackerID {
		t.Fatalf("mode=live returned %s, want %s", got, trackerID)
	}

	// With tracker_daily rows, detail/summary expose numbers and last date.
	env.daily.Set(trackerID,
		core.DailyRow{TradeDate: "2026-12-19", Cash: mustDec(t, "1000"), PositionsValue: mustDec(t, "100"), Equity: mustDec(t, "1100"), DailyReturn: mustDec(t, "0.1")},
		core.DailyRow{TradeDate: "2026-12-18", Cash: mustDec(t, "1000"), Equity: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
		core.DailyRow{TradeDate: "2026-12-20", Cash: mustDec(t, "1055"), PositionsValue: mustDec(t, "100"), Equity: mustDec(t, "1155"), DailyReturn: mustDec(t, "0.05")},
	)
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	assertNum(t, detail, "cash", "1055")
	assertNum(t, detail, "equity", "1155")
	assertString(t, detail, "last_valued_date", "2026-12-20")
	assertBool(t, detail, "recompute_pending", true)

	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	s1 = findTrackerByID(t, asSlice(t, decodeObject(t, rec)["trackers"], "trackers"), trackerID)
	assertNum(t, s1, "equity", "1155")
	assertNum(t, s1, "twr", "0.155") // 1.0 * 1.1 * 1.05 - 1
	assertString(t, s1, "last_valued_date", "2026-12-20")
	s2 = findTrackerByID(t, asSlice(t, decodeObject(t, rec)["trackers"], "trackers"), tracker2ID)
	assertNull(t, s2, "equity")
	assertNull(t, s2, "twr")
	assertNull(t, s2, "last_valued_date")

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+tracker2ID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail2 := decodeObject(t, rec)
	assertNull(t, detail2, "cash")
	assertNull(t, detail2, "equity")
	assertNull(t, detail2, "last_valued_date")

	// PATCH unknown tracker -> 404 (covered in not-found test as well).
	rec = env.do(http.MethodPatch, "/api/v1/trackers/missing", map[string]any{"notes": "x"})
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
}
