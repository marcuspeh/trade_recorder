package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// ValuationService rebuilds tracker_daily from the ledger (design §6.4).
//
// Recompute is crash-safe: it fetches calendar answers and daily marks before
// taking the per-tracker row lock, then reloads the ledger and dirty marker
// inside the lock, rebuilds tracker_daily, trims stale rows, and clears the
// dirty marker in one transaction. Any failure rolls back, leaving the dirty
// marker set for the retry worker or the next startup Backfill.
//
// Archived trackers are not special-cased in Recompute: any existing tracker
// (live, backtest, archived or not) can be recomputed explicitly or from a
// dirty marker. Backfill skips archived trackers only for the behind-horizon
// backfill, matching the daily job (§6.6): an archived live tracker frozen at
// its archive date would otherwise be extended on every startup.

const (
	// valuationCalendarLookbackDays covers the 10-trading-day mark lookback
	// used by core.BuildDailyRows plus weekends/holidays.
	valuationCalendarLookbackDays = 35
	// valuationCalendarForwardDays covers resolving the next trading day after
	// after-hours/weekend events and the live horizon.
	valuationCalendarForwardDays = 14
	// valuationHorizonWindowBackDays is the narrow calendar window fetched
	// around a boundary timestamp during Backfill horizon checks (covers the
	// event date and the next trading day).
	valuationHorizonWindowBackDays = 5
	// valuationRecomputeMaxAttempts bounds the pre-fetch + lock retry loop when
	// the ledger snapshot changes between pre-fetch and the tracker lock.
	valuationRecomputeMaxAttempts = 3
)

// errLedgerSnapshotStale signals that the ledger reloaded inside the tracker
// lock no longer fits the calendar/mark window pre-fetched before the lock
// (a concurrent mutation added a symbol or moved the date range). The
// transaction is rolled back and the caller retries from a fresh pre-fetch.
var errLedgerSnapshotStale = errors.New("ledger changed between prefetch and lock")

// MarketDataSource is the cached market-data consumer port used by
// ValuationService. *clients.CachedSource satisfies it.
type MarketDataSource interface {
	// EnsureSessions makes calendar answers for [from, to] available in the
	// cache and returns them in ascending date order (including non-trading
	// days).
	EnsureSessions(ctx context.Context, from, to core.Date) ([]clients.Session, error)
	// LastCompletedSession resolves the live valuation horizon for now.
	LastCompletedSession(ctx context.Context, now time.Time) (core.Date, error)
	// DailyBars returns cached/fetched raw daily closes for symbols between
	// the date markers from and to.
	DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]clients.Bar, map[string]error, error)
}

var _ MarketDataSource = (*clients.CachedSource)(nil)

// ValuationStore is the non-transactional persistence port ValuationService
// uses for pre-fetch reads, tracker listing and startup backfill checks.
type ValuationStore interface {
	GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error)
	ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error)
	// ListEntriesByTracker returns all active entries (any status).
	ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error)
	// ListExitsByTracker returns all active exit allocations.
	ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error)
	// ListCashFlowsByTracker returns all active cash flows.
	ListCashFlowsByTracker(ctx context.Context, trackerID string) ([]core.CashFlow, error)
	// GetLastDailyDate returns the latest stored tracker_daily date, or nil
	// when the tracker has no daily rows yet.
	GetLastDailyDate(ctx context.Context, trackerID string) (*core.Date, error)
	// WithTrackerTx locks the tracker row (SELECT ... FOR UPDATE) and runs fn
	// in a transaction, committing on nil and rolling back on error/panic.
	WithTrackerTx(ctx context.Context, trackerID string, fn func(tx ValuationTx, tracker *core.Tracker) error) error
}

// ValuationTx is the transactional half of ValuationStore, valid only inside
// the WithTrackerTx callback after the tracker row lock is held.
type ValuationTx interface {
	ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error)
	ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error)
	ListCashFlowsByTracker(ctx context.Context, trackerID string) ([]core.CashFlow, error)

	DeleteAllDaily(ctx context.Context, trackerID string) error
	DeleteDailyFrom(ctx context.Context, trackerID string, from core.Date) error
	DeleteDailyAfter(ctx context.Context, trackerID string, date core.Date) error
	UpsertDailyRows(ctx context.Context, rows []core.DailyRow) error

	ClearDirtyFrom(ctx context.Context, trackerID string) error
}

// ValuationServiceConfig configures a ValuationService. Zero values select
// production defaults for Now (time.Now) and Logger (slog.Default). Market is
// required.
type ValuationServiceConfig struct {
	Market MarketDataSource
	Now    func() time.Time
	Logger *slog.Logger
}

// ValuationService implements ValuationTrigger.Recompute and startup Backfill.
type ValuationService struct {
	store  ValuationStore
	market MarketDataSource
	now    func() time.Time
	logger *slog.Logger
}

// NewValuationService builds a ValuationService over store and cfg. It panics
// when store or cfg.Market is nil.
func NewValuationService(store ValuationStore, cfg ValuationServiceConfig) *ValuationService {
	if store == nil {
		panic("services: nil ValuationStore")
	}
	if cfg.Market == nil {
		panic("services: nil MarketDataSource")
	}
	svc := &ValuationService{
		store:  store,
		market: cfg.Market,
		now:    cfg.Now,
		logger: cfg.Logger,
	}
	if svc.now == nil {
		svc.now = time.Now
	}
	if svc.logger == nil {
		svc.logger = slog.Default()
	}
	return svc
}

// NewCachedValuationService is the production construction helper: it wires
// the SQL store adapter and a clients.CachedSource over db and source (using
// cfg.Now/cfg.Logger for the cache clock/logger as well). It returns both the
// service and the cached source so main can share the same market cache with
// the scheduler's trading-day check.
func NewCachedValuationService(db repositories.DB, source clients.PriceSource, cfg ValuationServiceConfig) (*ValuationService, *clients.CachedSource) {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cached := clients.NewCachedSource(
		source,
		repositories.NewDailyCloseRepo(db),
		repositories.NewMarketDayRepo(db),
		clients.WithClock(now),
		clients.WithLogger(logger),
	)
	cfg.Market = cached
	cfg.Now = now
	cfg.Logger = logger
	return NewValuationService(NewSQLValuationStore(db), cfg), cached
}

