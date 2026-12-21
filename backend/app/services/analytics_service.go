package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// AnalyticsService assembles the inputs of the pure analytics functions in
// app/core from storage and exposes every read-side view of design §7 and §8:
// open positions, trades, equity series, per-tracker stats, the aggregate
// overview and tracker summaries. It performs no writes.
//
// Like ValuationService it consumes narrow interfaces (AnalyticsStore and
// AnalyticsCalendar); SQLAnalyticsStore is the production adapter over the
// repositories package and *clients.CachedSource supplies the trading
// calendar (via market_days) for effective trade dates / OpenLotDays. Latest
// marks for open positions are read from daily_closes; a symbol with no cached
// close is returned by core.ComputeOpenPositions with nil mark fields and a
// MISSING_MARK warning.

// AnalyticsStore is the persistence port used by AnalyticsService.
type AnalyticsStore interface {
	GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error)
	ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error)
	// ListEntriesByTracker returns all active (non-deleted) entries for a
	// tracker, any status, in FIFO order.
	ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error)
	// ListExitsByTracker returns all active (non-deleted) exit allocations for
	// a tracker in canonical order.
	ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error)
	// ListDailyRows returns every tracker_daily row for a tracker.
	ListDailyRows(ctx context.Context, trackerID string) ([]core.DailyRow, error)
	// ListHistoryByEntries returns SL/TP history for the given entries.
	ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error)
	// LatestMarks returns the latest cached daily close per normalized symbol.
	// Symbols without a cached close are simply absent from the result. Mark
	// Date is daily_closes.trade_date (session date) and Mark AsOf is
	// daily_closes.fetched_at (cache fetch time).
	LatestMarks(ctx context.Context, symbols []string) (map[string]core.Mark, error)
}

// AnalyticsCalendar supplies cached/fetched trading sessions for effective
// trade dates (design §6.1) used by core.OpenLotDays. *clients.CachedSource
// satisfies it.
type AnalyticsCalendar interface {
	EnsureSessions(ctx context.Context, from, to core.Date) ([]clients.Session, error)
}

var _ AnalyticsCalendar = (*clients.CachedSource)(nil)

// AnalyticsServiceConfig configures an AnalyticsService. Calendar is required.
// Zero Logger selects slog.Default.
type AnalyticsServiceConfig struct {
	Calendar AnalyticsCalendar
	Logger   *slog.Logger
}

// AnalyticsService implements the read-side analytics views.
type AnalyticsService struct {
	store    AnalyticsStore
	calendar AnalyticsCalendar
	logger   *slog.Logger
}

// NewAnalyticsService builds an AnalyticsService over store and cfg. It panics
// when store or cfg.Calendar is nil.
func NewAnalyticsService(store AnalyticsStore, cfg AnalyticsServiceConfig) *AnalyticsService {
	if store == nil {
		panic("services: nil AnalyticsStore")
	}
	if cfg.Calendar == nil {
		panic("services: nil AnalyticsCalendar")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &AnalyticsService{store: store, calendar: cfg.Calendar, logger: logger}
}

// --- production SQL adapter ---

// SQLAnalyticsStore adapts the repositories package to AnalyticsStore.
type SQLAnalyticsStore struct {
	db repositories.DB
}

// NewSQLAnalyticsStore returns an AnalyticsStore backed by db.
func NewSQLAnalyticsStore(db repositories.DB) *SQLAnalyticsStore {
	return &SQLAnalyticsStore{db: db}
}

var _ AnalyticsStore = (*SQLAnalyticsStore)(nil)

func (s *SQLAnalyticsStore) GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := repositories.NewTrackerRepo(s.db).GetByID(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	return t, nil
}

func (s *SQLAnalyticsStore) ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	ts, err := repositories.NewTrackerRepo(s.db).List(ctx, repositories.TrackerFilter{
		Mode:     filter.Mode,
		Archived: filter.Archived,
	})
	if err != nil {
		return nil, storeErr(err)
	}
	return ts, nil
}

