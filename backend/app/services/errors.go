package services

import (
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// Error taxonomy for the ledger service. The API layer (M1-11) maps these to
// HTTP responses:
//
//   - ErrNotFound → 404
//   - *ValidationError → 400
//   - *DeletedRecordError / ErrFingerprintMismatch → 409
//   - *OverCloseError (alias of core.OverCloseError) → 422
//   - *EntryHasExitsError / *ExitQuantityExceedsEntryError /
//     *EntryQuantityBelowExitsError → 422
//
// Unexpected errors (database/IO) are returned as-is and map to 500.

// ErrNotFound is returned (wrapped) when a tracker, entry, exit or cash flow
// does not exist or is soft-deleted (for operations that only act on active
// rows). Test with errors.Is.
var ErrNotFound = errors.New("services: not found")

// ErrFingerprintMismatch is returned when a POST with an external_id matches an
// active existing record but the request's economically relevant normalized
// fields differ from the stored record. Test with errors.Is → 409.
var ErrFingerprintMismatch = errors.New("services: external_id fingerprint mismatch")

// ValidationError reports invalid input so the API can return 400 with
// field-level details. Core validation errors are converted to this type.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

func validationError(field, message string) *ValidationError {
	return &ValidationError{Field: field, Message: message}
}

// DeletedRecordError is returned when a create request carries an external_id
// that belongs to a soft-deleted record. Retries must not silently resurrect a
// deleted fill; the API maps this to 409 with
// {"error":"external_id belongs to a deleted record"}.
type DeletedRecordError struct {
	Entity     string
	ExternalID string
}

func (e *DeletedRecordError) Error() string {
	return "external_id belongs to a deleted record"
}

// OverCloseError is the typed 422 error for an exit fill whose quantity
// exceeds the remaining quantity of the matched entries. It carries the
// requested quantity, the available quantity and the matched open entries.
type OverCloseError = core.OverCloseError

// EntryHasExitsError is returned by DeleteEntry when the entry still has
// active exit allocations. The API maps it to 422 (business-rule violation).
type EntryHasExitsError struct {
	EntryID     string
	ActiveExits int
}

func (e *EntryHasExitsError) Error() string {
	return fmt.Sprintf("entry %s has %d active exit(s) and cannot be deleted", e.EntryID, e.ActiveExits)
}

// ExitQuantityExceedsEntryError is returned by PatchExit when the new exit
// quantity would make the sum of an entry's active exit quantities exceed the
// entry's original quantity. Available is the maximum quantity the exit may
// have (entry.quantity minus the entry's other active exit quantities). The
// API maps it to 422 with available_quantity = Available.
type ExitQuantityExceedsEntryError struct {
	ExitID    string
	EntryID   string
	Requested decimal.Decimal
	Available decimal.Decimal
}

func (e *ExitQuantityExceedsEntryError) Error() string {
	return fmt.Sprintf("exit quantity %s exceeds available %s for entry %s", e.Requested, e.Available, e.EntryID)
}

// EntryQuantityBelowExitsError is returned by PatchEntry when the corrected
// entry quantity is less than the quantity already closed by active exits.
// Closed is the sum of active exit quantities (the minimum allowed quantity).
// The API maps it to 422.
type EntryQuantityBelowExitsError struct {
	EntryID   string
	Requested decimal.Decimal
	Closed    decimal.Decimal
}

func (e *EntryQuantityBelowExitsError) Error() string {
	return fmt.Sprintf("entry quantity %s is below closed quantity %s", e.Requested, e.Closed)
}

// mapCoreError converts core validation errors into the service's
// ValidationError so callers only need to know one error type. Other errors
// (including *core.OverCloseError) are returned unchanged.
func mapCoreError(err error) error {
	if err == nil {
		return nil
	}
	var ve *core.ValidationError
	if errors.As(err, &ve) {
		return &ValidationError{Field: ve.Field, Message: ve.Message}
	}
	return err
}

// wrapNotFound adds context to ErrNotFound while keeping errors.Is working.
func wrapNotFound(err error, entity, id string) error {
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s %s", ErrNotFound, entity, id)
	}
	return err
}