// LastCompletedSession implements the API stale-indicator provider by
// resolving the live horizon for the service clock.
func (s *ValuationService) LastCompletedSession(ctx context.Context) (core.Date, error) {
	return s.market.LastCompletedSession(ctx, s.now())
}

// --- production SQL adapter ---

// SQLValuationStore adapts the repositories package to ValuationStore.
type SQLValuationStore struct {
	db repositories.DB
}

// NewSQLValuationStore returns a ValuationStore backed by db.
func NewSQLValuationStore(db repositories.DB) *SQLValuationStore {
	return &SQLValuationStore{db: db}
}

var _ ValuationStore = (*SQLValuationStore)(nil)

func (s *SQLValuationStore) GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := repositories.NewTrackerRepo(s.db).GetByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return t, nil
}

func (s *SQLValuationStore) ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	ts, err := repositories.NewTrackerRepo(s.db).List(ctx, repositories.TrackerFilter{
		Mode:     filter.Mode,
		Archived: filter.Archived,
	})
	if err != nil {
		return nil, storeErr(err)
	}
	return ts, nil
}

func (s *SQLValuationStore) ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	es, err := repositories.NewEntryRepo(s.db).ListByTracker(ctx, trackerID, repositories.EntryFilter{})
	if err != nil {
		return nil, storeErr(err)
	}
	return es, nil
}

func (s *SQLValuationStore) ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error) {
	es, err := repositories.NewExitRepo(s.db).ListByTracker(ctx, trackerID, false)
	if err != nil {
		return nil, storeErr(err)
	}
	return es, nil
}

func (s *SQLValuationStore) ListCashFlowsByTracker(ctx context.Context, trackerID string) ([]core.CashFlow, error) {
	cfs, err := repositories.NewCashFlowRepo(s.db).ListByTracker(ctx, trackerID, nil, nil)
	if err != nil {
		return nil, storeErr(err)
	}
	return cfs, nil
}

func (s *SQLValuationStore) GetLastDailyDate(ctx context.Context, trackerID string) (*core.Date, error) {
	d, err := repositories.NewDailyRepo(s.db).GetLastDate(ctx, trackerID)
	if err != nil {
		return nil, storeErr(err)
	}
	return d, nil
}

func (s *SQLValuationStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx ValuationTx, tracker *core.Tracker) error) error {
	err := repositories.WithTrackerTx(ctx, s.db, trackerID, func(tx *sql.Tx, tracker *core.Tracker) error {
		return fn(&sqlValuationTx{tx: tx}, tracker)
	})
	return storeErr(err)
}

type sqlValuationTx struct {
	tx *sql.Tx
}

var _ ValuationTx = (*sqlValuationTx)(nil)

func (t *sqlValuationTx) ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	return repositories.NewEntryRepo(t.tx).ListByTracker(ctx, trackerID, repositories.EntryFilter{})
}

func (t *sqlValuationTx) ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error) {
	return repositories.NewExitRepo(t.tx).ListByTracker(ctx, trackerID, false)
}

func (t *sqlValuationTx) ListCashFlowsByTracker(ctx context.Context, trackerID string) ([]core.CashFlow, error) {
	return repositories.NewCashFlowRepo(t.tx).ListByTracker(ctx, trackerID, nil, nil)
}

func (t *sqlValuationTx) DeleteAllDaily(ctx context.Context, trackerID string) error {
	return repositories.NewDailyRepo(t.tx).DeleteForTracker(ctx, trackerID)
}

func (t *sqlValuationTx) DeleteDailyFrom(ctx context.Context, trackerID string, from core.Date) error {
	return repositories.NewDailyRepo(t.tx).DeleteFromDate(ctx, trackerID, from)
}

func (t *sqlValuationTx) DeleteDailyAfter(ctx context.Context, trackerID string, date core.Date) error {
	return repositories.NewDailyRepo(t.tx).DeleteAfterDate(ctx, trackerID, date)
}

func (t *sqlValuationTx) UpsertDailyRows(ctx context.Context, rows []core.DailyRow) error {
	return repositories.NewDailyRepo(t.tx).UpsertBatch(ctx, rows)
}

func (t *sqlValuationTx) ClearDirtyFrom(ctx context.Context, trackerID string) error {
	return repositories.NewTrackerRepo(t.tx).ClearDirtyFrom(ctx, trackerID)
}

// --- Recompute ---

// Recompute rebuilds tracker_daily for trackerID (design §6.4).
//
// Flow:
//  1. Pre-fetch (no row lock): load the tracker and active ledger rows, ensure
//     the trading calendar covers every relevant timestamp plus the mark
//     lookback/next-trading-day margins, resolve the live horizon when
//     applicable, and fetch/cache daily closes for active entry symbols over
//     [lookback, horizon]. Per-symbol mark errors are logged and skipped;
//     calendar/transport errors fail here, before the lock, leaving the dirty
//     marker untouched.
//  2. Transaction (tracker row locked via WithTrackerTx): reload the ledger
//     and dirty marker from the consistent snapshot, assign effective dates
//     with core.EffectiveDate, build rows with core.BuildDailyRows using the
//     cached calendar and marks, replace stale daily rows, trim rows beyond
//     the horizon, and clear valuation_dirty_from in the same transaction.
//
// Write strategy: the builder always computes the full [first, horizon] series
// so cumulative cash, positions and daily returns are exact. When dirty_from is
// set, rows on or after dirty_from are deleted and the rebuilt rows on or after
// dirty_from are upserted (rows before dirty_from are unaffected because
// ledger mutations only affect dates on or after the marker, and rows that
// became stale when the first valuation date moved later are also on or after
// the marker). When dirty_from is nil (explicit recompute / behind-horizon
// backfill), all rows for the tracker are deleted and the rebuilt series is
// inserted (rows beyond the horizon are already absent). Dirty rebuilds also
// trim any surviving rows beyond the horizon via DeleteDailyAfter.
//
// A concurrent ledger write between the pre-fetch and lock either committed
// before the lock (so the in-transaction reload sees it and rebuilds over it)
// or waits for the lock and triggers its own recompute after commit. Before
// writing any daily rows, the transaction verifies the reloaded ledger still
// fits the prefetched window (same symbol set, raw date range inside the
// prefetched calendar range, lookback/horizon inside the prefetched mark
// range). If a concurrent mutation added a symbol or extended the date range,
// the transaction rolls back without clearing dirty and Recompute retries the
// pre-fetch + lock cycle up to valuationRecomputeMaxAttempts; on exhaustion
// it returns an error with the dirty marker retained. No external calls are
// made while holding the lock.
//
// Recompute returns an error wrapping ErrNotFound when the tracker does not
// exist. Archived trackers are recomputed like any other tracker.
func (s *ValuationService) Recompute(ctx context.Context, trackerID string) error {
	for attempt := 1; attempt <= valuationRecomputeMaxAttempts; attempt++ {
		err := s.recomputeOnce(ctx, trackerID)
		if errors.Is(err, errLedgerSnapshotStale) {
			s.logger.Warn("valuation: ledger changed between prefetch and lock; retrying",
				"tracker_id", trackerID, "attempt", attempt)
			continue
		}
		return err
	}
	return fmt.Errorf("valuation: recompute %s: %w after %d attempts; dirty marker retained",
		trackerID, errLedgerSnapshotStale, valuationRecomputeMaxAttempts)
}