func (s *SQLAnalyticsStore) ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	es, err := repositories.NewEntryRepo(s.db).ListByTracker(ctx, trackerID, repositories.EntryFilter{})
	if err != nil {
		return nil, storeErr(err)
	}
	return es, nil
}

func (s *SQLAnalyticsStore) ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error) {
	es, err := repositories.NewExitRepo(s.db).ListByTracker(ctx, trackerID, false)
	if err != nil {
		return nil, storeErr(err)
	}
	return es, nil
}

func (s *SQLAnalyticsStore) ListDailyRows(ctx context.Context, trackerID string) ([]core.DailyRow, error) {
	rows, err := repositories.NewDailyRepo(s.db).List(ctx, trackerID, nil, nil)
	if err != nil {
		return nil, storeErr(err)
	}
	return rows, nil
}

func (s *SQLAnalyticsStore) ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	hs, err := repositories.NewEntryRepo(s.db).ListHistoryByEntries(ctx, entryIDs)
	if err != nil {
		return nil, storeErr(err)
	}
	return hs, nil
}

// LatestMarks maps the latest cached close per normalized symbol to a
// core.Mark with Date = daily_closes.trade_date (session date) and AsOf =
// daily_closes.fetched_at (when the close was cached, not the session date).
func (s *SQLAnalyticsStore) LatestMarks(ctx context.Context, symbols []string) (map[string]core.Mark, error) {
	rows, err := repositories.NewDailyCloseRepo(s.db).LatestBySymbols(ctx, symbols)
	if err != nil {
		return nil, storeErr(err)
	}
	out := make(map[string]core.Mark, len(rows))
	for _, row := range rows {
		mark := core.Mark{Price: row.Close, Date: row.TradeDate}
		if !row.FetchedAt.IsZero() {
			asOf := row.FetchedAt.UTC()
			mark.AsOf = &asOf
		}
		out[normalizeSymbol(row.Symbol)] = mark
	}
	return out, nil
}

// --- filters and results ---

// TradeFilter selects trades for AnalyticsService.Trades. Zero fields do not
// filter. Symbol is matched case-insensitively (exact symbol equality), Side
// restricts LONG/SHORT, Reason matches trades with any active exit allocation
// carrying that reason, and From/To bound dates inclusively: closed trades are
// filtered on their close date (NY calendar date of the last exit, §7.2) and
// open/partially-closed trades on their entry date (NY calendar date of
// entry_time). Statuses matches any listed status.
type TradeFilter struct {
	Symbol   string
	Side     core.Side
	From     core.Date
	To       core.Date
	Reason   core.ExitReason
	Statuses []core.EntryStatus
}

// Trade is one row of the trades view: a closed trade (entry remaining
// quantity zero, aggregated across its active exits) or an open / partially
// closed lot. History is the entry's SL/TP change history, EntryCommission and
// ExitCommission break down the fees (TotalCommission is their sum), and
// RealizedR uses the same formula as core.ClosedTrade.TradeR for both closed
// and partially closed entries (realized PnL / (|entry price − initial SL| ×
// entry quantity)); it is nil when initial SL is unset or risk is zero.
// CloseTime, CloseDate and HoldingDuration are set for closed trades only.
type Trade struct {
	Status          core.EntryStatus
	Entry           core.Entry
	Exits           []core.Exit
	History         []core.EntrySLTPHistory
	RealizedPnL     decimal.Decimal
	RealizedR       *decimal.Decimal
	PlannedRR       *decimal.Decimal
	CloseTime       *time.Time
	CloseDate       *core.Date
	HoldingDuration *time.Duration
	EntryCommission decimal.Decimal
	ExitCommission  decimal.Decimal
	TotalCommission decimal.Decimal
}

