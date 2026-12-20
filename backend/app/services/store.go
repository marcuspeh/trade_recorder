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
)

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
// event timestamp. M1-09 uses the injected New York calendar date; M2-03
// replaces the default with the full §6.1 close-aware rule (trading day and
// session_close_utc, after-hours/weekend → next trading day).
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

// DefaultEffectiveDate returns the America/New_York calendar date of ts.
// It is the M1-09 placeholder for design §6.1: it does not yet account for
// trading days/session close (weekends and after-hours events are not moved to
// the next session), which M2-03 will add once market_days is available.
func DefaultEffectiveDate(ts time.Time) core.Date {
	return core.Date(ts.In(loadNewYork()).Format(core.DateLayout))
}

// --- valuation recompute hook ---

// ValuationTrigger is called synchronously after a ledger/cash-flow mutation
// commits and sets the tracker's dirty marker. M2-08 wires the real valuation
// service here; nil is a no-op for M1.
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
