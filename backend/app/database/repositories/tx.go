// Package repositories contains hand-written SQL queries for each table group.
//
// Every repository is constructed with a Querier — either *sql.DB or *sql.Tx —
// so the same methods work inside and outside a transaction. Services use
// WithTx for multi-statement transactions and WithTrackerTx for ledger writes,
// which locks the tracker row with SELECT ... FOR UPDATE to serialize writes
// per tracker.
//
// Rows are scanned with the helpers in database/models: MySQL DECIMAL values
// are scanned as strings and parsed with core.ParseDecimal, enums are cast to
// their core types, JSON fields are decoded to []string or kept as
// json.RawMessage, and timestamps are normalized to UTC.
//
// Soft-deleted rows (deleted_at IS NOT NULL) are excluded from every read
// query unless the method is documented to include them (GetByID,
// GetByExternalID, FindByExternalID, the includeDeleted flags, and
// GetByIDIncludingDeleted-style existence checks used for 409 responses).
package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// ErrNotFound is returned (wrapped) when a query expected one row and found
// none. Callers test it with errors.Is.
var ErrNotFound = errors.New("repositories: not found")

// Querier is the subset of *sql.DB and *sql.Tx used by repositories.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DB is the subset of *sql.DB needed to begin transactions.
type DB interface {
	Querier
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// WithTx runs fn in a transaction. It commits when fn returns nil and rolls
// back when fn returns an error or panics; a panic is re-raised after the
// rollback so the caller sees the original failure.
func WithTx(ctx context.Context, db DB, fn func(tx *sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repositories: begin tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("repositories: commit tx: %w", err)
	}
	return nil
}

// WithTrackerTx runs fn in a transaction after locking the tracker row with
// SELECT ... FOR UPDATE. This serializes every ledger write for one tracker.
// It returns an error wrapping ErrNotFound when the tracker does not exist.
func WithTrackerTx(ctx context.Context, db DB, trackerID string, fn func(tx *sql.Tx, tracker *core.Tracker) error) error {
	return WithTx(ctx, db, func(tx *sql.Tx) error {
		tracker, err := NewTrackerRepo(tx).LockForUpdate(ctx, trackerID)
		if err != nil {
			return err
		}
		return fn(tx, tracker)
	})
}

// mapNotFound converts sql.ErrNoRows into a wrapped ErrNotFound naming what
// was looked up; other errors are returned unchanged.
func mapNotFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}