// EquitySeries is the daily equity view for a date range: Rows are the daily
// rows inside the range (ascending) and Points are the aligned TWR/drawdown
// points computed on read from the range start via core.TWRSeries. When the
// range starts mid-history, the first selected row's return is excluded from
// the chain and its cumulative TWR / drawdown start at 0
// (RangeReturnBasisExcludesFirstDay).
type EquitySeries struct {
	RangeReturnBasis core.RangeReturnBasis
	Rows             []core.DailyRow
	Points           []core.TWRPoint
}

// StatsResult combines the §7.1 performance metrics and §7.2 trade statistics
// for a tracker and date range.
type StatsResult struct {
	Performance core.PerformanceMetrics
	TradeStats  core.TradeStats
}

// TrackerSummary is the per-tracker summary used by the tracker list, tracker
// detail and overview rows. LatestDate/LatestCash/LatestEquity come from the
// latest tracker_daily row (nil when there are none); TWR is the full-history
// chained return (nil without daily rows); OpenLots counts active entries with
// remaining quantity > 0; RealizedPnL is the sum of active exit allocation
// PnLs (including partial exits of open lots); WinRate is the §7.2 win rate
// over closed trades (nil when there are no closed trades).
type TrackerSummary struct {
	Tracker      core.Tracker
	LatestDate   *core.Date
	LatestCash   *decimal.Decimal
	LatestEquity *decimal.Decimal
	TWR          *decimal.Decimal
	OpenLots     int
	RealizedPnL  decimal.Decimal
	WinRate      *decimal.Decimal
}

// OverviewTracker pairs a tracker's metadata with its summary row. The
// summary is computed with the same TrackerSummary function as GET /trackers
// and GET /trackers/{id} (full-history TWR, latest equity/cash, open lots,
// realized PnL over all active exit allocations including partial exits, and
// win rate over all closed trades); the requested overview range does not
// restrict this row.
type OverviewTracker struct {
	Tracker core.Tracker
	Summary TrackerSummary
}

// OverviewResult is the aggregate overview (design §7.4) across the selected
// mode's non-archived trackers. Range applies to Combined.Performance,
// Combined.TradeStats and the combined daily rows (and therefore the combined
// TWR/drawdown series); Trackers always holds full-history TrackerSummary rows
// matching GET /trackers.
type OverviewResult struct {
	Mode     core.Mode
	Range    core.DateRange
	Combined core.AggregateOverview
	Trackers []OverviewTracker
}

// --- service methods ---

func (s *AnalyticsService) loadTracker(ctx context.Context, trackerID string) (*core.Tracker, error) {
	t, err := s.store.GetTrackerByID(ctx, trackerID)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, repositories.ErrNotFound) {
			return nil, fmt.Errorf("%w: tracker %s", ErrNotFound, trackerID)
		}
		return nil, fmt.Errorf("analytics: load tracker %s: %w", trackerID, err)
	}
	return t, nil
}

func (s *AnalyticsService) dailyRows(ctx context.Context, trackerID string) ([]core.DailyRow, error) {
	rows, err := s.store.ListDailyRows(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load daily rows %s: %w", trackerID, err)
	}
	out := make([]core.DailyRow, len(rows))
	copy(out, rows)
	sort.SliceStable(out, func(i, j int) bool { return out[i].TradeDate < out[j].TradeDate })
	return out, nil
}

func validateDateRange(rng core.DateRange) error {
	if rng.From != "" && !rng.From.Valid() {
		return validationError("from", "from must be a YYYY-MM-DD date")
	}
	if rng.To != "" && !rng.To.Valid() {
		return validationError("to", "to must be a YYYY-MM-DD date")
	}
	if rng.From != "" && rng.To != "" && rng.From > rng.To {
		return validationError("to", "to must be on or after from")
	}
	return nil
}

