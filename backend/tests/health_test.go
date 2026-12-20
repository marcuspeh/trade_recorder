package tests

import (
	"errors"
	"net/http"
	"testing"
)

func TestHealthReadyAndMiddlewareChain(t *testing.T) {
	env := newTestEnv(t)

	// /healthz is liveness only: 200 even when the DB ping fails.
	rec := env.do(http.MethodGet, "/healthz", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContentTypeJSON(t, rec)
	assertString(t, decodeObject(t, rec), "status", "ok")

	env.pinger.SetErr(errors.New("db down"))
	rec = env.do(http.MethodGet, "/healthz", nil)
	assertStatus(t, rec, http.StatusOK)

	// /readyz pings MySQL and returns 503 with the error envelope on failure.
	rec = env.do(http.MethodGet, "/readyz", nil)
	requireErrorEnvelope(t, rec, http.StatusServiceUnavailable, "not_ready")
	if env.pinger.Calls() == 0 {
		t.Fatal("readyz did not ping the database")
	}

	env.pinger.SetErr(nil)
	callsBefore := env.pinger.Calls()
	rec = env.do(http.MethodGet, "/readyz", nil)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "status", "ready")
	if env.pinger.Calls() != callsBefore+1 {
		t.Fatalf("readyz ping calls = %d, want %d", env.pinger.Calls(), callsBefore+1)
	}

	// RequestID middleware echoes inbound X-Request-ID or generates one.
	rec = env.do(http.MethodGet, "/healthz", nil, withRequestID("req-123"))
	if got := rec.Header().Get("X-Request-ID"); got != "req-123" {
		t.Fatalf("X-Request-ID = %q, want req-123", got)
	}
	rec = env.do(http.MethodGet, "/healthz", nil)
	if got := rec.Header().Get("X-Request-ID"); got == "" {
		t.Fatal("X-Request-ID not generated")
	}

	// Actor middleware rejects unknown X-Actor fail-fast with the envelope.
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil, withActor("robot"))
	errEnv := requireErrorEnvelope(t, rec, http.StatusBadRequest, "invalid_actor")
	details := requireDetails(t, errEnv)
	assertString(t, details, "actor", "robot")

	// Default actor is api; X-Actor is case-insensitive and recorded in audit.
	rec = env.do(http.MethodPut, "/api/v1/trackers/actor-key", trackerUpsertBody("live", "Actor Tracker"))
	assertStatus(t, rec, http.StatusCreated)
	trackerID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPatch, "/api/v1/trackers/"+trackerID, map[string]any{"notes": "by ui"}, withActor("UI"))
	assertStatus(t, rec, http.StatusOK)

	rec = env.do(http.MethodGet, "/api/v1/audit?entity_type=tracker&entity_id="+trackerID, nil)
	assertStatus(t, rec, http.StatusOK)
	audits := asSlice(t, decodeObject(t, rec)["audit"], "audit")
	if len(audits) != 2 {
		t.Fatalf("audits = %d, want 2", len(audits))
	}
	assertString(t, asMap(t, audits[0], "audit"), "actor", "api")
	assertString(t, asMap(t, audits[1], "audit"), "actor", "ui")
}
