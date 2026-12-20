package tests

import (
	"net/http"
	"testing"
	"time"
)

func validEntryPayload() map[string]any {
	return map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	}
}

func TestOverCloseErrorEnvelopeAndNoPartialAllocation(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("overclose")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    5,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    6,
		"price":       100,
		"executed_at": fmtTime(tExit1),
		"symbol":      "AAPL",
	}, withActor("framework"))
	errEnv := requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "over_closing")
	if errEnv["message"] != "over-closing: requested 6, available 5" {
		t.Fatalf("message = %v", errEnv["message"])
	}
	details := requireDetails(t, errEnv)
	assertString(t, details, "requested_quantity", "6")
	assertString(t, details, "available_quantity", "5")
	entries := asSlice(t, details["entries"], "details.entries")
	if len(entries) != 1 {
		t.Fatalf("details.entries len = %d, want 1", len(entries))
	}
	offender := asMap(t, entries[0], "details.entries[0]")
	assertString(t, offender, "id", entryID)
	assertNum(t, offender, "remaining_quantity", "5")
	assertString(t, offender, "status", "OPEN")

	// Rolled back: no exit, no audit, entry unchanged.
	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	if exits := asSlice(t, detail["exits"], "exits"); len(exits) != 0 {
		t.Fatalf("exits after over-close = %d, want 0", len(exits))
	}
	entry := asMap(t, detail["entry"], "entry")
	assertNum(t, entry, "remaining_quantity", "5")
	assertString(t, entry, "status", "OPEN")
	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=exit&tracker_id="+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	if audits := asSlice(t, decodeObject(t, rec)["audit"], "audit"); len(audits) != 0 {
		t.Fatalf("exit audits after over-close = %d, want 0", len(audits))
	}

	// Close the entry, then another exit has 0 available and an empty list.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    5,
		"price":       100,
		"executed_at": fmtTime(tExit1),
		"symbol":      "AAPL",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tExit2),
		"symbol":      "AAPL",
	}, withActor("framework"))
	errEnv = requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "over_closing")
	details = requireDetails(t, errEnv)
	assertString(t, details, "available_quantity", "0")
	if list, ok := details["entries"].([]any); !ok || len(list) != 0 {
		t.Fatalf("details.entries = %#v, want []", details["entries"])
	}
}