func normalizeTradeFilter(filter TradeFilter) (TradeFilter, error) {
	filter.Symbol = normalizeSymbol(filter.Symbol)
	filter.Side = core.Side(strings.ToUpper(strings.TrimSpace(string(filter.Side))))
	if filter.Side != "" && !filter.Side.Valid() {
		return filter, validationError("side", "side must be LONG or SHORT")
	}
	filter.Reason = core.ExitReason(strings.ToUpper(strings.TrimSpace(string(filter.Reason))))
	if filter.Reason != "" && !filter.Reason.Valid() {
		return filter, validationError("reason", "reason must be SL, TP, MANUAL or UNKNOWN")
	}
	if err := validateDateRange(core.DateRange{From: filter.From, To: filter.To}); err != nil {
		return filter, err
	}
	for i, st := range filter.Statuses {
		norm := core.EntryStatus(strings.ToUpper(strings.TrimSpace(string(st))))
		if !norm.Valid() {
			return filter, validationError("status", "status must be CLOSED, OPEN or PARTIALLY_CLOSED")
		}
		filter.Statuses[i] = norm
	}
	return filter, nil
}

func entryStatusOf(e core.Entry) core.EntryStatus {
	switch {
	case !e.RemainingQuantity.IsPositive():
		return core.EntryStatusClosed
	case e.RemainingQuantity.LessThan(e.Quantity):
		return core.EntryStatusPartiallyClosed
	default:
		return core.EntryStatusOpen
	}
}

func containsStatus(statuses []core.EntryStatus, want core.EntryStatus) bool {
	for _, st := range statuses {
		if st == want {
			return true
		}
	}
	return false
}

func activeExitsByEntry(exits []core.Exit) map[string][]core.Exit {
	out := make(map[string][]core.Exit)
	for _, ex := range exits {
		if ex.DeletedAt != nil {
			continue
		}
		out[ex.EntryID] = append(out[ex.EntryID], ex)
	}
	return out
}

func tradeRealizedR(entry core.Entry, realized decimal.Decimal) *decimal.Decimal {
	if entry.InitialSL == nil || !entry.Quantity.IsPositive() {
		return nil
	}
	riskPerUnit := entry.EntryPrice.Sub(*entry.InitialSL).Abs()
	if riskPerUnit.IsZero() {
		return nil
	}
	r := realized.DivRound(riskPerUnit.Mul(entry.Quantity), core.ReturnPlaces)
	return &r
}

func closedTradesFromEntries(entries []core.Entry, exitsByEntry map[string][]core.Exit) []core.ClosedTrade {
	out := make([]core.ClosedTrade, 0)
	for _, e := range entries {
		if e.DeletedAt != nil {
			continue
		}
		if e.RemainingQuantity.IsPositive() {
			continue
		}
		out = append(out, core.BuildClosedTrade(e, exitsByEntry[e.ID]))
	}
	return out
}

func openLotsFromEntries(entries []core.Entry) []core.OpenLot {
	out := make([]core.OpenLot, 0)
	for _, e := range entries {
		if e.DeletedAt != nil {
			continue
		}
		if e.RemainingQuantity.IsPositive() {
			out = append(out, core.BuildOpenLot(e))
		}
	}
	return out
}

func rowsInRange(rows []core.DailyRow, rng core.DateRange) []core.DailyRow {
	out := make([]core.DailyRow, 0, len(rows))
	for _, row := range rows {
		if rng.Contains(row.TradeDate) {
			out = append(out, row)
		}
	}
	return out
}

func rangeReturnBasisFor(rows []core.DailyRow, rng core.DateRange) core.RangeReturnBasis {
	if len(rows) > 0 && rng.From != "" && rng.From > rows[0].TradeDate {
		return core.RangeReturnBasisExcludesFirstDay
	}
	return core.RangeReturnBasisFullHistory
}

