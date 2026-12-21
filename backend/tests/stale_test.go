package tests

import (
	"errors"
	"net/http"
	"testing"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestTrackerStaleIndicatorFields(t *testing.T) {
	provider := &fakeLastSession{date: "2026-12-18"}
	env := newTestEnv(t, withLastSession(provider))

	// Live tracker with pending recompute: expected session known, stale true.
	rec := env.do(http.MethodPut, "/api/v1/trackers/stale-live", trackerUpsertBody("live", "Live"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	detail := decodeObject(t, rec)
	trackerID := assertStringField(t, detail, "id")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertNull(t, detail, "last_valued_date")
	assertBool(t, detail, "recompute_pending", true)
	assertBool(t, detail, "stale", true)

	env.store.ResetSetup(false, trackerID)

	// Clean but never valued: last_valued_date null is behind expected.
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertNull(t, detail, "last_valued_date")
	assertBool(t, detail, "recompute_pending", false)
	assertBool(t, detail, "stale", true)

	// Valued behind expected session: stale.
	env.daily.Set(trackerID, core.DailyRow{TradeDate: "2026-12-17", Equity: mustDec(t, "100")})
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertString(t, detail, "last_valued_date", "2026-12-17")
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "stale", true)

	// Valued through expected session: not stale.
	env.daily.Set(trackerID,
		core.DailyRow{TradeDate: "2026-12-17", Equity: mustDec(t, "100")},
		core.DailyRow{TradeDate: "2026-12-18", Equity: mustDec(t, "101")},
	)
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertString(t, detail, "expected_last_session", "2026-12-18")
	assertBool(t, detail, "recompute_pending", false)
	assertBool(t, detail, "stale", false)

	// List summary carries the same stale metadata (provider called once per
	// request, not once per tracker).
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	list := asSlice(t, decodeObject(t, rec)["trackers"], "trackers")
	summary := findTrackerByID(t, list, trackerID)
	assertString(t, summary, "expected_last_session", "2026-12-18")
	assertBool(t, summary, "stale", false)

	// Provider failure is non-fatal: the detail still loads with null
	// expected_last_session, and stale falls back to recompute_pending.
	provider.Set("", errors.New("market-data unavailable"))
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertNull(t, detail, "expected_last_session")
	assertBool(t, detail, "stale", false)
	env.store.ResetSetup(false, trackerID)
	// Re-dirty via a mutation? Simpler: verify pending still marks stale with
	// provider failure by creating a fresh tracker.
	rec = env.do(http.MethodPut, "/api/v1/trackers/stale-live-2", trackerUpsertBody("live", "Live 2"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	detail = decodeObject(t, rec)
	assertNull(t, detail, "expected_last_session")
	assertBool(t, detail, "recompute_pending", true)
	assertBool(t, detail, "stale", true)

	// Backtest trackers are compared to ended_at, not the live session:
	// expected_last_session is null and stale reflects recompute_pending only.
	provider.Set("2026-12-18", nil)
	rec = env.do(http.MethodPut, "/api/v1/trackers/stale-backtest", trackerUpsertBody("backtest", "Backtest"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	bt := decodeObject(t, rec)
	btID := assertStringField(t, bt, "id")
	assertNull(t, bt, "expected_last_session")
	assertBool(t, bt, "recompute_pending", true)
	assertBool(t, bt, "stale", true)
	env.store.ResetSetup(false, btID)
	env.daily.Set(btID, core.DailyRow{TradeDate: "2026-12-01", Equity: mustDec(t, "100")})
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+btID, nil)
	assertStatus(t, rec, http.StatusOK)
	bt = decodeObject(t, rec)
	assertNull(t, bt, "expected_last_session")
	assertBool(t, bt, "stale", false)

	// Archived live trackers are frozen and skipped by the daily job, so they
	// are not compared to the live session either.
	rec = env.do(http.MethodPut, "/api/v1/trackers/stale-archived", trackerUpsertBody("live", "Archived"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	archivedID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+archivedID, map[string]any{"archived": true}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	env.store.ResetSetup(false, archivedID)
	env.daily.Set(archivedID, core.DailyRow{TradeDate: "2026-12-01", Equity: mustDec(t, "100")})
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+archivedID, nil)
	assertStatus(t, rec, http.StatusOK)
	archived := decodeObject(t, rec)
	assertBool(t, archived, "archived", true)
	assertNull(t, archived, "expected_last_session")
	assertBool(t, archived, "stale", false)
}

func TestTrackerStaleIndicatorWithoutProvider(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(http.MethodPut, "/api/v1/trackers/no-provider", trackerUpsertBody("live", "No Provider"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	detail := decodeObject(t, rec)
	id := assertStringField(t, detail, "id")
	assertNull(t, detail, "expected_last_session")
	assertBool(t, detail, "stale", true) // recompute pending
	assertBool(t, detail, "recompute_pending", true)

	env.store.ResetSetup(false, id)
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+id, nil)
	assertStatus(t, rec, http.StatusOK)
	detail = decodeObject(t, rec)
	assertNull(t, detail, "expected_last_session")
	assertBool(t, detail, "stale", false)
}

func TestTrackerStaleIndicatorResolvesProviderLazily(t *testing.T) {
	provider := &fakeLastSession{date: "2026-12-18"}
	env := newTestEnv(t, withLastSession(provider))

	// Backtest tracker create (detail response) needs no live session lookup.
	rec := env.do(http.MethodPut, "/api/v1/trackers/lazy-bt", trackerUpsertBody("backtest", "BT"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	bt := decodeObject(t, rec)
	assertNull(t, bt, "expected_last_session")
	if got := provider.Calls(); got != 0 {
		t.Fatalf("provider calls for backtest create = %d, want 0", got)
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+assertStringField(t, bt, "id"), nil)
	assertStatus(t, rec, http.StatusOK)
	if got := provider.Calls(); got != 0 {
		t.Fatalf("provider calls for backtest detail = %d, want 0", got)
	}

	// Live tracker create resolves once for its detail response.
	rec = env.do(http.MethodPut, "/api/v1/trackers/lazy-live", trackerUpsertBody("live", "Live"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	liveID := assertStringField(t, decodeObject(t, rec), "id")
	if got := provider.Calls(); got != 1 {
		t.Fatalf("provider calls for live create = %d, want 1", got)
	}

	// Archiving the live tracker makes it ineligible; PATCH detail, GET detail
	// and a list containing only archived/backtest trackers must not resolve.
	provider.ResetCalls()
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+liveID, map[string]any{"archived": true}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+liveID, nil)
	assertStatus(t, rec, http.StatusOK)
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	if got := provider.Calls(); got != 0 {
		t.Fatalf("provider calls for archived-only requests = %d, want 0", got)
	}

	// With one live non-archived tracker in the list, the provider resolves
	// exactly once per list request.
	rec = env.do(http.MethodPut, "/api/v1/trackers/lazy-live-2", trackerUpsertBody("live", "Live 2"), withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	provider.ResetCalls()
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	if got := provider.Calls(); got != 1 {
		t.Fatalf("provider calls for list with one live tracker = %d, want 1", got)
	}
}