func TestValidationErrorEnvelopes(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("validation")

	// Base valid resources for patch validation.
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", validEntryPayload(), withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    0.5,
		"price":       101,
		"executed_at": fmtTime(tExit1),
		"entry_id":    entryID,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	exitID := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "DEPOSIT", "amount": 10, "occurred_at": fmtTime(tEntryTime),
	})
	assertStatus(t, rec, http.StatusCreated)
	cfID := assertStringField(t, decodeObject(t, rec), "id")

	entryPath := "/api/v1/trackers/" + trackerID + "/entries"
	exitPath := "/api/v1/trackers/" + trackerID + "/exits"
	cfPath := "/api/v1/trackers/" + trackerID + "/cash-flows"

	// Malformed / non-object / empty bodies.
	for _, tc := range []struct {
		name string
		body any
	}{
		{"malformed", `{"symbol":`},
		{"array", `[]`},
		{"null", `null`},
		{"empty", ``},
	} {
		rec := env.do(http.MethodPost, entryPath, tc.body)
		requireValidationError(t, rec, "body")
	}

	// Entry create validation (unknown fields and required/typed fields).
	entryCases := []struct {
		name   string
		mutate func(map[string]any)
		field  string
	}{
		{"unknown field", func(m map[string]any) { m["bogus"] = 1 }, "bogus"},
		{"missing symbol", func(m map[string]any) { delete(m, "symbol") }, "symbol"},
		{"empty symbol", func(m map[string]any) { m["symbol"] = "  " }, "symbol"},
		{"missing side", func(m map[string]any) { delete(m, "side") }, "side"},
		{"bad side", func(m map[string]any) { m["side"] = "FLAT" }, "side"},
		{"missing quantity", func(m map[string]any) { delete(m, "quantity") }, "quantity"},
		{"zero quantity", func(m map[string]any) { m["quantity"] = 0 }, "quantity"},
		{"bad quantity text", func(m map[string]any) { m["quantity"] = "abc" }, "quantity"},
		{"missing price", func(m map[string]any) { delete(m, "price") }, "price"},
		{"zero price", func(m map[string]any) { m["price"] = 0 }, "price"},
		{"missing executed_at", func(m map[string]any) { delete(m, "executed_at") }, "executed_at"},
		{"bad executed_at", func(m map[string]any) { m["executed_at"] = "not-a-time" }, "executed_at"},
		{"null executed_at", func(m map[string]any) { m["executed_at"] = nil }, "executed_at"},
		{"negative commission", func(m map[string]any) { m["commission"] = -1 }, "commission"},
		{"negative stop_loss", func(m map[string]any) { m["stop_loss"] = -5 }, "stop_loss"},
		{"zero take_profit", func(m map[string]any) { m["take_profit"] = 0 }, "take_profit"},
		{"bad source", func(m map[string]any) { m["source"] = "broker" }, "source"},
		{"tags not array", func(m map[string]any) { m["tags"] = "x" }, "tags"},
		{"tags wrong element", func(m map[string]any) { m["tags"] = []any{1} }, "tags"},
		{"extra unknown", func(m map[string]any) { m["extra"] = true }, "extra"},
	}
	for _, tc := range entryCases {
		t.Run("entry "+tc.name, func(t *testing.T) {
			m := validEntryPayload()
			tc.mutate(m)
			rec := env.do(http.MethodPost, entryPath, m)
			requireValidationError(t, rec, tc.field)
		})
	}

	exitCases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"missing quantity", map[string]any{"price": 1, "executed_at": fmtTime(tExit1), "symbol": "AAPL"}, "quantity"},
		{"zero price", map[string]any{"quantity": 1, "price": 0, "executed_at": fmtTime(tExit1), "symbol": "AAPL"}, "price"},
		{"negative commission", map[string]any{"quantity": 1, "price": 1, "commission": -1, "executed_at": fmtTime(tExit1), "symbol": "AAPL"}, "commission"},
		{"missing executed_at", map[string]any{"quantity": 1, "price": 1, "symbol": "AAPL"}, "executed_at"},
		{"bad reason", map[string]any{"quantity": 1, "price": 1, "executed_at": fmtTime(tExit1), "symbol": "AAPL", "reason": "NOPE"}, "reason"},
		{"unknown field", map[string]any{"quantity": 1, "price": 1, "executed_at": fmtTime(tExit1), "symbol": "AAPL", "bogus": 1}, "bogus"},
	}
	for _, tc := range exitCases {
		t.Run("exit "+tc.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, exitPath, tc.body)
			requireValidationError(t, rec, tc.field)
		})
	}

	cfCases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"missing type", map[string]any{"amount": 1, "occurred_at": fmtTime(tEntryTime)}, "type"},
		{"bad type", map[string]any{"type": "X", "amount": 1, "occurred_at": fmtTime(tEntryTime)}, "type"},
		{"missing amount", map[string]any{"type": "DEPOSIT", "occurred_at": fmtTime(tEntryTime)}, "amount"},
		{"bad amount", map[string]any{"type": "DEPOSIT", "amount": "abc", "occurred_at": fmtTime(tEntryTime)}, "amount"},
		{"zero deposit", map[string]any{"type": "DEPOSIT", "amount": 0, "occurred_at": fmtTime(tEntryTime)}, "amount"},
		{"missing occurred_at", map[string]any{"type": "DEPOSIT", "amount": 1}, "occurred_at"},
		{"bad occurred_at", map[string]any{"type": "DEPOSIT", "amount": 1, "occurred_at": "bad"}, "occurred_at"},
		{"unknown field", map[string]any{"type": "DEPOSIT", "amount": 1, "occurred_at": fmtTime(tEntryTime), "bogus": 1}, "bogus"},
	}
	for _, tc := range cfCases {
		t.Run("cash flow "+tc.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, cfPath, tc.body)
			requireValidationError(t, rec, tc.field)
		})
	}

	// Tracker upsert validation.
	baseTracker := func() map[string]any { return trackerUpsertBody("live", "Valid") }
	trackerCases := []struct {
		name   string
		mutate func(map[string]any)
		field  string
	}{
		{"unknown field", func(m map[string]any) { m["foo"] = 1 }, "foo"},
		{"missing mode", func(m map[string]any) { delete(m, "mode") }, "mode"},
		{"bad mode", func(m map[string]any) { m["mode"] = "paper" }, "mode"},
		{"missing name", func(m map[string]any) { delete(m, "name") }, "name"},
		{"empty name", func(m map[string]any) { m["name"] = "" }, "name"},
		{"bad base currency", func(m map[string]any) { m["base_currency"] = "US" }, "base_currency"},
		{"missing started_at", func(m map[string]any) { delete(m, "started_at") }, "started_at"},
		{"bad started_at", func(m map[string]any) { m["started_at"] = "bad" }, "started_at"},
		{"future started_at", func(m map[string]any) { m["started_at"] = fmtTime(tNow.Add(48 * time.Hour)) }, "started_at"},
		{"ended before started", func(m map[string]any) { m["ended_at"] = fmtTime(tStarted.Add(-time.Hour)) }, "ended_at"},
		{"bad ended_at", func(m map[string]any) { m["ended_at"] = "bad" }, "ended_at"},
	}
	for _, tc := range trackerCases {
		t.Run("tracker "+tc.name, func(t *testing.T) {
			m := baseTracker()
			tc.mutate(m)
			rec := env.do(http.MethodPut, "/api/v1/trackers/validation-bad", m)
			requireValidationError(t, rec, tc.field)
		})
	}

	// PATCH validation.
	patchCases := []struct {
		name  string
		path  string
		body  map[string]any
		field string
	}{
		{"tracker archived type", "/api/v1/trackers/" + trackerID, map[string]any{"archived": "yes"}, "archived"},
		{"tracker notes type", "/api/v1/trackers/" + trackerID, map[string]any{"notes": 123}, "notes"},
		{"tracker tags type", "/api/v1/trackers/" + trackerID, map[string]any{"tags": "x"}, "tags"},
		{"tracker unknown", "/api/v1/trackers/" + trackerID, map[string]any{"bogus": 1}, "bogus"},
		{"entry negative price", "/api/v1/entries/" + entryID, map[string]any{"price": -1}, "price"},
		{"entry zero quantity", "/api/v1/entries/" + entryID, map[string]any{"quantity": 0}, "quantity"},
		{"entry negative commission", "/api/v1/entries/" + entryID, map[string]any{"commission": -1}, "commission"},
		{"entry bad executed_at", "/api/v1/entries/" + entryID, map[string]any{"executed_at": "bad"}, "executed_at"},
		{"entry bad side", "/api/v1/entries/" + entryID, map[string]any{"side": "X"}, "side"},
		{"entry bad stop_loss", "/api/v1/entries/" + entryID, map[string]any{"stop_loss": -5}, "stop_loss"},
		{"entry bad take_profit", "/api/v1/entries/" + entryID, map[string]any{"take_profit": 0}, "take_profit"},
		{"entry bad initial_sl", "/api/v1/entries/" + entryID, map[string]any{"initial_sl": -1}, "initial_sl"},
		{"entry notes type", "/api/v1/entries/" + entryID, map[string]any{"notes": 5}, "notes"},
		{"entry unknown", "/api/v1/entries/" + entryID, map[string]any{"bogus": 1}, "bogus"},
		{"exit negative price", "/api/v1/exits/" + exitID, map[string]any{"price": -1}, "price"},
		{"exit zero quantity", "/api/v1/exits/" + exitID, map[string]any{"quantity": 0}, "quantity"},
		{"exit negative commission", "/api/v1/exits/" + exitID, map[string]any{"commission": -1}, "commission"},
		{"exit bad executed_at", "/api/v1/exits/" + exitID, map[string]any{"executed_at": "bad"}, "executed_at"},
		{"exit bad reason", "/api/v1/exits/" + exitID, map[string]any{"reason": "NOPE"}, "reason"},
		{"exit notes type", "/api/v1/exits/" + exitID, map[string]any{"notes": 5}, "notes"},
		{"exit unknown", "/api/v1/exits/" + exitID, map[string]any{"bogus": 1}, "bogus"},
		{"cash flow bad type", "/api/v1/cash-flows/" + cfID, map[string]any{"type": "BAD"}, "type"},
		{"cash flow bad amount", "/api/v1/cash-flows/" + cfID, map[string]any{"amount": "abc"}, "amount"},
		{"cash flow bad occurred_at", "/api/v1/cash-flows/" + cfID, map[string]any{"occurred_at": "bad"}, "occurred_at"},
		{"cash flow unknown", "/api/v1/cash-flows/" + cfID, map[string]any{"bogus": 1}, "bogus"},
	}
	for _, tc := range patchCases {
		t.Run("patch "+tc.name, func(t *testing.T) {
			rec := env.do(http.MethodPatch, tc.path, tc.body)
			requireValidationError(t, rec, tc.field)
		})
	}

	// Invalid query parameters.
	for _, tc := range []struct {
		path  string
		field string
	}{
		{"/api/v1/trackers?mode=paper", "mode"},
		{"/api/v1/trackers?archived=maybe", "archived"},
		{"/api/v1/trackers/" + trackerID + "/entries?status=BAD", "status"},
		{"/api/v1/trackers/" + trackerID + "/entries?from=bad", "from"},
		{"/api/v1/trackers/" + trackerID + "/entries?to=bad", "to"},
		{"/api/v1/trackers/" + trackerID + "/cash-flows?from=bad", "from"},
	} {
		rec := env.do(http.MethodGet, tc.path, nil)
		requireValidationError(t, rec, tc.field)
	}
}