// Positions returns the open and partially closed lots of trackerID marked
// with the latest cached daily close per symbol (core.ComputeOpenPositions
// ordering and missing-mark behavior). Unknown trackers return ErrNotFound.
func (s *AnalyticsService) Positions(ctx context.Context, trackerID string) ([]core.OpenPosition, error) {
	if _, err := s.loadTracker(ctx, trackerID); err != nil {
		return nil, err
	}
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load entries %s: %w", trackerID, err)
	}
	lots := openLotsFromEntries(entries)
	if len(lots) == 0 {
		return core.ComputeOpenPositions(nil, nil), nil
	}
	symbols := make([]string, 0, len(lots))
	seen := make(map[string]struct{}, len(lots))
	for _, lot := range lots {
		sym := normalizeSymbol(lot.Symbol)
		if sym == "" {
			continue
		}
		if _, ok := seen[sym]; ok {
			continue
		}
		seen[sym] = struct{}{}
		symbols = append(symbols, sym)
	}
	sort.Strings(symbols)
	marks, err := s.store.LatestMarks(ctx, symbols)
	if err != nil {
		return nil, fmt.Errorf("analytics: latest marks %s: %w", trackerID, err)
	}
	return core.ComputeOpenPositions(lots, marks), nil
}

// Trades returns closed and open/partially-closed trades matching filter,
// ordered by entry_time DESC then entry ID ASC. Unknown trackers return
// ErrNotFound.
func (s *AnalyticsService) Trades(ctx context.Context, trackerID string, filter TradeFilter) ([]Trade, error) {
	normalized, err := normalizeTradeFilter(filter)
	if err != nil {
		return nil, err
	}
	if _, err := s.loadTracker(ctx, trackerID); err != nil {
		return nil, err
	}
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load entries %s: %w", trackerID, err)
	}
	exits, err := s.store.ListExitsByTracker(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load exits %s: %w", trackerID, err)
	}
	exitsByEntry := activeExitsByEntry(exits)

	out := make([]Trade, 0, len(entries))
	matchedIDs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.DeletedAt != nil {
			continue
		}
		status := entryStatusOf(e)
		if len(normalized.Statuses) > 0 && !containsStatus(normalized.Statuses, status) {
			continue
		}
		if normalized.Symbol != "" && normalizeSymbol(e.Symbol) != normalized.Symbol {
			continue
		}
		if normalized.Side != "" && e.Side != normalized.Side {
			continue
		}
		entryExits := exitsByEntry[e.ID]
		var closed *core.ClosedTrade
		if status == core.EntryStatusClosed {
			ct := core.BuildClosedTrade(e, entryExits)
			closed = &ct
		}
		// Date filter: close date for closed trades (§7.2), entry date for
		// open/partially-closed trades.
		var tradeDate core.Date
		if closed != nil {
			tradeDate = closed.CloseDate()
		} else if !e.EntryTime.IsZero() {
			tradeDate = nyDateOf(e.EntryTime)
		}
		dateFilter := core.DateRange{From: normalized.From, To: normalized.To}
		if normalized.From != "" || normalized.To != "" {
			if tradeDate == "" || !dateFilter.Contains(tradeDate) {
				continue
			}
		}
		if normalized.Reason != "" {
			matched := false
			for _, ex := range entryExits {
				if ex.Reason == normalized.Reason {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}

		realized := decimal.Zero
		exitCommission := decimal.Zero
		for _, ex := range entryExits {
			realized = realized.Add(ex.RealizedPnL)
			exitCommission = exitCommission.Add(ex.Commission)
		}
		trade := Trade{
			Status:          status,
			Entry:           e,
			Exits:           append([]core.Exit(nil), entryExits...),
			RealizedPnL:     realized,
			RealizedR:       tradeRealizedR(e, realized),
			PlannedRR:       core.PlannedRR(e),
			EntryCommission: e.Commission,
			ExitCommission:  exitCommission,
			TotalCommission: e.Commission.Add(exitCommission),
		}
		if closed != nil {
			if ct := closed.CloseTime(); !ct.IsZero() {
				c := ct
				trade.CloseTime = &c
				d := closed.HoldingDuration()
				trade.HoldingDuration = &d
			}
			if cd := closed.CloseDate(); cd != "" {
				c := cd
				trade.CloseDate = &c
			}
		}
		out = append(out, trade)
		matchedIDs = append(matchedIDs, e.ID)
	}

	if len(matchedIDs) > 0 {
		history, err := s.store.ListHistoryByEntries(ctx, matchedIDs)
		if err != nil {
			return nil, fmt.Errorf("analytics: load SL/TP history %s: %w", trackerID, err)
		}
		byEntry := make(map[string][]core.EntrySLTPHistory, len(matchedIDs))
		for _, h := range history {
			byEntry[h.EntryID] = append(byEntry[h.EntryID], h)
		}
		for i := range out {
			hs := byEntry[out[i].Entry.ID]
			sort.SliceStable(hs, func(a, b int) bool {
				if !hs[a].ChangedAt.Equal(hs[b].ChangedAt) {
					return hs[a].ChangedAt.Before(hs[b].ChangedAt)
				}
				return hs[a].ID < hs[b].ID
			})
			if hs == nil {
				hs = []core.EntrySLTPHistory{}
			}
			out[i].History = hs
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Entry.EntryTime.Equal(out[j].Entry.EntryTime) {
			return out[i].Entry.EntryTime.After(out[j].Entry.EntryTime)
		}
		return out[i].Entry.ID < out[j].Entry.ID
	})
	return out, nil
}

