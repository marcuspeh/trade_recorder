// Package store defines the consumer-side persistence contracts used by the
// ledger service and its test-support in-memory implementation.
//
// It depends only on app/core (plus the standard library and decimal) so that
// both app/services and internal/memstore can import it without an import
// cycle, and so production binaries never link the in-memory implementation.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// ErrNotFound is returned (wrapped) when a tracker, entry, exit or cash flow
// does not exist or is soft-deleted (for operations that only act on active
// rows). Test with errors.Is.
var ErrNotFound = errors.New("services: not found")

// TrackerFilter selects trackers for ListTrackers. Nil fields do not filter.
type TrackerFilter struct {
	Mode     *core.Mode
	Archived *bool
}

// EntryFilter filters active entries for ListEntries. Zero fields do not
// filter. Statuses matches any of the listed statuses. From and To bound
// entry_time inclusively.
type EntryFilter struct {
	Statuses []core.EntryStatus
	Symbol   string
	From     *time.Time
	To       *time.Time
}

// AuditFilter filters GetAudit. Zero fields do not filter.
type AuditFilter struct {
	TrackerID  string
	EntityType string
	EntityID   string
}

// Store is the consumer-side persistence boundary used by LedgerService. The
// production implementation wraps the repositories package and
// repositories.WithTrackerTx; tests substitute an in-memory fake that
// implements the same transactional semantics.
//
// Every read method returns active (non-deleted) rows unless documented
// otherwise and returns ErrNotFound when a single row is expected and absent.
type Store interface {
	// WithTx runs fn in a transaction, committing when fn returns nil and
	// rolling back on error or panic.
	WithTx(ctx context.Context, fn func(tx Tx) error) error

	// WithTrackerTx runs fn in a transaction after locking the tracker row
	// with SELECT ... FOR UPDATE, serializing all ledger writes per tracker.
	// It returns ErrNotFound when the tracker does not exist.
	WithTrackerTx(ctx context.Context, trackerID string, fn func(tx Tx, tracker *core.Tracker) error) error

	GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error)
	GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error)
	ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error)

	GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error)
	ListEntriesByTracker(ctx context.Context, trackerID string, filter EntryFilter) ([]core.Entry, error)
	ListHistoryByEntry(ctx context.Context, entryID string) ([]core.EntrySLTPHistory, error)
	ListActiveExitsByEntry(ctx context.Context, entryID string) ([]core.Exit, error)

	GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error)

	GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error)
	ListCashFlowsByTracker(ctx context.Context, trackerID string, from, to *time.Time) ([]core.CashFlow, error)

	ListAudit(ctx context.Context, filter AuditFilter) ([]core.AuditLog, error)
}

// Tx is the transactional half of Store; it is only valid inside the callback
// passed to WithTx / WithTrackerTx.
type Tx interface {
	// Trackers.
	GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error)
	UpsertTracker(ctx context.Context, t core.Tracker) (*core.Tracker, error)
	UpdateTrackerUserFields(ctx context.Context, id string, notes *string, tags []string, archived bool) error
	SetDirtyFrom(ctx context.Context, id string, date core.Date) error

	// Entries.
	GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error)
	GetEntryByExternalID(ctx context.Context, trackerID, externalID string) (*core.Entry, error)
	ListOpenEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error)
	InsertEntry(ctx context.Context, e core.Entry) error
	UpdateEntry(ctx context.Context, e core.Entry) error
	UpdateEntryRemaining(ctx context.Context, id string, remaining decimal.Decimal, status core.EntryStatus) error
	SoftDeleteEntry(ctx context.Context, id string, deletedAt time.Time) error
	InsertHistory(ctx context.Context, h core.EntrySLTPHistory) error
	ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error)

	// Exits.
	GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error)
	ListExitsByEntry(ctx context.Context, entryID string, includeDeleted bool) ([]core.Exit, error)
	ListExitsByExternalID(ctx context.Context, trackerID, externalID string) ([]core.Exit, error)
	InsertExit(ctx context.Context, e core.Exit) error
	UpdateExit(ctx context.Context, e core.Exit) error
	SoftDeleteExit(ctx context.Context, id string, deletedAt time.Time) error

	// Cash flows.
	GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error)
	FindCashFlowByExternalID(ctx context.Context, trackerID, externalID string) (*core.CashFlow, error)
	InsertCashFlow(ctx context.Context, cf core.CashFlow) error
	UpdateCashFlow(ctx context.Context, cf core.CashFlow) error
	SoftDeleteCashFlow(ctx context.Context, id string, deletedAt time.Time) error

	// Audit.
	InsertAudit(ctx context.Context, a core.AuditLog) error
}
