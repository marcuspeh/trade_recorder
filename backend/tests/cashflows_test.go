package tests

import (
	"net/http"
	"testing"
	"time"
)

// TestCashLedgerCRUDAndSignNormalization covers PRD §12 item 3 (deposit /
// withdrawal accepted and normalized; cash ledger CRUD; TWR deferred to M2).
func TestCashLedgerCRUDAndSignNormalization(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("cash-ledger")

	t1 := tEntryTime
	t2 := tEntryTime.Add(time.Hour)
	t3 := tEntryTime.Add(2 * time.Hour)
	t4 := tEntryTime.Add(3 * time.Hour)
	t5 := tEntryTime.Add(4 * time.Hour)

	// Deposit (accepted as JSON string) with external_id.
	depositBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      "1000",
		"occurred_at": fmtTime(t1),
		"note":        "seed",
		"external_id": "cf-dep-1",
	}
	depositID := ""
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", depositBody)
	assertStatus(t, rec, http.StatusCreated)
	deposit := decodeObject(t, rec)
	depositID = assertStringField(t, deposit, "id")
	assertString(t, deposit, "tracker_id", trackerID)
	assertString(t, deposit, "type", "DEPOSIT")
	assertNum(t, deposit, "amount", "1000")
	assertString(t, deposit, "occurred_at", fmtTime(t1))
	assertNull(t, deposit, "symbol")
	assertString(t, deposit, "external_id", "cf-dep-1")
	assertBool(t, deposit, "external", true)
	assertString(t, deposit, "note", "seed")

	// Replay same external_id -> 200 same record; mismatch -> 409.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", depositBody)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", depositID)
	mismatch := map[string]any{
		"type":        "DEPOSIT",
		"amount":      1001,
		"occurred_at": fmtTime(t1),
		"external_id": "cf-dep-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", mismatch)
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")

	// Withdrawal accepts either sign and stores negative.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "WITHDRAWAL", "amount": -200, "occurred_at": fmtTime(t2),
	})
	assertStatus(t, rec, http.StatusCreated)
	w1 := decodeObject(t, rec)
	assertStringField(t, w1, "id")
	assertNum(t, w1, "amount", "-200")
	assertBool(t, w1, "external", true)

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "WITHDRAWAL", "amount": 300, "occurred_at": fmtTime(t3),
	})
	assertStatus(t, rec, http.StatusCreated)
	w2 := decodeObject(t, rec)
	w2ID := assertStringField(t, w2, "id")
	assertNum(t, w2, "amount", "-300")

	// Dividend: positive only, symbol normalized, not an external flow.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "DIVIDEND", "amount": 50, "occurred_at": fmtTime(t4), "symbol": "aapl",
	})
	assertStatus(t, rec, http.StatusCreated)
	div := decodeObject(t, rec)
	assertNum(t, div, "amount", "50")
	assertString(t, div, "symbol", "AAPL")
	assertBool(t, div, "external", false)

	// Adjustment may be signed.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "ADJUSTMENT", "amount": -10, "occurred_at": fmtTime(t5),
	})
	assertStatus(t, rec, http.StatusCreated)
	adj := decodeObject(t, rec)
	assertNum(t, adj, "amount", "-10")
	assertBool(t, adj, "external", false)

	// Validation: negative deposit, zero withdrawal, unknown type.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "DEPOSIT", "amount": -5, "occurred_at": fmtTime(t1),
	})
	requireValidationError(t, rec, "amount")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "WITHDRAWAL", "amount": 0, "occurred_at": fmtTime(t1),
	})
	requireValidationError(t, rec, "amount")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "INTEREST", "amount": 5, "occurred_at": fmtTime(t1),
	})
	requireValidationError(t, rec, "type")

	// List all and filter by from/to (inclusive).
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows", nil)
	assertStatus(t, rec, http.StatusOK)
	all := asSlice(t, decodeObject(t, rec)["cash_flows"], "cash_flows")
	if len(all) != 5 {
		t.Fatalf("cash flows len = %d, want 5", len(all))
	}
	wantTypes := []string{"DEPOSIT", "WITHDRAWAL", "WITHDRAWAL", "DIVIDEND", "ADJUSTMENT"}
	for i, want := range wantTypes {
		assertString(t, asMap(t, all[i], "flow"), "type", want)
	}

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows?from="+fmtTime(t2)+"&to="+fmtTime(t4), nil)
	assertStatus(t, rec, http.StatusOK)
	filtered := asSlice(t, decodeObject(t, rec)["cash_flows"], "cash_flows")
	if len(filtered) != 3 {
		t.Fatalf("filtered cash flows len = %d, want 3", len(filtered))
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows?from=not-a-time", nil)
	requireValidationError(t, rec, "from")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows?to=not-a-time", nil)
	requireValidationError(t, rec, "to")
	rec = env.do(http.MethodGet, "/api/v1/trackers/missing/cash-flows", nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")

	// PATCH edits fields and audits.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{
		"amount": 250,
		"note":   "fixed",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNum(t, patched, "amount", "-250")
	assertString(t, patched, "note", "fixed")
	assertString(t, patched, "type", "WITHDRAWAL")

	// Combined validation failure: switching type to DEPOSIT keeps negative amount.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"type": "DEPOSIT"}, withActor("ui"))
	requireValidationError(t, rec, "amount")

	// PATCH null clears nullable note.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"note": nil}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	assertNull(t, decodeObject(t, rec), "note")

	// Unknown field rejected.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"bogus": 1}, withActor("ui"))
	requireValidationError(t, rec, "bogus")

	// Audit rows for w2ID: CREATE (api default), UPDATE amount/note (ui),
	// UPDATE note clear (ui), DELETE (ui).
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+w2ID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows", nil)
	assertStatus(t, rec, http.StatusOK)
	remaining := asSlice(t, decodeObject(t, rec)["cash_flows"], "cash_flows")
	if len(remaining) != 4 {
		t.Fatalf("cash flows after delete len = %d, want 4", len(remaining))
	}
	for _, raw := range remaining {
		if asMap(t, raw, "flow")["id"] == w2ID {
			t.Fatalf("deleted cash flow %s still listed", w2ID)
		}
	}
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"note": "x"}, withActor("ui"))
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+w2ID, nil, withActor("ui"))
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")

	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=cash_flow&entity_id="+w2ID, nil)
	assertStatus(t, rec, http.StatusOK)
	audits := asSlice(t, decodeObject(t, rec)["audit"], "audit")
	if len(audits) != 4 {
		t.Fatalf("cash flow audits = %d, want 4: %s", len(audits), rec.Body.String())
	}
	wantActions := []string{"CREATE", "UPDATE", "UPDATE", "DELETE"}
	wantActors := []string{"api", "ui", "ui", "ui"}
	for i := range wantActions {
		a := asMap(t, audits[i], "audit")
		assertString(t, a, "action", wantActions[i])
		assertString(t, a, "actor", wantActors[i])
	}
	if asMap(t, audits[0], "audit")["before"] != nil {
		t.Fatalf("CREATE before = %#v, want null", audits[0])
	}
	if asMap(t, audits[3], "audit")["after"] != nil {
		t.Fatalf("DELETE after = %#v, want null", audits[3])
	}

	// Soft-deleted external_id cannot be reused.
	delBody := map[string]any{
		"type": "DEPOSIT", "amount": 42, "occurred_at": fmtTime(t1), "external_id": "cf-del-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delBody)
	assertStatus(t, rec, http.StatusCreated)
	delID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+delID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delBody)
	errEnv := requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	if errEnv["message"] != "external_id belongs to a deleted record" {
		t.Fatalf("message = %v, want external_id belongs to a deleted record", errEnv["message"])
	}
	details := requireDetails(t, errEnv)
	assertString(t, details, "entity", "cash_flow")
	assertString(t, details, "external_id", "cf-del-1")

	// TWR/valuation deferred: tracker detail has no daily rows -> null cash/equity.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	tr := decodeObject(t, rec)
	assertNull(t, tr, "cash")
	assertNull(t, tr, "equity")
	_ = depositID
}