// Equity returns the tracker's daily rows inside rng together with the
// cumulative TWR and drawdown series computed on read from the range start
// (design §8). Unknown trackers return ErrNotFound.
func (s *AnalyticsService) Equity(ctx context.Context, trackerID string, rng core.DateRange) (*EquitySeries, error) {
	if err := validateDateRange(rng); err != nil {
		return nil, err
	}
	if _, err := s.loadTracker(ctx, trackerID); err != nil {
		return nil, err
	}
	rows, err := s.dailyRows(ctx, trackerID)
	if err != nil {
		return nil, err
	}
	points := core.TWRSeries(rows, rng)
	selected := rowsInRange(rows, rng)
	return &EquitySeries{
		RangeReturnBasis: rangeReturnBasisFor(rows, rng),
		Rows:             selected,
		Points:           points,
	}, nil
}

// Stats returns the §7.1 performance metrics and §7.2 trade statistics for
// trackerID over rng. Open-lot days for the exposure metric are computed from
// the active entries/exits with effective trade dates from the cached
// calendar. Unknown trackers return ErrNotFound.
func (s *AnalyticsService) Stats(ctx context.Context, trackerID string, rng core.DateRange) (*StatsResult, error) {
	if err := validateDateRange(rng); err != nil {
		return nil, err
	}
	if _, err := s.loadTracker(ctx, trackerID); err != nil {
		return nil, err
	}
	rows, err := s.dailyRows(ctx, trackerID)
	if err != nil {
		return nil, err
	}
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load entries %s: %w", trackerID, err)
	}
	exits, err := s.store.ListExitsByTracker(ctx, trackerID)
	if err != nil {
		return nil, fmt.Errorf("analytics: load exits %s: %w", trackerID, err)
	}
	lotDays, err := s.openLotDays(ctx, rows, entries, exits)
	if err != nil {
		return nil, err
	}
	perf := core.ComputePerformance(core.PerformanceInput{
		Rows:        rows,
		Range:       rng,
		OpenLotDays: lotDays,
	})
	closed := closedTradesFromEntries(entries, activeExitsByEntry(exits))
	stats := core.ComputeTradeStats(closed, rng)
	return &StatsResult{Performance: perf, TradeStats: stats}, nil
}

