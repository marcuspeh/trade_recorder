package tests

import (
	"net/http"
	"testing"
	"time"
)

// TestAcceptanceLiveBracketEntryPartialExitsFinalExit covers PRD §12 item 1:
// a framework bracket entry fill, partial exits, and a final exit produce the
// lot, partial exits, realized PnL/R, closed trade and tracker summary.
func TestAcceptanceLiveBracketEntryPartialExitsFinalExit(t *testing.T) {
	env := newTestEnv(t)

	// Upsert tracker.
	rec := env.do(http.MethodPut, "/api/v1/trackers/live-run-1", map[string]any{
		"mode":           "live",
		"name":           "Live Run",
		"strategy_name":  "breakout",
		"run_id":         "run-1",
		"broker_account": "DU123",
		"base_currency":  "usd",
		"started_at":     fmtTime(tStarted),
		"ended_at":       nil,
		"meta":           map[string]any{"param": 1},
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	assertContentTypeJSON(t, rec)
	tracker := decodeObject(t, rec)
	trackerID := assertStringField(t, tracker, "id")
	assertString(t, tracker, "key", "live-run-1")
	assertString(t, tracker, "mode", "live")
	assertString(t, tracker, "name", "Live Run")
	assertString(t, tracker, "strategy_name", "breakout")
	assertString(t, tracker, "run_id", "run-1")
	assertString(t, tracker, "broker_account", "DU123")
	assertString(t, tracker, "base_currency", "USD")
	assertString(t, tracker, "started_at", fmtTime(tStarted))
	assertNull(t, tracker, "ended_at")
	assertNull(t, tracker, "notes")
	if tags, ok := tracker["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("tags = %#v, want []", tracker["tags"])
	}
	assertBool(t, tracker, "archived", false)
	assertBool(t, tracker, "recompute_pending", true)
	assertNull(t, tracker, "last_valued_date")
	assertNull(t, tracker, "cash")
	assertNull(t, tracker, "equity")

	// Framework bracket entry fill.
	entryReq := map[string]any{
		"symbol":      "aapl",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"commission":  0,
		"stop_loss":   95,
		"take_profit": 110,
		"order_ref":   "ord-1",
		"external_id": "exec-e1",
		"notes":       "bracket",
		"tags":        []string{"a"},
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryReq, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entry := decodeObject(t, rec)
	entryID := assertStringField(t, entry, "id")
	assertString(t, entry, "tracker_id", trackerID)
	assertString(t, entry, "external_id", "exec-e1")
	assertString(t, entry, "order_ref", "ord-1")
	assertString(t, entry, "symbol", "AAPL")
	assertString(t, entry, "side", "LONG")
	assertNum(t, entry, "quantity", "10")
	assertNum(t, entry, "remaining_quantity", "10")
	assertNum(t, entry, "entry_price", "100")
	assertString(t, entry, "entry_time", fmtTime(tEntryTime))
	assertNum(t, entry, "commission", "0")
	assertNum(t, entry, "initial_sl", "95")
	assertNum(t, entry, "initial_tp", "110")
	assertNum(t, entry, "current_sl", "95")
	assertNum(t, entry, "current_tp", "110")
	assertString(t, entry, "status", "OPEN")
	assertString(t, entry, "source", "live") // framework inherits tracker mode
	assertString(t, entry, "notes", "bracket")
	assertNum(t, entry, "planned_rr", "2")
	if ws, ok := entry["warnings"].([]any); !ok || len(ws) != 0 {
		t.Fatalf("warnings = %#v, want []", entry["warnings"])
	}
	tags, ok := entry["tags"].([]any)
	if !ok || len(tags) != 1 || tags[0] != "a" {
		t.Fatalf("tags = %#v, want [a]", entry["tags"])
	}

	// Partial exit 1: TP at 110, qty 4, fill commission 2, matched by order_ref.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       110,
		"executed_at": fmtTime(tExit1),
		"commission":  2,
		"order_ref":   "ord-1",
		"external_id": "exec-x1",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	created := decodeObject(t, rec)
	assertBool(t, created, "created", true)
	allocs := asSlice(t, created["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex1 := asMap(t, allocs[0], "allocation[0]")
	assertString(t, ex1, "entry_id", entryID)
	assertNum(t, ex1, "quantity", "4")
	assertNum(t, ex1, "price", "110")
	assertString(t, ex1, "exit_time", fmtTime(tExit1))
	assertNum(t, ex1, "commission", "2")
	assertString(t, ex1, "reason", "TP")
	assertString(t, ex1, "reason_source", "INFERRED")
	assertString(t, ex1, "source", "live")
	assertNum(t, ex1, "realized_pnl", "38") // 4*(110-100) - 2
	assertNum(t, ex1, "realized_r", "1.9")  // 38 / (5*4)
	assertString(t, ex1, "external_id", "exec-x1")

	// Partial exit 2: SL at 95, qty 3, matched by symbol FIFO.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    3,
		"price":       95,
		"executed_at": fmtTime(tExit2),
		"symbol":      "aapl",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	allocs = asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex2 := asMap(t, allocs[0], "allocation[0]")
	assertString(t, ex2, "reason", "SL")
	assertString(t, ex2, "reason_source", "INFERRED")
	assertNum(t, ex2, "realized_pnl", "-15")
	assertNum(t, ex2, "realized_r", "-1")

	// Final exit 3: UNKNOWN (105 between levels), qty 3, commission 1.5, entry_id rule.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    3,
		"price":       105,
		"executed_at": fmtTime(tExit3),
		"commission":  1.5,
		"entry_id":    entryID,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	allocs = asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex3 := asMap(t, allocs[0], "allocation[0]")
	assertString(t, ex3, "reason", "UNKNOWN")
	assertNum(t, ex3, "realized_pnl", "13.5") // 3*(105-100) - 1.5
	assertNum(t, ex3, "realized_r", "0.9")

	// Entry detail: closed, 3 exits, realized totals and trade R.
	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	entryObj := asMap(t, detail["entry"], "entry")
	assertString(t, entryObj, "status", "CLOSED")
	assertNum(t, entryObj, "remaining_quantity", "0")
	exits := asSlice(t, detail["exits"], "exits")
	if len(exits) != 3 {
		t.Fatalf("exits len = %d, want 3", len(exits))
	}
	wantReasons := []string{"TP", "SL", "UNKNOWN"}
	for i, want := range wantReasons {
		assertString(t, asMap(t, exits[i], "exit"), "reason", want)
	}
	if hist, ok := detail["history"].([]any); !ok || len(hist) != 0 {
		t.Fatalf("history = %#v, want []", detail["history"])
	}
	assertNum(t, detail, "realized_pnl", "36.5") // 38 - 15 + 13.5
	assertNum(t, detail, "realized_r", "0.73")   // 36.5 / (5*10)

	// Entry list filters.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?status=CLOSED", nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 1 {
		t.Fatalf("status=CLOSED entries = %d, want 1", len(list))
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?status=OPEN", nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 0 {
		t.Fatalf("status=OPEN entries = %d, want 0", len(list))
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?status=CLOSED,PARTIALLY_CLOSED&symbol=aapl", nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 1 {
		t.Fatalf("filtered entries = %d, want 1", len(list))
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?from="+fmtTime(tEntryTime)+"&to="+fmtTime(tEntryTime), nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 1 {
		t.Fatalf("from/to entries = %d, want 1", len(list))
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?from="+fmtTime(tExit1), nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 0 {
		t.Fatalf("from-after entries = %d, want 0", len(list))
	}

	// Tracker detail degrades gracefully without daily rows: valuation fields are null.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	tr := decodeObject(t, rec)
	assertNull(t, tr, "cash")
	assertNull(t, tr, "equity")
	assertNull(t, tr, "last_valued_date")
	assertBool(t, tr, "recompute_pending", true)

	// Tracker list summary.
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	trackers := asSlice(t, decodeObject(t, rec)["trackers"], "trackers")
	if len(trackers) != 1 {
		t.Fatalf("trackers len = %d, want 1", len(trackers))
	}
	summary := asMap(t, trackers[0], "tracker summary")
	assertString(t, summary, "id", trackerID)
	assertNull(t, summary, "equity")
	assertNull(t, summary, "twr")
	assertNull(t, summary, "last_valued_date")
	assertNum(t, summary, "open_lots", "0")
	assertNum(t, summary, "realized_pnl", "36.5")
	assertBool(t, summary, "recompute_pending", true)

	// Audit list for exits.
	rec = env.do(http.MethodGet, "/api/v1/audit?tracker_id="+trackerID+"&entity_type=exit", nil)
	assertStatus(t, rec, http.StatusOK)
	audits := asSlice(t, decodeObject(t, rec)["audit"], "audit")
	if len(audits) != 3 {
		t.Fatalf("exit audits = %d, want 3", len(audits))
	}
	for _, raw := range audits {
		a := asMap(t, raw, "audit")
		assertString(t, a, "action", "CREATE")
		assertString(t, a, "actor", "framework")
		assertString(t, a, "entity_type", "exit")
		if a["before"] != nil {
			t.Fatalf("CREATE audit before = %#v, want null", a["before"])
		}
		if _, ok := a["after"].(map[string]any); !ok {
			t.Fatalf("CREATE audit after = %#v, want object", a["after"])
		}
	}
}

// TestExitReasonInferenceManualCorrectionAndAudit covers PRD §12 item 2.
func TestExitReasonInferenceManualCorrectionAndAudit(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("reasons")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	makeExit := func(qty any, price any, at time.Time, reason string, wantReason, wantSource string) string {
		t.Helper()
		body := map[string]any{
			"quantity":    qty,
			"price":       price,
			"executed_at": fmtTime(at),
			"symbol":      "MSFT",
		}
		if reason != "" {
			body["reason"] = reason
		}
		rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", body, withActor("framework"))
		assertStatus(t, rec, http.StatusCreated)
		allocs := asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
		if len(allocs) != 1 {
			t.Fatalf("allocations len = %d, want 1", len(allocs))
		}
		ex := asMap(t, allocs[0], "allocation")
		assertString(t, ex, "reason", wantReason)
		assertString(t, ex, "reason_source", wantSource)
		return assertStringField(t, ex, "id")
	}

	slExitID := makeExit(1, 94, tExit1, "", "SL", "INFERRED")
	makeExit(1, 111, tExit1.Add(time.Minute), "", "TP", "INFERRED")
	unknownExitID := makeExit(1, 102, tExit1.Add(2*time.Minute), "", "UNKNOWN", "INFERRED")
	makeExit(1, 105, tExit1.Add(3*time.Minute), "MANUAL", "MANUAL", "EXPLICIT")

	// User corrects UNKNOWN -> TP: reason_source becomes MANUAL, audited.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{
		"reason": "TP",
		"notes":  "was a take profit",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertString(t, patched, "reason", "TP")
	assertString(t, patched, "reason_source", "MANUAL")
	assertString(t, patched, "notes", "was a take profit")

	// Repeating the same reason correction is a no-op (still 200).
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{"reason": "TP"}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)

	// Invalid reason is a 400 validation error.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{"reason": "FOO"}, withActor("ui"))
	requireValidationError(t, rec, "reason")

	// Audit trail for the corrected exit: CREATE (framework) then UPDATE (ui).
	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=exit&entity_id="+unknownExitID, nil)
	assertStatus(t, rec, http.StatusOK)
	audits := asSlice(t, decodeObject(t, rec)["audit"], "audit")
	if len(audits) != 2 {
		t.Fatalf("exit audits = %d, want 2: %s", len(audits), rec.Body.String())
	}
	createAudit := asMap(t, audits[0], "audit[0]")
	assertString(t, createAudit, "action", "CREATE")
	assertString(t, createAudit, "actor", "framework")
	if createAudit["before"] != nil {
		t.Fatalf("CREATE before = %#v, want null", createAudit["before"])
	}
	createAfter := asMap(t, createAudit["after"], "CREATE after")
	assertString(t, createAfter, "reason", "UNKNOWN")
	assertString(t, createAfter, "reason_source", "INFERRED")

	updateAudit := asMap(t, audits[1], "audit[1]")
	assertString(t, updateAudit, "action", "UPDATE")
	assertString(t, updateAudit, "actor", "ui")
	updateBefore := asMap(t, updateAudit["before"], "UPDATE before")
	assertString(t, updateBefore, "reason", "UNKNOWN")
	assertString(t, updateBefore, "reason_source", "INFERRED")
	updateAfter := asMap(t, updateAudit["after"], "UPDATE after")
	assertString(t, updateAfter, "reason", "TP")
	assertString(t, updateAfter, "reason_source", "MANUAL")
	assertString(t, updateAfter, "notes", "was a take profit")

	// Existing INFERRED reasons are not rewritten by later level edits.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{
		"stop_loss":  50,
		"initial_sl": 50,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	assertNum(t, asMap(t, detail["entry"], "entry"), "initial_sl", "50")
	for _, raw := range asSlice(t, detail["exits"], "exits") {
		ex := asMap(t, raw, "exit")
		if ex["reason"] != "SL" && ex["reason"] != "TP" && ex["reason"] != "UNKNOWN" && ex["reason"] != "MANUAL" {
			t.Fatalf("unexpected reason %v", ex["reason"])
		}
		if ex["id"] == unknownExitID {
			assertString(t, ex, "reason", "TP")
			assertString(t, ex, "reason_source", "MANUAL")
		}
		if ex["id"] == slExitID {
			assertString(t, ex, "reason", "SL")
			assertString(t, ex, "reason_source", "INFERRED")
		}
	}
}

// TestEntryWarnings verifies non-fatal SL/TP warnings on create and patch.
func TestEntryWarnings(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("warnings")

	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   105,
		"take_profit": 90,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	body := decodeObject(t, rec)
	ws := asSlice(t, body["warnings"], "warnings")
	want := []string{"SL_ABOVE_ENTRY", "TP_BELOW_ENTRY"}
	if len(ws) != len(want) {
		t.Fatalf("warnings = %#v, want %v", ws, want)
	}
	for i := range want {
		if ws[i] != want[i] {
			t.Fatalf("warnings[%d] = %v, want %v", i, ws[i], want[i])
		}
	}

	// Missing SL/TP warnings.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "SHORT",
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	ws = asSlice(t, decodeObject(t, rec)["warnings"], "warnings")
	if len(ws) != 2 || ws[0] != "MISSING_SL" || ws[1] != "MISSING_TP" {
		t.Fatalf("warnings = %#v, want [MISSING_SL MISSING_TP]", ws)
	}

	// A clean entry has no warnings; correcting initial_sl above entry price
	// yields SL_ABOVE_ENTRY on the PATCH response.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	clean := decodeObject(t, rec)
	if ws := asSlice(t, clean["warnings"], "warnings"); len(ws) != 0 {
		t.Fatalf("clean warnings = %#v, want []", ws)
	}
	entryID := assertStringField(t, clean, "id")
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{
		"initial_sl": 105,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNum(t, patched, "initial_sl", "105")
	assertNum(t, patched, "current_sl", "105")
	ws = asSlice(t, patched["warnings"], "warnings")
	if len(ws) != 1 || ws[0] != "SL_ABOVE_ENTRY" {
		t.Fatalf("patch warnings = %#v, want [SL_ABOVE_ENTRY]", ws)
	}

	// Moving the current SL back leaves initial_sl=105 but warnings follow the
	// current levels and are clean.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{
		"stop_loss": 95,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_sl", "105")
	assertNum(t, patched, "current_sl", "95")
	if ws := asSlice(t, patched["warnings"], "warnings"); len(ws) != 0 {
		t.Fatalf("warnings after current SL restore = %#v, want []", ws)
	}

	// Current-level patches drive warnings: mis-orient SL/TP, then clear both.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entry2ID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entry2ID, map[string]any{
		"stop_loss": 105,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_sl", "95")
	assertNum(t, patched, "current_sl", "105")
	ws = asSlice(t, patched["warnings"], "warnings")
	if len(ws) != 1 || ws[0] != "SL_ABOVE_ENTRY" {
		t.Fatalf("current SL warnings = %#v, want [SL_ABOVE_ENTRY]", ws)
	}

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entry2ID, map[string]any{
		"take_profit": 90,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	ws = asSlice(t, decodeObject(t, rec)["warnings"], "warnings")
	if len(ws) != 2 || ws[0] != "SL_ABOVE_ENTRY" || ws[1] != "TP_BELOW_ENTRY" {
		t.Fatalf("current SL+TP warnings = %#v, want [SL_ABOVE_ENTRY TP_BELOW_ENTRY]", ws)
	}

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entry2ID, map[string]any{
		"stop_loss":   nil,
		"take_profit": nil,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNull(t, patched, "current_sl")
	assertNull(t, patched, "current_tp")
	assertNum(t, patched, "initial_sl", "95")
	assertNum(t, patched, "initial_tp", "110")
	ws = asSlice(t, patched["warnings"], "warnings")
	if len(ws) != 2 || ws[0] != "MISSING_SL" || ws[1] != "MISSING_TP" {
		t.Fatalf("cleared warnings = %#v, want [MISSING_SL MISSING_TP]", ws)
	}
}

// TestPatchEntryInitialCorrectionHistoryAndDelete covers entry PATCH rules,
// SL/TP history, 422 quantity/style guards, and deletion.
func TestPatchEntryInitialCorrectionHistoryAndDelete(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("entry-patch")

	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
		"external_id": "entry-patch-ext",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	// Current SL change appends one history row.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"stop_loss": 97}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNum(t, patched, "current_sl", "97")
	assertNum(t, patched, "initial_sl", "95")

	// Initial SL correction leaves the already-moved current SL alone.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"initial_sl": 94}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_sl", "94")
	assertNum(t, patched, "current_sl", "97")

	// Initial TP correction also moves the untouched current TP.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"initial_tp": 112}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_tp", "112")
	assertNum(t, patched, "current_tp", "112")

	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	hist := asSlice(t, detail["history"], "history")
	if len(hist) != 4 {
		t.Fatalf("history len = %d, want 4: %s", len(hist), rec.Body.String())
	}
	// 1) SL current 95->97, 2) SL initial 95->94, 3+4) TP 110->112 (initial + current).
	assertString(t, asMap(t, hist[0], "history[0]"), "field", "SL")
	assertNum(t, asMap(t, hist[0], "history[0]"), "old_price", "95")
	assertNum(t, asMap(t, hist[0], "history[0]"), "new_price", "97")
	assertString(t, asMap(t, hist[0], "history[0]"), "source", "user")
	assertString(t, asMap(t, hist[1], "history[1]"), "field", "SL")
	assertNum(t, asMap(t, hist[1], "history[1]"), "old_price", "95")
	assertNum(t, asMap(t, hist[1], "history[1]"), "new_price", "94")
	for i, raw := range hist[2:] {
		h := asMap(t, raw, "history-tp")
		if h["field"] != "TP" || h["source"] != "user" {
			t.Fatalf("history[%d] = %v", i+2, h)
		}
		assertNum(t, h, "old_price", "110")
		assertNum(t, h, "new_price", "112")
	}

	// Entry with an exit: quantity below closed qty → 422; deleting with exits → 422.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "NVDA",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	secondID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       110,
		"executed_at": fmtTime(tExit1),
		"entry_id":    secondID,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+secondID, map[string]any{"quantity": 3}, withActor("ui"))
	envMap := requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "entry_quantity_below_exits")
	details := requireDetails(t, envMap)
	assertString(t, details, "entry_id", secondID)
	assertString(t, details, "requested_quantity", "3")
	assertString(t, details, "closed_quantity", "4")

	rec = env.do(http.MethodDelete, "/api/v1/entries/"+secondID, nil, withActor("ui"))
	envMap = requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "entry_has_exits")
	details = requireDetails(t, envMap)
	assertString(t, details, "entry_id", secondID)
	assertNum(t, details, "active_exits", "1")

	// Correcting quantity to >= closed succeeds and recomputes status.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+secondID, map[string]any{"quantity": 6}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "quantity", "6")
	assertNum(t, patched, "remaining_quantity", "2")
	assertString(t, patched, "status", "PARTIALLY_CLOSED")

	// Exit patch quantity over entry → 422.
	rec = env.do(http.MethodGet, "/api/v1/entries/"+secondID, nil)
	assertStatus(t, rec, http.StatusOK)
	exitID := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["exits"], "exits")[0], "exit"), "id")
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"quantity": 7}, withActor("ui"))
	envMap = requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "exit_quantity_exceeds_entry")
	details = requireDetails(t, envMap)
	assertString(t, details, "exit_id", exitID)
	assertString(t, details, "entry_id", secondID)
	assertString(t, details, "requested_quantity", "7")
	assertString(t, details, "available_quantity", "6")

	// Delete exit restores remaining and status; then delete entry works.
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+exitID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodGet, "/api/v1/entries/"+secondID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	entry := asMap(t, detail["entry"], "entry")
	assertNum(t, entry, "remaining_quantity", "6")
	assertString(t, entry, "status", "OPEN") // quantity was corrected to 6; no active exits remain

	rec = env.do(http.MethodDelete, "/api/v1/entries/"+secondID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodGet, "/api/v1/entries/"+secondID, nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	rec = env.do(http.MethodGet, "/api/v1/entries/"+secondID, nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
}
