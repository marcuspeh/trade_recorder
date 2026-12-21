package services

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	ledgerstore "github.com/marcuspeh/trade_recorder/backend/internal/store"
)

// Store, Tx and the list filters are defined in internal/store so the
// service and the test-only in-memory implementation can share the same
// interfaces without importing each other. These aliases keep the existing
// services package API unchanged.
type (
	Store         = ledgerstore.Store
	Tx            = ledgerstore.Tx
	TrackerFilter = ledgerstore.TrackerFilter
	EntryFilter   = ledgerstore.EntryFilter
	AuditFilter   = ledgerstore.AuditFilter
)

// ErrNotFound is returned (wrapped) when a tracker, entry, exit or cash flow
// does not exist or is soft-deleted (for operations that only act on active
// rows). Test with errors.Is.
var ErrNotFound = ledgerstore.ErrNotFound

// NewStore returns the production Store backed by the repositories package.
// db is typically *sql.DB (or *sql.Tx for tests).
func NewStore(db repositories.DB) Store {
	return &sqlStore{db: db}
}

type sqlStore struct {
	db repositories.DB
}

type sqlTx struct {
	tx *sql.Tx
}

func storeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, repositories.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func (s *sqlStore) WithTx(ctx context.Context, fn func(tx Tx) error) error {
	return repositories.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		return fn(&sqlTx{tx: tx})
	})
}

func (s *sqlStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx Tx, tracker *core.Tracker) error) error {
	err := repositories.WithTrackerTx(ctx, s.db, trackerID, func(tx *sql.Tx, tracker *core.Tracker) error {
		return fn(&sqlTx{tx: tx}, tracker)
	})
	return storeErr(err)
}

func (s *sqlStore) GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := repositories.NewTrackerRepo(s.db).GetByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return t, nil
}

func (s *sqlStore) GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error) {
	t, err := repositories.NewTrackerRepo(s.db).GetByKey(ctx, key)
	if err != nil {
		return nil, storeErr(err)
	}
	return t, nil
}

func (s *sqlStore) ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	ts, err := repositories.NewTrackerRepo(s.db).List(ctx, repositories.TrackerFilter{
		Mode:     filter.Mode,
		Archived: filter.Archived,
	})
	if err != nil {
		return nil, err
	}
	return ts, nil
}

func (s *sqlStore) GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error) {
	e, err := repositories.NewEntryRepo(s.db).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return e, nil
}

func (s *sqlStore) ListEntriesByTracker(ctx context.Context, trackerID string, filter EntryFilter) ([]core.Entry, error) {
	es, err := repositories.NewEntryRepo(s.db).ListByTracker(ctx, trackerID, toRepoEntryFilter(filter))
	if err != nil {
		return nil, err
	}
	return es, nil
}

func (s *sqlStore) ListHistoryByEntry(ctx context.Context, entryID string) ([]core.EntrySLTPHistory, error) {
	hs, err := repositories.NewEntryRepo(s.db).ListHistoryByEntry(ctx, entryID)
	if err != nil {
		return nil, err
	}
	return hs, nil
}

func (s *sqlStore) ListActiveExitsByEntry(ctx context.Context, entryID string) ([]core.Exit, error) {
	es, err := repositories.NewExitRepo(s.db).ListActiveByEntry(ctx, entryID)
	if err != nil {
		return nil, err
	}
	return es, nil
}

func (s *sqlStore) GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error) {
	e, err := repositories.NewExitRepo(s.db).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return e, nil
}

func (s *sqlStore) GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, err := repositories.NewCashFlowRepo(s.db).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return cf, nil
}

func (s *sqlStore) ListCashFlowsByTracker(ctx context.Context, trackerID string, from, to *time.Time) ([]core.CashFlow, error) {
	cfs, err := repositories.NewCashFlowRepo(s.db).ListByTracker(ctx, trackerID, from, to)
	if err != nil {
		return nil, err
	}
	return cfs, nil
}