// openLotDays computes core.OpenLotDays over rows using calendar sessions for
// the effective dates of the active entries and exits. No calendar calls are
// made when there are no rows or no active entries with positive quantity.
func (s *AnalyticsService) openLotDays(ctx context.Context, rows []core.DailyRow, entries []core.Entry, exits []core.Exit) (map[core.Date]int, error) {
	if len(rows) == 0 {
		return map[core.Date]int{}, nil
	}
	usable := false
	for _, e := range entries {
		if e.DeletedAt == nil && e.Quantity.IsPositive() {
			usable = true
			break
		}
	}
	if !usable {
		return core.OpenLotDays(rows, nil, nil, nil)
	}
	minD, maxD, ok := analyticsEventDates(entries, exits)
	if !ok {
		return nil, errors.New("analytics: open lot days: ledger events have no timestamps")
	}
	from := minD
	to := addCalendarDays(maxD, valuationCalendarForwardDays)
	sessions, err := s.calendar.EnsureSessions(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("analytics: ensure calendar %s..%s: %w", from, to, err)
	}
	cal, err := newMemoryCalendar(sessions)
	if err != nil {
		return nil, fmt.Errorf("analytics: build calendar %s..%s: %w", from, to, err)
	}
	counts, err := core.OpenLotDays(rows, entries, exits, cal)
	if err != nil {
		return nil, fmt.Errorf("analytics: open lot days: %w", err)
	}
	return counts, nil
}

// analyticsEventDates returns the earliest/latest New York calendar date among
// the active entries (positive quantity) and active exits used by
// core.OpenLotDays.
func analyticsEventDates(entries []core.Entry, exits []core.Exit) (minD, maxD core.Date, ok bool) {
	consider := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		d := nyDateOf(ts)
		if !d.Valid() {
			return
		}
		if !ok {
			minD, maxD, ok = d, d, true
			return
		}
		if d < minD {
			minD = d
		}
		if d > maxD {
			maxD = d
		}
	}
	for _, e := range entries {
		if e.DeletedAt != nil || !e.Quantity.IsPositive() {
			continue
		}
		consider(e.EntryTime)
	}
	for _, x := range exits {
		if x.DeletedAt != nil {
			continue
		}
		consider(x.ExitTime)
	}
	return minD, maxD, ok
}

// TrackerSummary computes the list/detail summary fields for one tracker.
func (s *AnalyticsService) TrackerSummary(ctx context.Context, t core.Tracker) (TrackerSummary, error) {
	out := TrackerSummary{Tracker: t}
	rows, err := s.dailyRows(ctx, t.ID)
	if err != nil {
		return out, err
	}
	entries, err := s.store.ListEntriesByTracker(ctx, t.ID)
	if err != nil {
		return out, fmt.Errorf("analytics: load entries %s: %w", t.ID, err)
	}
	exits, err := s.store.ListExitsByTracker(ctx, t.ID)
	if err != nil {
		return out, fmt.Errorf("analytics: load exits %s: %w", t.ID, err)
	}
	return buildTrackerSummary(t, rows, entries, exits), nil
}

// buildTrackerSummary computes the TrackerSummary fields from already loaded,
// trade_date-sorted daily rows and the tracker's active ledger rows. TWR
// chains the stored daily returns over the full history (the same result as
// core.ComputePerformance on the full range, without computing the other
// performance metrics).
func buildTrackerSummary(t core.Tracker, rows []core.DailyRow, entries []core.Entry, exits []core.Exit) TrackerSummary {
	out := TrackerSummary{Tracker: t}
	if n := len(rows); n > 0 {
		last := rows[n-1]
		d, c, e := last.TradeDate, last.Cash, last.Equity
		out.LatestDate, out.LatestCash, out.LatestEquity = &d, &c, &e
		one := decimal.NewFromInt(1)
		index := one
		for _, row := range rows {
			index = index.Mul(one.Add(row.DailyReturn))
		}
		twr := index.Sub(one)
		out.TWR = &twr
	}
	activeEntries := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if e.DeletedAt != nil {
			continue
		}
		activeEntries[e.ID] = struct{}{}
		if e.RemainingQuantity.IsPositive() {
			out.OpenLots++
		}
	}
	for _, ex := range exits {
		if ex.DeletedAt != nil {
			continue
		}
		if _, ok := activeEntries[ex.EntryID]; !ok {
			continue
		}
		out.RealizedPnL = out.RealizedPnL.Add(ex.RealizedPnL)
	}
	closed := closedTradesFromEntries(entries, activeExitsByEntry(exits))
	if len(closed) > 0 {
		stats := core.ComputeTradeStats(closed, core.DateRange{})
		out.WinRate = stats.WinRate
	}
	return out
}

