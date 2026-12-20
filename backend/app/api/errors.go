package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// errorEnvelope is the API error body from tech design §8:
// {"error":"machine_code","message":"...","details":{...}}.
type errorEnvelope struct {
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErrorEnvelope(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	writeJSON(w, status, errorEnvelope{Error: code, Message: message, Details: details})
}

// writeError maps service/domain errors to the HTTP error envelope:
//
//   - *services.ValidationError / *core.ValidationError → 400 validation_error
//     with details {"field": ...}
//   - ErrNotFound → 404 not_found
//   - *DeletedRecordError → 409 external_id_deleted
//   - ErrFingerprintMismatch → 409 idempotency_conflict
//   - *OverCloseError → 422 over_closing with requested/available quantities
//     as decimal strings and the matched entries
//   - *EntryHasExitsError → 422 entry_has_exits
//   - *ExitQuantityExceedsEntryError → 422 exit_quantity_exceeds_entry
//   - *EntryQuantityBelowExitsError → 422 entry_quantity_below_exits
//   - anything else → 500 internal_error (detail logged, never returned)
func (h *handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *services.ValidationError
	if errors.As(err, &ve) {
		writeErrorEnvelope(w, http.StatusBadRequest, "validation_error", ve.Message,
			map[string]any{"field": ve.Field})
		return
	}
	var coreVE *core.ValidationError
	if errors.As(err, &coreVE) {
		writeErrorEnvelope(w, http.StatusBadRequest, "validation_error", coreVE.Message,
			map[string]any{"field": coreVE.Field})
		return
	}

	var deleted *services.DeletedRecordError
	if errors.As(err, &deleted) {
		writeErrorEnvelope(w, http.StatusConflict, "external_id_deleted",
			"external_id belongs to a deleted record",
			map[string]any{"entity": deleted.Entity, "external_id": deleted.ExternalID})
		return
	}
	if errors.Is(err, services.ErrFingerprintMismatch) {
		writeErrorEnvelope(w, http.StatusConflict, "idempotency_conflict",
			"external_id was already used with a different request", nil)
		return
	}

	var over *core.OverCloseError
	if errors.As(err, &over) {
		writeErrorEnvelope(w, http.StatusUnprocessableEntity, "over_closing", over.Error(),
			map[string]any{
				"requested_quantity": core.RoundMoney(over.Requested).String(),
				"available_quantity": core.RoundMoney(over.Available).String(),
				"entries":            entriesToJSON(over.Entries),
			})
		return
	}

	var hasExits *services.EntryHasExitsError
	if errors.As(err, &hasExits) {
		writeErrorEnvelope(w, http.StatusUnprocessableEntity, "entry_has_exits", hasExits.Error(),
			map[string]any{"entry_id": hasExits.EntryID, "active_exits": hasExits.ActiveExits})
		return
	}

	var exitExceeds *services.ExitQuantityExceedsEntryError
	if errors.As(err, &exitExceeds) {
		writeErrorEnvelope(w, http.StatusUnprocessableEntity, "exit_quantity_exceeds_entry",
			exitExceeds.Error(),
			map[string]any{
				"exit_id":            exitExceeds.ExitID,
				"entry_id":           exitExceeds.EntryID,
				"requested_quantity": core.RoundMoney(exitExceeds.Requested).String(),
				"available_quantity": core.RoundMoney(exitExceeds.Available).String(),
			})
		return
	}

	var entryBelowExits *services.EntryQuantityBelowExitsError
	if errors.As(err, &entryBelowExits) {
		writeErrorEnvelope(w, http.StatusUnprocessableEntity, "entry_quantity_below_exits",
			entryBelowExits.Error(),
			map[string]any{
				"entry_id":           entryBelowExits.EntryID,
				"requested_quantity": core.RoundMoney(entryBelowExits.Requested).String(),
				"closed_quantity":    core.RoundMoney(entryBelowExits.Closed).String(),
			})
		return
	}

	if errors.Is(err, services.ErrNotFound) {
		writeErrorEnvelope(w, http.StatusNotFound, "not_found", "resource not found", nil)
		return
	}

	ctx := context.Background()
	requestID := ""
	if r != nil {
		ctx = r.Context()
		requestID = middleware.RequestIDFromContext(ctx)
	}
	attrs := []any{"err", err}
	if requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	if r != nil {
		attrs = append(attrs, "method", r.Method, "path", r.URL.Path)
	}
	h.logger.ErrorContext(ctx, "request failed", attrs...)
	writeErrorEnvelope(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
}