func (s *sqlStore) ListAudit(ctx context.Context, filter AuditFilter) ([]core.AuditLog, error) {
	as, err := repositories.NewAuditRepo(s.db).List(ctx, repositories.AuditFilter{
		TrackerID:  filter.TrackerID,
		EntityType: filter.EntityType,
		EntityID:   filter.EntityID,
	})
	if err != nil {
		return nil, err
	}
	return as, nil
}

func toRepoEntryFilter(f EntryFilter) repositories.EntryFilter {
	return repositories.EntryFilter{
		Statuses: f.Statuses,
		Symbol:   f.Symbol,
		From:     f.From,
		To:       f.To,
	}
}

// --- sqlTx: each method builds a repository on the transaction ---

func (t *sqlTx) GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error) {
	tr, err := repositories.NewTrackerRepo(t.tx).GetByKey(ctx, key)
	if err != nil {
		return nil, storeErr(err)
	}
	return tr, nil
}

func (t *sqlTx) UpsertTracker(ctx context.Context, tr core.Tracker) (*core.Tracker, error) {
	out, err := repositories.NewTrackerRepo(t.tx).Upsert(ctx, tr)
	if err != nil {
		return nil, storeErr(err)
	}
	return out, nil
}

func (t *sqlTx) UpdateTrackerUserFields(ctx context.Context, id string, notes *string, tags []string, archived bool) error {
	return repositories.NewTrackerRepo(t.tx).UpdateUserFields(ctx, id, notes, tags, archived)
}

func (t *sqlTx) SetDirtyFrom(ctx context.Context, id string, date core.Date) error {
	return repositories.NewTrackerRepo(t.tx).SetDirtyFrom(ctx, id, date)
}

func (t *sqlTx) GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error) {
	e, err := repositories.NewEntryRepo(t.tx).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return e, nil
}

func (t *sqlTx) GetEntryByExternalID(ctx context.Context, trackerID, externalID string) (*core.Entry, error) {
	e, err := repositories.NewEntryRepo(t.tx).GetByExternalID(ctx, trackerID, externalID)
	if err != nil {
		return nil, storeErr(err)
	}
	return e, nil
}

func (t *sqlTx) ListOpenEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	es, err := repositories.NewEntryRepo(t.tx).ListOpenByTracker(ctx, trackerID)
	if err != nil {
		return nil, err
	}
	return es, nil
}

func (t *sqlTx) InsertEntry(ctx context.Context, e core.Entry) error {
	return repositories.NewEntryRepo(t.tx).Insert(ctx, e)
}

func (t *sqlTx) UpdateEntry(ctx context.Context, e core.Entry) error {
	return repositories.NewEntryRepo(t.tx).Update(ctx, e)
}

func (t *sqlTx) UpdateEntryRemaining(ctx context.Context, id string, remaining decimal.Decimal, status core.EntryStatus) error {
	return repositories.NewEntryRepo(t.tx).UpdateRemaining(ctx, id, remaining, status)
}

func (t *sqlTx) SoftDeleteEntry(ctx context.Context, id string, deletedAt time.Time) error {
	return storeErr(repositories.NewEntryRepo(t.tx).SoftDelete(ctx, id, deletedAt))
}

func (t *sqlTx) InsertHistory(ctx context.Context, h core.EntrySLTPHistory) error {
	return repositories.NewEntryRepo(t.tx).InsertHistory(ctx, h)
}

func (t *sqlTx) ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	hs, err := repositories.NewEntryRepo(t.tx).ListHistoryByEntries(ctx, entryIDs)
	if err != nil {
		return nil, err
	}
	return hs, nil
}

func (t *sqlTx) GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error) {
	e, err := repositories.NewExitRepo(t.tx).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return e, nil
}

func (t *sqlTx) ListExitsByEntry(ctx context.Context, entryID string, includeDeleted bool) ([]core.Exit, error) {
	es, err := repositories.NewExitRepo(t.tx).ListByEntry(ctx, entryID, includeDeleted)
	if err != nil {
		return nil, err
	}
	return es, nil
}

func (t *sqlTx) ListExitsByExternalID(ctx context.Context, trackerID, externalID string) ([]core.Exit, error) {
	es, err := repositories.NewExitRepo(t.tx).FindByExternalID(ctx, trackerID, externalID)
	if err != nil {
		return nil, err
	}
	return es, nil
}