// TrackerSummaries computes TrackerSummary for each tracker in order.
func (s *AnalyticsService) TrackerSummaries(ctx context.Context, trackers []core.Tracker) ([]TrackerSummary, error) {
	out := make([]TrackerSummary, 0, len(trackers))
	for _, t := range trackers {
		sum, err := s.TrackerSummary(ctx, t)
		if err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, nil
}

// Overview computes the aggregate overview (design §7.4) across the non-
// archived trackers in mode ("" defaults to live). Combined daily rows, TWR,
// performance, pooled closed-trade stats, pooled marked open positions and
// the aggregate summary are produced by core.ComputeAggregateOverview using
// rng; rng therefore scopes the combined performance metrics, pooled trade
// statistics, combined TWR/drawdown series and per-tracker aggregate inputs.
// The returned Trackers rows reuse buildTrackerSummary (the same full-history
// TrackerSummary as GET /trackers and GET /trackers/{id}), so their latest
// equity/cash, TWR, open lots, realized PnL (including partial exits) and win
// rate are independent of rng. Unknown modes return a validation error (400).
func (s *AnalyticsService) Overview(ctx context.Context, mode core.Mode, rng core.DateRange) (*OverviewResult, error) {
	if err := validateDateRange(rng); err != nil {
		return nil, err
	}
	if mode == "" {
		mode = core.ModeLive
	}
	if !mode.Valid() {
		return nil, validationError("mode", "mode must be live or backtest")
	}
	archived := false
	trackers, err := s.store.ListTrackers(ctx, TrackerFilter{Mode: &mode, Archived: &archived})
	if err != nil {
		return nil, fmt.Errorf("analytics: list trackers: %w", err)
	}
	inputs := make([]core.AggregateTrackerInput, 0, len(trackers))
	summaries := make([]TrackerSummary, 0, len(trackers))
	symbolSet := make(map[string]struct{})
	for i := range trackers {
		t := &trackers[i]
		rows, err := s.dailyRows(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		entries, err := s.store.ListEntriesByTracker(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("analytics: load entries %s: %w", t.ID, err)
		}
		exits, err := s.store.ListExitsByTracker(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("analytics: load exits %s: %w", t.ID, err)
		}
		lotDays, err := s.openLotDays(ctx, rows, entries, exits)
		if err != nil {
			return nil, err
		}
		exitsByEntry := activeExitsByEntry(exits)
		lots := openLotsFromEntries(entries)
		for _, lot := range lots {
			if sym := normalizeSymbol(lot.Symbol); sym != "" {
				symbolSet[sym] = struct{}{}
			}
		}
		inputs = append(inputs, core.AggregateTrackerInput{
			TrackerID:   t.ID,
			Rows:        rows,
			Trades:      closedTradesFromEntries(entries, exitsByEntry),
			OpenLots:    lots,
			OpenLotDays: lotDays,
		})
		summaries = append(summaries, buildTrackerSummary(*t, rows, entries, exits))
	}

	var marks map[string]core.Mark
	if len(symbolSet) > 0 {
		symbols := make([]string, 0, len(symbolSet))
		for sym := range symbolSet {
			symbols = append(symbols, sym)
		}
		sort.Strings(symbols)
		marks, err = s.store.LatestMarks(ctx, symbols)
		if err != nil {
			return nil, fmt.Errorf("analytics: latest marks: %w", err)
		}
	}

	combined := core.ComputeAggregateOverview(core.AggregateInput{
		Trackers: inputs,
		Marks:    marks,
		Range:    rng,
	})
	result := &OverviewResult{
		Mode:     mode,
		Range:    rng,
		Combined: combined,
		Trackers: make([]OverviewTracker, 0, len(trackers)),
	}
	for i := range trackers {
		result.Trackers = append(result.Trackers, OverviewTracker{
			Tracker: trackers[i],
			Summary: summaries[i],
		})
	}
	return result, nil
}
