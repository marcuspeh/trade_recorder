package tests

import (
	"net/http"
	"strings"
	"testing"
)

// TestIdempotentRetriesAndDeletedExternalIDs covers PRD §12 item 5 (retrying
// the same entry/exit/cash-flow does not duplicate records), external_id
// fingerprint conflicts, soft-deleted external_id 409s, and Idempotency-Key
// middleware replay/conflict through the real router.
func TestIdempotentRetriesAndDeletedExternalIDs(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("idem")

	// --- entry external_id replay ---
	entryBody := map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
		"external_id": "ext-entry-1",
	}
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", entryID)

	mismatchEntry := map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    11,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
		"external_id": "ext-entry-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", mismatchEntry, withActor("framework"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries", nil)
	assertStatus(t, rec, http.StatusOK)
	entries := asSlice(t, decodeObject(t, rec)["entries"], "entries")
	if len(entries) != 1 {
		t.Fatalf("entries len = %d, want 1 (no duplicate)", len(entries))
	}

	// --- exit external_id replay (single allocation) ---
	exitBody := map[string]any{
		"quantity":    2,
		"price":       105,
		"executed_at": fmtTime(tExit1),
		"commission":  1,
		"entry_id":    entryID,
		"external_id": "ext-exit-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", exitBody, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	firstCreate := decodeObject(t, rec)
	assertBool(t, firstCreate, "created", true)
	allocs := asSlice(t, firstCreate["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	exitID := assertStringField(t, asMap(t, allocs[0], "allocation"), "id")

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", exitBody, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	replay := decodeObject(t, rec)
	assertBool(t, replay, "created", false)
	replayAllocs := asSlice(t, replay["allocations"], "allocations")
	if len(replayAllocs) != 1 {
		t.Fatalf("replay allocations len = %d, want 1", len(replayAllocs))
	}
	assertString(t, asMap(t, replayAllocs[0], "allocation"), "id", exitID)

	mismatchExit := map[string]any{
		"quantity":    2,
		"price":       106,
		"executed_at": fmtTime(tExit1),
		"commission":  1,
		"entry_id":    entryID,
		"external_id": "ext-exit-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", mismatchExit, withActor("framework"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")

	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	if exits := asSlice(t, detail["exits"], "exits"); len(exits) != 1 {
		t.Fatalf("entry exits len = %d, want 1", len(exits))
	}

	// --- cash flow external_id replay ---
	cfBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      500,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody)
	assertStatus(t, rec, http.StatusCreated)
	cfID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", cfID)
	mismatchCF := map[string]any{
		"type":        "DEPOSIT",
		"amount":      501,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", mismatchCF)
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows", nil)
	assertStatus(t, rec, http.StatusOK)
	if flows := asSlice(t, decodeObject(t, rec)["cash_flows"], "cash_flows"); len(flows) != 1 {
		t.Fatalf("cash flows len = %d, want 1", len(flows))
	}

	// --- deleted external_ids return 409 external_id_deleted ---
	delEntryBody := map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    1,
		"price":       200,
		"executed_at": fmtTime(tEntryTime),
		"external_id": "ext-entry-del",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", delEntryBody)
	assertStatus(t, rec, http.StatusCreated)
	delEntryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+delEntryID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", delEntryBody)
	errEnv := requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	if errEnv["message"] != "external_id belongs to a deleted record" {
		t.Fatalf("message = %v, want external_id belongs to a deleted record", errEnv["message"])
	}
	details := requireDetails(t, errEnv)
	assertString(t, details, "entity", "entry")
	assertString(t, details, "external_id", "ext-entry-del")

	// Entry created for deleted-exit test.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    5,
		"price":       200,
		"executed_at": fmtTime(tEntryTime),
	})
	assertStatus(t, rec, http.StatusCreated)
	secondEntryID := assertStringField(t, decodeObject(t, rec), "id")

	delExitBody := map[string]any{
		"quantity":    1,
		"price":       210,
		"executed_at": fmtTime(tExit1),
		"entry_id":    secondEntryID,
		"external_id": "ext-exit-del",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", delExitBody)
	assertStatus(t, rec, http.StatusCreated)
	delExitID := assertStringField(t, asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+delExitID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", delExitBody)
	errEnv = requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	details = requireDetails(t, errEnv)
	assertString(t, details, "entity", "exit")
	assertString(t, details, "external_id", "ext-exit-del")

	delCFBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      99,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-del",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delCFBody)
	assertStatus(t, rec, http.StatusCreated)
	delCFID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+delCFID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delCFBody)
	errEnv = requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	details = requireDetails(t, errEnv)
	assertString(t, details, "entity", "cash_flow")
	assertString(t, details, "external_id", "ext-cf-del")

	// --- Idempotency-Key replay/conflict through the router ---
	keyEntryBody := map[string]any{
		"symbol":      "TSLA",
		"side":        "LONG",
		"quantity":    3,
		"price":       250,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", keyEntryBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	assertStatus(t, rec, http.StatusCreated)
	keyEntryID := assertStringField(t, decodeObject(t, rec), "id")

	// Middleware replays the stored status code and body (201 from the create).
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", keyEntryBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	assertStatus(t, rec, http.StatusCreated)
	assertString(t, decodeObject(t, rec), "id", keyEntryID)

	// Reusing the key with a different body is a conflict.
	changedBody := map[string]any{
		"symbol":      "TSLA",
		"side":        "LONG",
		"quantity":    4,
		"price":       250,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", changedBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	conflict := requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
	conflictDetails := requireDetails(t, conflict)
	assertString(t, conflictDetails, "key", "key-entry-1")

	// Only one TSLA entry exists.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries?symbol=TSLA", nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 1 {
		t.Fatalf("TSLA entries len = %d, want 1", len(list))
	}

	// PUT tracker replay through Idempotency-Key too.
	putBody := trackerUpsertBody("backtest", "Replay Tracker")
	rec = env.do(http.MethodPut, "/api/v1/trackers/replay-tracker", putBody, withIdemKey("key-tracker-1"))
	assertStatus(t, rec, http.StatusCreated)
	putID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPut, "/api/v1/trackers/replay-tracker", putBody, withIdemKey("key-tracker-1"))
	assertStatus(t, rec, http.StatusCreated)
	assertString(t, decodeObject(t, rec), "id", putID)

	// A failed (400) request releases its reservation, so the key can be retried.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries",
		map[string]any{"symbol": "AMD"}, withIdemKey("key-retry-1"))
	requireValidationError(t, rec, "side")
	retryBody := map[string]any{
		"symbol":      "AMD",
		"side":        "LONG",
		"quantity":    1,
		"price":       150,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", retryBody, withIdemKey("key-retry-1"))
	assertStatus(t, rec, http.StatusCreated)

	// Same key on a different path conflicts with the stored record.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows",
		map[string]any{"type": "DEPOSIT", "amount": 1, "occurred_at": fmtTime(tEntryTime)},
		withIdemKey("key-entry-1"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
}

// TestRouterRejectsOversizeIdempotentBody verifies the router's full chain
// enforces the shared 2 MiB body limit before the handler runs and leaves no
// reservation behind (the same Idempotency-Key can be reused afterward).
func TestRouterRejectsOversizeIdempotentBody(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("oversize")

	bigBody := `{"symbol":"AAPL","side":"LONG","quantity":1,"price":100,"executed_at":"` +
		fmtTime(tEntryTime) + `","notes":"` + strings.Repeat("x", 2<<20) + `"}`
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", bigBody,
		withActor("framework"), withIdemKey("key-oversize"))
	errEnv := requireErrorEnvelope(t, rec, http.StatusRequestEntityTooLarge, "request_too_large")
	details := requireDetails(t, errEnv)
	assertNum(t, details, "max_bytes", "2097152")

	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/entries", nil)
	assertStatus(t, rec, http.StatusOK)
	if list := asSlice(t, decodeObject(t, rec)["entries"], "entries"); len(list) != 0 {
		t.Fatalf("entries after rejected oversize body = %d, want 0", len(list))
	}

	// Reusing the key with a valid small body succeeds (no reservation left).
	smallBody := entryRequestBody("AAPL", "LONG", 1, 100, tEntryTime)
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", smallBody,
		withActor("framework"), withIdemKey("key-oversize"))
	assertStatus(t, rec, http.StatusCreated)
}
