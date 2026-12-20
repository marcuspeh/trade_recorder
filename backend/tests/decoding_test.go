package tests

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestDecodingFlexibilityAndExactNumbers verifies that decimal fields accept
// JSON numbers and numeric strings without float64 loss, timestamps accept
// RFC3339 with offsets and normalize to UTC, and malformed decimals/timestamps
// are rejected with field-level validation errors.
func TestDecodingFlexibilityAndExactNumbers(t *testing.T) {
	env := newTestEnv(t)
	trackerID := env.createTracker("decoding")
	entryPath := "/api/v1/trackers/" + trackerID + "/entries"

	rawBody := `{
		"symbol": "aapl",
		"side": "LONG",
		"quantity": "10.123456",
		"price": 12345678901234.123456,
		"commission": "0.5",
		"executed_at": "2026-12-10T10:30:00-05:00"
	}`
	rec := env.do(http.MethodPost, entryPath, rawBody, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	assertContentTypeJSON(t, rec)
	entry := decodeObject(t, rec)
	assertString(t, entry, "symbol", "AAPL")
	assertNum(t, entry, "quantity", "10.123456")
	assertNum(t, entry, "remaining_quantity", "10.123456")
	assertNum(t, entry, "entry_price", "12345678901234.123456")
	assertNum(t, entry, "commission", "0.5")
	assertString(t, entry, "entry_time", "2026-12-10T15:30:00Z")
	assertNull(t, entry, "planned_rr")
	ws := asSlice(t, entry["warnings"], "warnings")
	if len(ws) != 2 || ws[0] != "MISSING_SL" || ws[1] != "MISSING_TP" {
		t.Fatalf("warnings = %#v, want [MISSING_SL MISSING_TP]", ws)
	}

	// Amounts round half-up to 6 dp at the persistence/wire boundary.
	rec = env.do(http.MethodPost, entryPath, map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    json.Number("1.23456789"),
		"price":       2,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	assertNum(t, decodeObject(t, rec), "quantity", "1.234568")

	// Malformed decimal string.
	rec = env.do(http.MethodPost, entryPath, map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    "1,000",
		"price":       2,
		"executed_at": fmtTime(tEntryTime),
	})
	requireValidationError(t, rec, "quantity")

	// Timestamp without timezone is rejected.
	rec = env.do(http.MethodPost, entryPath, `{
		"symbol": "AAPL",
		"side": "LONG",
		"quantity": 1,
		"price": 2,
		"executed_at": "2026-12-10 10:30:00"
	}`)
	requireValidationError(t, rec, "executed_at")

	// Non-string timestamp token is rejected.
	rec = env.do(http.MethodPost, entryPath, map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    1,
		"price":       2,
		"executed_at": 12345,
	})
	requireValidationError(t, rec, "executed_at")
}