// recomputeOnce runs one pre-fetch + locked rebuild attempt. It returns an
// error wrapping errLedgerSnapshotStale when the ledger reloaded inside the
// lock no longer fits the pre-fetched calendar/mark window; Recompute then
// retries with a fresh pre-fetch.
func (s *ValuationService) recomputeOnce(ctx context.Context, trackerID string) error {
	now := s.now()

	tracker, err := s.store.GetTrackerByID(ctx, trackerID)
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: load tracker: %w", trackerID, err)
	}
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID)
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: load entries: %w", trackerID, err)
	}
	exits, err := s.store.ListExitsByTracker(ctx, trackerID)
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: load exits: %w", trackerID, err)
	}
	flows, err := s.store.ListCashFlowsByTracker(ctx, trackerID)
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: load cash flows: %w", trackerID, err)
	}

	prep, err := s.prepareMarketData(ctx, now, tracker, entries, exits, flows)
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: %w", trackerID, err)
	}

	var (
		first     core.Date
		horizon   core.Date
		rowCount  int
		upserted  int
		storeFrom core.Date
		hadDirty  bool
	)

	err = s.store.WithTrackerTx(ctx, trackerID, func(tx ValuationTx, locked *core.Tracker) error {
		txEntries, err := tx.ListEntriesByTracker(ctx, trackerID)
		if err != nil {
			return fmt.Errorf("load entries: %w", err)
		}
		txExits, err := tx.ListExitsByTracker(ctx, trackerID)
		if err != nil {
			return fmt.Errorf("load exits: %w", err)
		}
		txFlows, err := tx.ListCashFlowsByTracker(ctx, trackerID)
		if err != nil {
			return fmt.Errorf("load cash flows: %w", err)
		}

		// A concurrent mutation may have committed between the pre-fetch and
		// this lock. Bail out before touching tracker_daily if the in-tx
		// snapshot no longer fits the prefetched calendar/mark window, so we
		// never clear dirty using stale marks or calendar answers.
		if !prep.coversLedger(locked, txEntries, txExits, txFlows) {
			return errLedgerSnapshotStale
		}
		ledger, err := computeEffectiveLedger(prep.calendar, locked, txEntries, txExits, txFlows, prep.liveHorizon)
		if err != nil {
			return err
		}
		if !prep.coversEffectiveLedger(prep.calendar, ledger) {
			return errLedgerSnapshotStale
		}

		rows, err := core.BuildDailyRows(core.ValuationInput{
			TrackerID: locked.ID,
			Mode:      locked.Mode,
			StartedAt: locked.StartedAt,
			EndedAt:   locked.EndedAt,
			Horizon:   prep.liveHorizon,
			Entries:   ledger.entries,
			Exits:     ledger.exits,
			CashFlows: ledger.flows,
			Calendar:  prep.calendar,
			Marks:     prep.marks,
		})
		if err != nil {
			return err
		}

		// The locked tracker carries the current dirty marker: mutations set
		// it in their own transaction, which is either committed before we
		// acquired the lock or serialized after our commit.
		dirty := locked.ValuationDirtyFrom
		hadDirty = dirty != nil
		storeFrom = ledger.first
		var toUpsert []core.DailyRow
		if dirty == nil {
			if err := tx.DeleteAllDaily(ctx, trackerID); err != nil {
				return fmt.Errorf("delete daily rows: %w", err)
			}
			toUpsert = rows
		} else {
			storeFrom = *dirty
			if err := tx.DeleteDailyFrom(ctx, trackerID, storeFrom); err != nil {
				return fmt.Errorf("delete daily rows from %s: %w", storeFrom, err)
			}
			toUpsert = dailyRowsFrom(rows, storeFrom)
		}
		if len(toUpsert) > 0 {
			if err := tx.UpsertDailyRows(ctx, toUpsert); err != nil {
				return fmt.Errorf("upsert daily rows: %w", err)
			}
		}
		// Full rebuilds (dirty == nil) already deleted all rows and rebuilt
		// only within [first, horizon]; dirty rebuilds preserve earlier rows
		// and must trim any rows beyond the new horizon explicitly.
		if dirty != nil && ledger.horizon.Valid() {
			if err := tx.DeleteDailyAfter(ctx, trackerID, ledger.horizon); err != nil {
				return fmt.Errorf("delete daily rows after %s: %w", ledger.horizon, err)
			}
		}
		if err := tx.ClearDirtyFrom(ctx, trackerID); err != nil {
			return fmt.Errorf("clear dirty marker: %w", err)
		}

		first = ledger.first
		horizon = ledger.horizon
		rowCount = len(rows)
		upserted = len(toUpsert)
		return nil
	})
	if err != nil {
		return fmt.Errorf("valuation: recompute %s: %w", trackerID, err)
	}

	s.logger.Info("valuation: rebuilt tracker_daily",
		"tracker_id", trackerID,
		"mode", tracker.Mode,
		"dirty", hadDirty,
		"store_from", storeFrom,
		"first_date", first,
		"horizon", horizon,
		"rows", rowCount,
		"upserted", upserted,
		"failed_symbols", prep.failedSymbols,
	)
	return nil
}