func TestNotFoundEnvelopes(t *testing.T) {
	env := newTestEnv(t)
	validEntry := validEntryPayload()
	validExit := map[string]any{
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tExit1),
		"entry_id":    "nope",
	}
	validCF := map[string]any{
		"type": "DEPOSIT", "amount": 1, "occurred_at": fmtTime(tEntryTime),
	}
	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/trackers/nope", nil},
		{http.MethodPatch, "/api/v1/trackers/nope", map[string]any{"notes": "x"}},
		{http.MethodGet, "/api/v1/trackers/nope/entries", nil},
		{http.MethodPost, "/api/v1/trackers/nope/entries", validEntry},
		{http.MethodGet, "/api/v1/entries/nope", nil},
		{http.MethodPatch, "/api/v1/entries/nope", map[string]any{"price": 101}},
		{http.MethodDelete, "/api/v1/entries/nope", nil},
		{http.MethodPost, "/api/v1/trackers/nope/exits", validExit},
		{http.MethodGet, "/api/v1/exits/nope", nil},
		{http.MethodPatch, "/api/v1/exits/nope", map[string]any{"price": 101}},
		{http.MethodDelete, "/api/v1/exits/nope", nil},
		{http.MethodGet, "/api/v1/trackers/nope/cash-flows", nil},
		{http.MethodPost, "/api/v1/trackers/nope/cash-flows", validCF},
		{http.MethodPatch, "/api/v1/cash-flows/nope", map[string]any{"note": "x"}},
		{http.MethodDelete, "/api/v1/cash-flows/nope", nil},
		{http.MethodGet, "/api/v1/does-not-exist", nil},
	}
	for _, tc := range cases {
		rec := env.do(tc.method, tc.path, tc.body)
		requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	}
}