func (t *sqlTx) InsertExit(ctx context.Context, e core.Exit) error {
	return repositories.NewExitRepo(t.tx).Insert(ctx, e)
}

func (t *sqlTx) UpdateExit(ctx context.Context, e core.Exit) error {
	return repositories.NewExitRepo(t.tx).Update(ctx, e)
}

func (t *sqlTx) SoftDeleteExit(ctx context.Context, id string, deletedAt time.Time) error {
	return storeErr(repositories.NewExitRepo(t.tx).SoftDelete(ctx, id, deletedAt))
}

func (t *sqlTx) GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, err := repositories.NewCashFlowRepo(t.tx).GetActiveByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return cf, nil
}

func (t *sqlTx) FindCashFlowByExternalID(ctx context.Context, trackerID, externalID string) (*core.CashFlow, error) {
	cf, err := repositories.NewCashFlowRepo(t.tx).FindByExternalID(ctx, trackerID, externalID)
	if err != nil {
		return nil, storeErr(err)
	}
	return cf, nil
}

func (t *sqlTx) InsertCashFlow(ctx context.Context, cf core.CashFlow) error {
	return repositories.NewCashFlowRepo(t.tx).Insert(ctx, cf)
}

func (t *sqlTx) UpdateCashFlow(ctx context.Context, cf core.CashFlow) error {
	return repositories.NewCashFlowRepo(t.tx).Update(ctx, cf)
}

func (t *sqlTx) SoftDeleteCashFlow(ctx context.Context, id string, deletedAt time.Time) error {
	return storeErr(repositories.NewCashFlowRepo(t.tx).SoftDelete(ctx, id, deletedAt))
}

func (t *sqlTx) InsertAudit(ctx context.Context, a core.AuditLog) error {
	return repositories.NewAuditRepo(t.tx).Insert(ctx, a)
}

// --- effective trade date seam ---

// EffectiveDateFunc assigns an effective trade date (design §6.1) to a ledger
// event timestamp. Production wires the calendar-aware rule through
// CachedEffectiveDate / CalendarEffectiveDate; DefaultEffectiveDate is the
// New York calendar date fallback and a simple seam for tests.
type EffectiveDateFunc func(ts time.Time) core.Date

var (
	newYorkOnce sync.Once
	newYorkLoc  *time.Location
)

func loadNewYork() *time.Location {
	newYorkOnce.Do(func() {
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			// Embedded time/tzdata makes this unreachable; UTC is a safe
			// DST-independent fallback rather than a fixed wrong offset.
			loc = time.UTC
		}
		newYorkLoc = loc
	})
	return newYorkLoc
}

// NewYorkLocation returns the cached America/New_York location (falling back
// to UTC only if zoneinfo is unavailable), for converting timestamps to the
// New York calendar date used by date-only values and range filters.
func NewYorkLocation() *time.Location {
	return loadNewYork()
}

// DefaultEffectiveDate returns the America/New_York calendar date of ts.
// It is the fallback for the calendar-aware §6.1 rule when the trading
// calendar is unavailable (and a simple seam for tests): it never moves a
// timestamp forward, so it is always on or before the true effective date and
// remains safe for the dirty marker's LEAST semantics.
func DefaultEffectiveDate(ts time.Time) core.Date {
	return core.Date(ts.In(loadNewYork()).Format(core.DateLayout))
}

// --- valuation recompute hook ---

// ValuationTrigger is called synchronously after a ledger/cash-flow mutation
// commits and sets the tracker's dirty marker. The production wiring passes
// *ValuationService; nil is a no-op for tests.
type ValuationTrigger interface {
	Recompute(ctx context.Context, trackerID string) error
}

// ValuationTriggerFunc adapts a function to ValuationTrigger.
type ValuationTriggerFunc func(ctx context.Context, trackerID string) error

// Recompute implements ValuationTrigger.
func (f ValuationTriggerFunc) Recompute(ctx context.Context, trackerID string) error {
	return f(ctx, trackerID)
}

var _ Store = (*sqlStore)(nil)
var _ Tx = (*sqlTx)(nil)