func dailyRowsFrom(rows []core.DailyRow, from core.Date) []core.DailyRow {
	out := make([]core.DailyRow, 0, len(rows))
	for _, row := range rows {
		if row.TradeDate >= from {
			out = append(out, row)
		}
	}
	return out
}

// --- market-data pre-fetch (before the tracker lock) ---

type valuationMarket struct {
	calendar      *memoryCalendar
	calendarStart core.Date
	calendarEnd   core.Date
	rawMin        core.Date
	rawMax        core.Date
	marks         core.MapMarks
	marksFetched  bool
	lookbackStart core.Date
	horizon       core.Date
	symbols       map[string]struct{}
	liveHorizon   core.Date
	failedSymbols []string
}

// coversLedger reports whether the ledger reloaded inside the lock still fits
// the raw date range and calendar window pre-fetched before the lock.
func (p *valuationMarket) coversLedger(t *core.Tracker, entries []core.Entry, exits []core.Exit, flows []core.CashFlow) bool {
	minRaw, maxRaw := ledgerRawDateRange(t, entries, exits, flows)
	if !minRaw.Valid() || !maxRaw.Valid() {
		return false
	}
	if minRaw < p.rawMin || maxRaw > p.rawMax {
		return false
	}
	if minRaw < p.calendarStart || maxRaw > p.calendarEnd {
		return false
	}
	return true
}

// coversEffectiveLedger reports whether the effective ledger computed inside
// the lock has only pre-fetched symbols and a first/lookback/horizon within
// the pre-fetched mark window.
func (p *valuationMarket) coversEffectiveLedger(cal core.TradingCalendar, ledger *effectiveLedger) bool {
	for _, sym := range ledger.symbols {
		if _, ok := p.symbols[sym]; !ok {
			return false
		}
	}
	needsMarks := len(ledger.symbols) > 0 && ledger.horizon.Valid() && ledger.horizon >= ledger.first
	if !needsMarks {
		return true
	}
	if !p.marksFetched || !p.lookbackStart.Valid() {
		return false
	}
	if ledger.horizon > p.horizon {
		return false
	}
	if markLookbackStart(cal, ledger.first) < p.lookbackStart {
		return false
	}
	return true
}

// prepareMarketData ensures the calendar and marks needed to value the
// tracker are cached before the tracker row lock is taken.
func (s *ValuationService) prepareMarketData(
	ctx context.Context,
	now time.Time,
	t *core.Tracker,
	entries []core.Entry,
	exits []core.Exit,
	flows []core.CashFlow,
) (*valuationMarket, error) {
	minRaw, maxRaw := rawDateRange(now, t, entries, exits, flows)
	calFrom := addCalendarDays(minRaw, -valuationCalendarLookbackDays)
	calTo := addCalendarDays(maxRaw, valuationCalendarForwardDays)

	sessions, err := s.market.EnsureSessions(ctx, calFrom, calTo)
	if err != nil {
		return nil, fmt.Errorf("ensure calendar %s..%s: %w", calFrom, calTo, err)
	}
	cal, err := newMemoryCalendar(sessions)
	if err != nil {
		return nil, fmt.Errorf("build calendar %s..%s: %w", calFrom, calTo, err)
	}

	var liveHorizon core.Date
	if t.Mode == core.ModeLive {
		liveHorizon, err = s.market.LastCompletedSession(ctx, now)
		if err != nil {
			return nil, fmt.Errorf("resolve live horizon: %w", err)
		}
		if !liveHorizon.Valid() {
			return nil, fmt.Errorf("resolve live horizon: invalid date %q", liveHorizon)
		}
	}

	ledger, err := computeEffectiveLedger(cal, t, entries, exits, flows, liveHorizon)
	if err != nil {
		return nil, err
	}

	out := &valuationMarket{
		calendar:      cal,
		calendarStart: calFrom,
		calendarEnd:   calTo,
		rawMin:        minRaw,
		rawMax:        maxRaw,
		marks:         make(core.MapMarks),
		horizon:       ledger.horizon,
		symbols:       make(map[string]struct{}, len(ledger.symbols)),
		liveHorizon:   liveHorizon,
	}
	for _, sym := range ledger.symbols {
		out.symbols[sym] = struct{}{}
	}

	// Marks are only read for trading dates in [first, horizon]; nothing is
	// fetched when the horizon precedes the first valuation date (empty rows).
	if len(ledger.symbols) == 0 || !ledger.horizon.Valid() || ledger.horizon < ledger.first {
		return out, nil
	}

	lookbackStart := markLookbackStart(cal, ledger.first)
	fromMarker, err := valuationDateMarker(lookbackStart)
	if err != nil {
		return nil, err
	}
	toMarker, err := valuationDateMarker(ledger.horizon)
	if err != nil {
		return nil, err
	}
	bars, symErrs, err := s.market.DailyBars(ctx, ledger.symbols, fromMarker, toMarker)
	if err != nil {
		return nil, fmt.Errorf("fetch daily bars %s..%s: %w", lookbackStart, ledger.horizon, err)
	}
	failedErrs := make(map[string]error, len(symErrs))
	failed := make([]string, 0, len(symErrs))
	for sym, serr := range symErrs {
		norm := normalizeSymbol(sym)
		if norm == "" {
			continue
		}
		if _, dup := failedErrs[norm]; !dup {
			failed = append(failed, norm)
		}
		failedErrs[norm] = serr
	}
	sort.Strings(failed)
	for _, sym := range failed {
		// Per-symbol failures are non-fatal: the builder carries forward a
		// prior close (MISSING_MARK) or marks at cost (NO_MARK).
		s.logger.Warn("valuation: daily bars failed for symbol; continuing",
			"tracker_id", t.ID, "symbol", sym, "err", failedErrs[sym])
	}
	out.failedSymbols = failed
	out.marksFetched = true
	out.lookbackStart = lookbackStart
	for sym, list := range bars {
		norm := normalizeSymbol(sym)
		if norm == "" {
			continue
		}
		byDate := out.marks[norm]
		if byDate == nil {
			byDate = make(map[core.Date]decimal.Decimal, len(list))
			out.marks[norm] = byDate
		}
		for _, bar := range list {
			if !bar.TradeDate.Valid() {
				continue
			}
			byDate[bar.TradeDate] = bar.Close
		}
	}
	return out, nil
}