func TestPatchEntryAndExitFieldBehavior(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("patch-fields")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
		"notes":       "n1",
		"tags":        []string{"t1"},
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	// notes nullable clear, tags clear, stop_loss null clears current only.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{
		"notes":     nil,
		"tags":      nil,
		"stop_loss": nil,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNull(t, patched, "notes")
	assertNull(t, patched, "current_sl")
	assertNum(t, patched, "initial_sl", "95")
	if tags, ok := patched["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("tags = %#v, want []", patched["tags"])
	}

	// Exit patch: price, quantity, commission, time, notes, reason.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       105,
		"executed_at": fmtTime(tExit1),
		"entry_id":    entryID,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	exitID := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")

	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{
		"quantity":    2,
		"price":       107,
		"commission":  0.5,
		"executed_at": fmtTime(tExit2),
		"reason":      "TP",
		"notes":       "corrected",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	ex := decodeObject(t, rec)
	assertNum(t, ex, "quantity", "2")
	assertNum(t, ex, "price", "107")
	assertNum(t, ex, "commission", "0.5")
	assertString(t, ex, "exit_time", fmtTime(tExit2))
	assertString(t, ex, "reason", "TP")
	assertString(t, ex, "reason_source", "MANUAL")
	assertString(t, ex, "notes", "corrected")
	// (107-100)*2 - 0.5 = 13.5; R = 13.5/(5*2) = 1.35
	assertNum(t, ex, "realized_pnl", "13.5")
	assertNum(t, ex, "realized_r", "1.35")

	// Exit notes cleared with null.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"notes": nil}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertNull(t, decodeObject(t, rec), "notes")

	// No-op patch leaves audit unchanged.
	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=exit&entity_id="+exitID, nil)
	assertStatus(t, rec, http.StatusOK)
	auditBefore := len(asSlice(t, decodeObject(t, rec)["audit"], "audit"))
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"price": 107}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=exit&entity_id="+exitID, nil)
	assertStatus(t, rec, http.StatusOK)
	auditAfter := len(asSlice(t, decodeObject(t, rec)["audit"], "audit"))
	if auditAfter != auditBefore {
		t.Fatalf("no-op patch audited: %d -> %d", auditBefore, auditAfter)
	}
}
