package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

type triggerRecorder struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (r *triggerRecorder) Recompute(_ context.Context, trackerID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, trackerID)
	return r.err
}

func (r *triggerRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *triggerRecorder) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *triggerRecorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

func TestAPIMutationTriggerIsSynchronousBeforeResponse(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	trigger := services.ValuationTriggerFunc(func(_ context.Context, _ string) error {
		close(entered)
		<-release
		return nil
	})
	env := newTestEnvWithLedger(t, func(c *services.Config) { c.Trigger = trigger })

	body, err := json.Marshal(trackerUpsertBody("live", "Sync"))
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/trackers/sync-key", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "framework")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		env.router.ServeHTTP(rec, req)
		close(done)
	}()

	// Wait until the handler is blocked inside the post-commit trigger.
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("trigger was not called")
	}
	// While the trigger is still running the HTTP response must not have been
	// produced.
	select {
	case <-done:
		t.Fatal("response returned before the recompute trigger completed")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not complete after trigger released")
	}
	assertStatus(t, rec, http.StatusCreated)
}

func TestAPITriggerFailureKeepsWriteAndReplaysNoOpsSkipTrigger(t *testing.T) {
	rec := &triggerRecorder{}
	env := newTestEnvWithLedger(t, func(c *services.Config) { c.Trigger = rec })

	// Tracker create triggers recompute.
	createRec := env.do(http.MethodPut, "/api/v1/trackers/trigger-key", trackerUpsertBody("live", "Trigger"), withActor("framework"))
	assertStatus(t, createRec, http.StatusCreated)
	trackerID := assertStringField(t, decodeObject(t, createRec), "id")
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after tracker create = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)

	// Entry create triggers recompute; external_id replay does not.
	entryBody := map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"external_id": "ext-entry-1",
	}
	rec.reset()
	createEntryRec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, createEntryRec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, createEntryRec), "id")
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after entry create = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)

	replayRec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, replayRec, http.StatusOK)
	if got := rec.count(); got != 1 {
		t.Fatalf("replay triggered recompute: calls = %d, want 1", got)
	}
	if replayID := assertStringField(t, decodeObject(t, replayRec), "id"); replayID != entryID {
		t.Fatalf("replay id = %s, want %s", replayID, entryID)
	}

	// Notes-only entry patch and a no-op price patch do not trigger.
	notesRec := env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"notes": "hello"}, withActor("ui"))
	assertStatus(t, notesRec, http.StatusOK)
	if got := rec.count(); got != 1 {
		t.Fatalf("notes-only entry patch triggered recompute: calls = %d, want 1", got)
	}

	// Price change triggers recompute and moves the dirty marker.
	priceRec := env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"price": 105}, withActor("ui"))
	assertStatus(t, priceRec, http.StatusOK)
	if got := rec.count(); got != 2 {
		t.Fatalf("price patch trigger calls = %d, want 2", got)
	}
	env.store.ResetSetup(false, trackerID)
	noopRec := env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"price": 105}, withActor("ui"))
	assertStatus(t, noopRec, http.StatusOK)
	if got := rec.count(); got != 2 {
		t.Fatalf("no-op entry patch triggered recompute: calls = %d, want 2", got)
	}

	// Exit notes-only patch sets dirty and triggers per the M1-09 exit patch
	// behavior.
	rec.reset()
	exitRec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       110,
		"executed_at": fmtTime(tExit1),
		"entry_id":    entryID,
		"reason":      "MANUAL",
	}, withActor("ui"))
	assertStatus(t, exitRec, http.StatusCreated)
	allocations := asSlice(t, decodeObject(t, exitRec)["allocations"], "allocations")
	exitID := assertStringField(t, asMap(t, allocations[0], "allocation"), "id")
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after exit create = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)
	exitNotesRec := env.do(http.MethodPatch, "/api/v1/exits/"+exitID, map[string]any{"notes": "be"}, withActor("ui"))
	assertStatus(t, exitNotesRec, http.StatusOK)
	if got := rec.count(); got != 2 {
		t.Fatalf("exit notes patch trigger calls = %d, want 2", got)
	}
	env.store.ResetSetup(false, trackerID)

	// Cash-flow external_id replay does not trigger.
	rec.reset()
	cfBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      1000,
		"occurred_at": fmtTime(time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)),
		"external_id": "ext-cf-1",
	}
	cfRec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody, withActor("framework"))
	assertStatus(t, cfRec, http.StatusCreated)
	cfID := assertStringField(t, decodeObject(t, cfRec), "id")
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after cash flow create = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)
	cfReplay := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody, withActor("framework"))
	assertStatus(t, cfReplay, http.StatusOK)
	if got := rec.count(); got != 1 {
		t.Fatalf("cash flow replay triggered recompute: calls = %d, want 1", got)
	}

	// Trigger failure does not fail the HTTP response; the write commits and
	// the dirty marker remains, so the tracker detail reports recompute_pending
	// and stale.
	rec.setErr(errors.New("market-data unavailable"))
	rec.reset()
	failRec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type":        "DEPOSIT",
		"amount":      50,
		"occurred_at": fmtTime(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)),
	}, withActor("ui"))
	assertStatus(t, failRec, http.StatusCreated)
	failCFID := assertStringField(t, decodeObject(t, failRec), "id")
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after failing recompute = %d, want 1", got)
	}
	detailRec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, detailRec, http.StatusOK)
	detail := decodeObject(t, detailRec)
	assertBool(t, detail, "recompute_pending", true)
	assertBool(t, detail, "stale", true)
	listRec := env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows", nil)
	assertStatus(t, listRec, http.StatusOK)
	cfs := asSlice(t, decodeObject(t, listRec)["cash_flows"], "cash_flows")
	foundExisting, foundFailed := false, false
	for _, raw := range cfs {
		switch assertStringField(t, asMap(t, raw, "cash flow"), "id") {
		case cfID:
			foundExisting = true
		case failCFID:
			foundFailed = true
		}
	}
	if !foundExisting || !foundFailed {
		t.Fatalf("cash flows after trigger failure: existing=%v failed-write=%v (ids %s, %s)", foundExisting, foundFailed, cfID, failCFID)
	}
	// The failed trigger is retried later via delete (same write/trigger path).
	rec.setErr(nil)
	rec.reset()
	delRec := env.do(http.MethodDelete, "/api/v1/cash-flows/"+failCFID, nil, withActor("ui"))
	assertStatus(t, delRec, http.StatusNoContent)
	if got := rec.count(); got != 1 {
		t.Fatalf("trigger calls after delete retry = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)

	// Tracker upsert range change triggers; same-range upsert does not.
	rec.reset()
	sameRec := env.do(http.MethodPut, "/api/v1/trackers/trigger-key", trackerUpsertBody("live", "Trigger"), withActor("framework"))
	assertStatus(t, sameRec, http.StatusOK)
	if got := rec.count(); got != 0 {
		t.Fatalf("same-range tracker upsert triggered recompute: calls = %d, want 0", got)
	}
	rangeBody := trackerUpsertBody("live", "Trigger")
	rangeBody["started_at"] = fmtTime(tStarted.Add(-24 * time.Hour))
	rangeRec := env.do(http.MethodPut, "/api/v1/trackers/trigger-key", rangeBody, withActor("framework"))
	assertStatus(t, rangeRec, http.StatusOK)
	if got := rec.count(); got != 1 {
		t.Fatalf("range-change tracker upsert trigger calls = %d, want 1", got)
	}
	env.store.ResetSetup(false, trackerID)
}