// computeEffectiveLedger assigns effective trade dates (design §6.1) and
// derives the valuation first/horizon dates and active-entry symbols, using
// only cached calendar lookups (no I/O).
type effectiveLedger struct {
	entries []core.EntryEvent
	exits   []core.ExitEvent
	flows   []core.CashFlowEvent
	first   core.Date
	horizon core.Date
	symbols []string
}

func computeEffectiveLedger(
	cal core.TradingCalendar,
	t *core.Tracker,
	entries []core.Entry,
	exits []core.Exit,
	flows []core.CashFlow,
	liveHorizon core.Date,
) (*effectiveLedger, error) {
	if cal == nil {
		return nil, errors.New("valuation: calendar is required")
	}
	if t.StartedAt.IsZero() {
		return nil, errors.New("valuation: tracker started_at is zero")
	}
	started, err := core.EffectiveDate(t.StartedAt, cal)
	if err != nil {
		return nil, fmt.Errorf("effective date for started_at: %w", err)
	}
	out := &effectiveLedger{first: started}

	var (
		haveEvent bool
		maxEvent  core.Date
	)
	track := func(d core.Date) {
		if !haveEvent {
			maxEvent, haveEvent = d, true
		} else if d > maxEvent {
			maxEvent = d
		}
		if d < out.first {
			out.first = d
		}
	}

	symbolSet := make(map[string]struct{})
	for _, e := range entries {
		d, err := core.EffectiveDate(e.EntryTime, cal)
		if err != nil {
			return nil, fmt.Errorf("effective date for entry %s: %w", e.ID, err)
		}
		out.entries = append(out.entries, core.EntryEvent{
			ID:         e.ID,
			Symbol:     e.Symbol,
			Side:       e.Side,
			Quantity:   e.Quantity,
			Price:      e.EntryPrice,
			Commission: e.Commission,
			Date:       d,
		})
		if sym := normalizeSymbol(e.Symbol); sym != "" {
			symbolSet[sym] = struct{}{}
		}
		track(d)
	}
	for _, x := range exits {
		d, err := core.EffectiveDate(x.ExitTime, cal)
		if err != nil {
			return nil, fmt.Errorf("effective date for exit %s: %w", x.ID, err)
		}
		out.exits = append(out.exits, core.ExitEvent{
			EntryID:    x.EntryID,
			Quantity:   x.Quantity,
			Price:      x.Price,
			Commission: x.Commission,
			Date:       d,
		})
		track(d)
	}
	for _, cf := range flows {
		d, err := core.EffectiveDate(cf.OccurredAt, cal)
		if err != nil {
			return nil, fmt.Errorf("effective date for cash flow %s: %w", cf.ID, err)
		}
		out.flows = append(out.flows, core.CashFlowEvent{
			Type:   cf.Type,
			Amount: cf.Amount,
			Date:   d,
		})
		track(d)
	}

	switch t.Mode {
	case core.ModeLive:
		if !liveHorizon.Valid() {
			return nil, fmt.Errorf("live tracker requires a valid live horizon, got %q", liveHorizon)
		}
		out.horizon = liveHorizon
	case core.ModeBacktest:
		if t.EndedAt != nil {
			ended, err := core.EffectiveDate(*t.EndedAt, cal)
			if err != nil {
				return nil, fmt.Errorf("effective date for ended_at: %w", err)
			}
			out.horizon = ended
		} else if haveEvent {
			out.horizon = maxEvent
		} else {
			out.horizon = out.first
		}
	default:
		return nil, fmt.Errorf("valuation: unknown tracker mode %q", t.Mode)
	}

	out.symbols = make([]string, 0, len(symbolSet))
	for sym := range symbolSet {
		out.symbols = append(out.symbols, sym)
	}
	sort.Strings(out.symbols)
	return out, nil
}

// markLookbackStart mirrors core.BuildDailyRows' prior-close lookback: the
// earliest trading date within core.MarkLookbackTradingDays trading days
// before first (stopping at a missing calendar answer).
func markLookbackStart(cal core.TradingCalendar, first core.Date) core.Date {
	cur, err := time.Parse(core.DateLayout, string(first))
	if err != nil {
		return first
	}
	start := first
	seen := 0
	for seen < core.MarkLookbackTradingDays {
		cur = cur.AddDate(0, 0, -1)
		d := core.Date(cur.Format(core.DateLayout))
		day, ok := cal.Session(d)
		if !ok {
			break
		}
		if !day.IsTradingDay {
			continue
		}
		seen++
		start = d
	}
	return start
}

// rawDateRange returns the earliest/latest New York calendar date among the
// tracker range boundaries, ledger timestamps and (for live trackers only)
// now. Backtest horizons derive from ended_at/events/started_at, which are
// already in the ledger range, so an old backtest never fetches calendar
// dates through the present.
func rawDateRange(now time.Time, t *core.Tracker, entries []core.Entry, exits []core.Exit, flows []core.CashFlow) (min, max core.Date) {
	min, max = ledgerRawDateRange(t, entries, exits, flows)
	if t.Mode == core.ModeLive {
		d := nyDateOf(now)
		if d.Valid() {
			if min == "" || d < min {
				min = d
			}
			if max == "" || d > max {
				max = d
			}
		}
	}
	return min, max
}

// ledgerRawDateRange returns the earliest/latest New York calendar date among
// a tracker's range boundaries and ledger timestamps (no clock input).
func ledgerRawDateRange(t *core.Tracker, entries []core.Entry, exits []core.Exit, flows []core.CashFlow) (min, max core.Date) {
	add := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		d := nyDateOf(ts)
		if !d.Valid() {
			return
		}
		if min == "" || d < min {
			min = d
		}
		if max == "" || d > max {
			max = d
		}
	}
	add(t.StartedAt)
	if t.EndedAt != nil {
		add(*t.EndedAt)
	}
	for _, e := range entries {
		add(e.EntryTime)
	}
	for _, x := range exits {
		add(x.ExitTime)
	}
	for _, cf := range flows {
		add(cf.OccurredAt)
	}
	return min, max
}

func nyDateOf(ts time.Time) core.Date {
	return core.Date(ts.In(loadNewYork()).Format(core.DateLayout))
}

func addCalendarDays(d core.Date, delta int) core.Date {
	t, err := time.Parse(core.DateLayout, string(d))
	if err != nil {
		return d
	}
	return core.Date(t.AddDate(0, 0, delta).Format(core.DateLayout))
}

func valuationDateMarker(d core.Date) (time.Time, error) {
	t, err := time.Parse(core.DateLayout, string(d))
	if err != nil {
		return time.Time{}, fmt.Errorf("valuation: invalid date %q: %w", d, err)
	}
	return t, nil
}

// memoryCalendar is a core.TradingCalendar backed by pre-fetched sessions.
type memoryCalendar struct {
	days        map[core.Date]core.CalendarDay
	tradingDays []core.Date
}

func newMemoryCalendar(sessions []clients.Session) (*memoryCalendar, error) {
	cal := &memoryCalendar{days: make(map[core.Date]core.CalendarDay, len(sessions))}
	for _, sess := range sessions {
		if !sess.Date.Valid() {
			return nil, fmt.Errorf("calendar session has invalid date %q", sess.Date)
		}
		if _, dup := cal.days[sess.Date]; dup {
			continue
		}
		day := core.CalendarDay{
			Date:         sess.Date,
			IsTradingDay: sess.IsTradingDay,
		}
		if sess.SessionCloseUTC != nil {
			closeUTC := *sess.SessionCloseUTC
			day.SessionCloseUTC = &closeUTC
		}
		cal.days[sess.Date] = day
		if sess.IsTradingDay {
			cal.tradingDays = append(cal.tradingDays, sess.Date)
		}
	}
	sort.Slice(cal.tradingDays, func(i, j int) bool { return cal.tradingDays[i] < cal.tradingDays[j] })
	return cal, nil
}

var _ core.TradingCalendar = (*memoryCalendar)(nil)

func (c *memoryCalendar) Session(date core.Date) (core.CalendarDay, bool) {
	day, ok := c.days[date]
	return day, ok
}

func (c *memoryCalendar) NextTradingDay(date core.Date) (core.Date, bool) {
	i := sort.Search(len(c.tradingDays), func(i int) bool { return c.tradingDays[i] > date })
	if i >= len(c.tradingDays) {
		return "", false
	}
	return c.tradingDays[i], true
}

// --- startup backfill ---

// Backfill recomputes every tracker that needs valuation on startup (design
// §6.4): trackers with a non-null valuation_dirty_from (including archived
// ones, because a committed mutation left a marker that must be cleared) and
// non-archived trackers whose last tracker_daily date is behind the expected
// horizon (live: last completed session; backtest: ended_at effective date,
// else latest event effective date, else started_at effective date). Archived
// trackers without a dirty marker are skipped, matching the daily job (§6.6).
//
// Per-tracker failures are logged and collected; Backfill continues with the
// remaining trackers and returns the joined errors (nil when all succeeded).
// A failed tracker keeps its dirty marker (when it had one) or stays behind
// horizon, so the next startup/retry sweep picks it up again.
func (s *ValuationService) Backfill(ctx context.Context) error {
	return s.recoverTrackers(ctx, "backfill", true, true)
}

// DrainDirty is the periodic retry sweep (design §6.4, §6.6). It recomputes:
//   - every tracker with a non-null valuation_dirty_from, regardless of mode
//     or archived state (a committed mutation on an archived tracker still
//     leaves a marker that must be cleared), and
//   - when allowCleanLive is true, every non-archived live tracker whose
//     stored series is behind its expected horizon. This retries clean live
//     trackers whose daily recompute failed (including days skipped because
//     the calendar was unavailable during the daily tick) and clean
//     behind-horizon live trackers whose startup Backfill failed.
//
// Clean backtest trackers are never selected by the retry sweep: checking
// their horizon requires loading the full ledger and calendar windows, which
// is too expensive for a 15-minute tick; startup Backfill still covers them.
// The scheduler passes allowCleanLive=false before VALUATION_TIME in New York
// so retry ticks between the 16:00 session close and the daily job do not
// pre-empt the daily recompute (which runs once the session is finalized).
// Dirty trackers are always recomputed regardless of allowCleanLive.
//
// Clean, up-to-date trackers (and archived trackers without a dirty marker)
// are skipped, so an idle tick is a no-op. Per-tracker failures are logged and
// collected; a failed tracker remains dirty or behind horizon so the next
// retry tick picks it up again, and the joined errors are returned (nil when
// all succeeded).
func (s *ValuationService) DrainDirty(ctx context.Context, allowCleanLive bool) error {
	return s.recoverTrackers(ctx, "retry sweep", allowCleanLive, false)
}

// recoverTrackers recomputes dirty trackers (any mode/archived) and
// eligible non-archived behind-horizon trackers, shared by startup Backfill
// and the periodic retry sweep. allowCleanLive gates behind-horizon clean
// live trackers; includeBehindBacktest gates behind-horizon clean backtest
// trackers (Backfill only).
func (s *ValuationService) recoverTrackers(ctx context.Context, job string, allowCleanLive, includeBehindBacktest bool) error {
	trackers, err := s.store.ListTrackers(ctx, TrackerFilter{})
	if err != nil {
		return fmt.Errorf("valuation: %s: list trackers: %w", job, err)
	}
	now := s.now()

	var (
		liveResolved bool
		liveHorizon  core.Date
		liveErr      error
	)
	resolveLive := func() (core.Date, error) {
		if !liveResolved {
			liveHorizon, liveErr = s.market.LastCompletedSession(ctx, now)
			if liveErr == nil && !liveHorizon.Valid() {
				liveErr = fmt.Errorf("invalid last completed session %q", liveHorizon)
			}
			liveResolved = true
		}
		return liveHorizon, liveErr
	}

	var (
		errs       []error
		dirty      int
		behind     int
		recomputed int
		liveFailed bool
	)
	// ensureLive resolves the shared live horizon at most once. On failure it
	// logs and records a single shared error and skips the remaining clean
	// live horizon checks instead of repeating the failure per tracker.
	ensureLive := func() bool {
		if liveResolved {
			return !liveFailed
		}
		if _, err := resolveLive(); err != nil {
			liveFailed = true
			s.logger.Warn("valuation: "+job+" live horizon unavailable; skipping behind-horizon live trackers; retained for retry",
				"err", err)
			errs = append(errs, fmt.Errorf("resolve live horizon: %w", err))
			return false
		}
		return true
	}

	for i := range trackers {
		t := &trackers[i]
		reason := ""
		if t.ValuationDirtyFrom != nil {
			reason = "dirty"
			dirty++
		} else {
			if t.Archived {
				continue
			}
			switch t.Mode {
			case core.ModeLive:
				if !allowCleanLive {
					continue
				}
				if !ensureLive() {
					continue
				}
			case core.ModeBacktest:
				if !includeBehindBacktest {
					continue
				}
			}
			isBehind, err := s.behindHorizon(ctx, t, resolveLive)
			if err != nil {
				s.logger.Warn("valuation: "+job+" horizon check failed; tracker retained for retry",
					"tracker_id", t.ID, "err", err)
				errs = append(errs, fmt.Errorf("tracker %s: %w", t.ID, err))
				continue
			}
			if !isBehind {
				continue
			}
			reason = "behind_horizon"
			behind++
		}
		if err := s.Recompute(ctx, t.ID); err != nil {
			s.logger.Warn("valuation: "+job+" recompute failed; tracker retained for retry",
				"tracker_id", t.ID, "reason", reason, "err", err)
			errs = append(errs, fmt.Errorf("tracker %s: %w", t.ID, err))
			continue
		}
		s.logger.Info("valuation: "+job+" recomputed tracker", "tracker_id", t.ID, "reason", reason)
		recomputed++
	}
	if len(errs) > 0 {
		s.logger.Warn("valuation: "+job+" finished with failures; trackers retained for retry",
			"trackers", len(trackers), "dirty", dirty, "behind_horizon", behind,
			"recomputed", recomputed, "failed", len(errs))
		return errors.Join(errs...)
	}
	s.logger.Info("valuation: "+job+" completed",
		"trackers", len(trackers), "dirty", dirty, "behind_horizon", behind,
		"recomputed", recomputed, "failed", 0)
	return nil
}

// --- scheduler jobs ---

// DailyRecompute performs the daily valuation pass (design §6.6): every
// non-archived live tracker is recomputed (ensuring calendar/marks and
// extending the series through the latest completed session), and every
// non-archived backtest tracker with a non-null dirty marker is recomputed.
// Clean backtest trackers and all archived trackers are skipped; an archived
// tracker's dirty marker is left for DrainDirty, which drains any dirty
// tracker including archived ones. A clean live tracker that fails here has
// no dirty marker, but its series remains behind horizon so DrainDirty's
// behind-horizon sweep retries it on the next retry tick. Recompute performs
// a full rebuild when the tracker has no dirty marker, which yields the same
// series as rebuilding from the first missing date because cumulative state
// is rebuilt from the first valuation date.
//
// Per-tracker failures are logged and collected; the remaining trackers are
// still processed and the joined errors are returned (nil when all
// succeeded). A failed tracker remains dirty or behind horizon for retry.
func (s *ValuationService) DailyRecompute(ctx context.Context) error {
	trackers, err := s.store.ListTrackers(ctx, TrackerFilter{})
	if err != nil {
		return fmt.Errorf("valuation: daily recompute: list trackers: %w", err)
	}
	var (
		errs       []error
		recomputed int
	)
	for i := range trackers {
		t := &trackers[i]
		if t.Archived {
			continue
		}
		switch t.Mode {
		case core.ModeLive:
		case core.ModeBacktest:
			if t.ValuationDirtyFrom == nil {
				continue
			}
		default:
			s.logger.Warn("valuation: daily recompute: skipping unknown tracker mode",
				"tracker_id", t.ID, "mode", t.Mode)
			continue
		}
		if err := s.Recompute(ctx, t.ID); err != nil {
			s.logger.Warn("valuation: daily recompute failed; tracker retained for retry",
				"tracker_id", t.ID, "mode", t.Mode, "dirty", t.ValuationDirtyFrom != nil, "err", err)
			errs = append(errs, fmt.Errorf("tracker %s: %w", t.ID, err))
			continue
		}
		recomputed++
	}
	if len(errs) > 0 {
		s.logger.Warn("valuation: daily recompute finished with failures; trackers retained for retry",
			"trackers", len(trackers), "recomputed", recomputed, "failed", len(errs))
		return errors.Join(errs...)
	}
	s.logger.Info("valuation: daily recompute completed",
		"trackers", len(trackers), "recomputed", recomputed, "failed", 0)
	return nil
}

// behindHorizon reports whether a clean (non-dirty) tracker's stored series
// ends before its expected horizon. Calendar answers are fetched only for the
// narrow window around boundary timestamps, not the tracker's full history.
func (s *ValuationService) behindHorizon(ctx context.Context, t *core.Tracker, resolveLive func() (core.Date, error)) (bool, error) {
	if t.Archived {
		return false, nil
	}
	last, err := s.store.GetLastDailyDate(ctx, t.ID)
	if err != nil {
		return false, fmt.Errorf("load last daily date: %w", err)
	}

	switch t.Mode {
	case core.ModeLive:
		horizon, err := resolveLive()
		if err != nil {
			return false, fmt.Errorf("resolve live horizon: %w", err)
		}
		if last != nil {
			return *last < horizon, nil
		}
		// No rows yet: only behind when the valuation range has started.
		first, err := s.effectiveFirstDate(ctx, t, horizon)
		if err != nil {
			return false, err
		}
		return first <= horizon, nil
	case core.ModeBacktest:
		first, horizon, err := s.backtestHorizons(ctx, t)
		if err != nil {
			return false, err
		}
		if horizon < first {
			return false, nil // builder yields no rows
		}
		if last == nil {
			return true, nil
		}
		return *last < horizon, nil
	default:
		return false, fmt.Errorf("unknown tracker mode %q", t.Mode)
	}
}

// effectiveFirstDate computes the earliest effective date among started_at
// and the tracker's active ledger events using a narrow calendar window
// around the earliest timestamp.
func (s *ValuationService) effectiveFirstDate(ctx context.Context, t *core.Tracker, liveHorizon core.Date) (core.Date, error) {
	entries, exits, flows, err := s.loadLedger(ctx, t.ID)
	if err != nil {
		return "", err
	}
	minTs := earliestTimestamp(t, entries, exits, flows)
	first, _, err := s.effectiveBoundary(ctx, minTs, minTs, t.Mode, liveHorizon)
	return first, err
}

// backtestHorizons returns the backtest first and expected horizon effective
// dates using narrow calendar windows around the earliest and boundary
// timestamps.
func (s *ValuationService) backtestHorizons(ctx context.Context, t *core.Tracker) (core.Date, core.Date, error) {
	entries, exits, flows, err := s.loadLedger(ctx, t.ID)
	if err != nil {
		return "", "", err
	}
	firstTs := earliestTimestamp(t, entries, exits, flows)
	boundaryTs := firstTs
	if t.EndedAt != nil {
		boundaryTs = *t.EndedAt
	} else if maxTs, ok := latestEventTimestamp(entries, exits, flows); ok {
		boundaryTs = maxTs
	}
	first, horizon, err := s.effectiveBoundary(ctx, firstTs, boundaryTs, t.Mode, "")
	if err != nil {
		return "", "", err
	}
	return first, horizon, nil
}

// effectiveBoundary fetches calendar sessions around firstTs and boundaryTs
// and computes their effective dates with core.EffectiveDate. For live
// trackers the returned horizon is liveHorizon; for backtest trackers it is
// the effective date of boundaryTs (which the caller chose as ended_at, the
// latest event timestamp, or started_at when there are no events).
func (s *ValuationService) effectiveBoundary(
	ctx context.Context,
	firstTs, boundaryTs time.Time,
	mode core.Mode,
	liveHorizon core.Date,
) (core.Date, core.Date, error) {
	// Fetch only narrow windows around the two boundary timestamps (each needs
	// its own date plus the next trading day), never the tracker's whole span.
	firstDate := nyDateOf(firstTs)
	boundaryDate := nyDateOf(boundaryTs)
	sessions, err := s.ensureBoundaryWindow(ctx, firstDate)
	if err != nil {
		return "", "", err
	}
	if boundaryDate != firstDate {
		more, err := s.ensureBoundaryWindow(ctx, boundaryDate)
		if err != nil {
			return "", "", err
		}
		sessions = append(sessions, more...)
	}
	cal, err := newMemoryCalendar(sessions)
	if err != nil {
		return "", "", fmt.Errorf("build calendar: %w", err)
	}
	first, err := core.EffectiveDate(firstTs, cal)
	if err != nil {
		return "", "", fmt.Errorf("effective first date: %w", err)
	}
	if mode == core.ModeLive {
		return first, liveHorizon, nil
	}
	horizon, err := core.EffectiveDate(boundaryTs, cal)
	if err != nil {
		return "", "", fmt.Errorf("effective horizon date: %w", err)
	}
	return first, horizon, nil
}

// ensureBoundaryWindow fetches calendar sessions around one NY calendar date:
// enough preceding days to cover weekends/holidays when EffectiveDate walks
// back from an after-hours timestamp and enough forward days for the next
// trading day.
func (s *ValuationService) ensureBoundaryWindow(ctx context.Context, date core.Date) ([]clients.Session, error) {
	from := addCalendarDays(date, -valuationHorizonWindowBackDays)
	to := addCalendarDays(date, valuationCalendarForwardDays)
	sessions, err := s.market.EnsureSessions(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("ensure calendar %s..%s: %w", from, to, err)
	}
	return sessions, nil
}

func (s *ValuationService) loadLedger(ctx context.Context, trackerID string) ([]core.Entry, []core.Exit, []core.CashFlow, error) {
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load entries: %w", err)
	}
	exits, err := s.store.ListExitsByTracker(ctx, trackerID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load exits: %w", err)
	}
	flows, err := s.store.ListCashFlowsByTracker(ctx, trackerID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load cash flows: %w", err)
	}
	return entries, exits, flows, nil
}

// earliestTimestamp returns the earliest timestamp among started_at and the
// ledger events (effective dates are monotonic in timestamp).
func earliestTimestamp(t *core.Tracker, entries []core.Entry, exits []core.Exit, flows []core.CashFlow) time.Time {
	earliest := t.StartedAt
	consider := func(ts time.Time) {
		if !ts.IsZero() && (earliest.IsZero() || ts.Before(earliest)) {
			earliest = ts
		}
	}
	for _, e := range entries {
		consider(e.EntryTime)
	}
	for _, x := range exits {
		consider(x.ExitTime)
	}
	for _, cf := range flows {
		consider(cf.OccurredAt)
	}
	return earliest
}

func latestEventTimestamp(entries []core.Entry, exits []core.Exit, flows []core.CashFlow) (time.Time, bool) {
	var latest time.Time
	have := false
	consider := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		if !have || ts.After(latest) {
			latest, have = ts, true
		}
	}
	for _, e := range entries {
		consider(e.EntryTime)
	}
	for _, x := range exits {
		consider(x.ExitTime)
	}
	for _, cf := range flows {
		consider(cf.OccurredAt)
	}
	return latest, have
}

var (
	_ ValuationTrigger  = (*ValuationService)(nil)
	_ SchedulerValuator = (*ValuationService)(nil)
	_ SchedulerCalendar = (*clients.CachedSource)(nil)
)
