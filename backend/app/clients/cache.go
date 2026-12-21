package clients

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// DailyCloseStore is the narrow persistence port the cached market-data
// source uses for daily_closes. *repositories.DailyCloseRepo satisfies it.
type DailyCloseStore interface {
	GetRange(ctx context.Context, symbols []string, from, to core.Date) ([]models.DailyClose, error)
	UpsertBatch(ctx context.Context, rows []models.DailyClose) error
}

// MarketDayStore is the narrow persistence port the cached market-data
// source uses for market_days. *repositories.MarketDayRepo satisfies it.
type MarketDayStore interface {
	Get(ctx context.Context, date core.Date) (*models.MarketDay, error)
	UpsertBatch(ctx context.Context, rows []models.MarketDay) error
}

var (
	_ DailyCloseStore = (*repositories.DailyCloseRepo)(nil)
	_ MarketDayStore  = (*repositories.MarketDayRepo)(nil)
)

// maxHorizonLookback bounds the walk backwards from "today" when finding the
// last completed session. US markets never close for more than a handful of
// consecutive calendar days, so 30 is a generous safety net against a broken
// calendar that reports no trading days at all.
const maxHorizonLookback = 30

// CacheOption configures a CachedSource.
type CacheOption func(*CachedSource)

// WithClock overrides the clock used for FetchedAt timestamps and for the live
// horizon (daily_closes finality). Defaults to time.Now.
func WithClock(clock func() time.Time) CacheOption {
	return func(c *CachedSource) {
		if clock != nil {
			c.now = clock
		}
	}
}

// WithLogger overrides the logger used for per-symbol market-data failures.
// Defaults to slog.Default.
func WithLogger(logger *slog.Logger) CacheOption {
	return func(c *CachedSource) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// CachedSource is a PriceSource decorator that caches market-calendar answers
// in market_days and raw daily closes in daily_closes (design §6.2, §6.5).
//
// Calendar answers are cached forever: Session checks market_days first and
// only calls the underlying PriceSource on a miss, then upserts the row. A
// calendar fetch failure propagates as an error.
//
// DailyBars is a cached equivalent of PriceSource.DailyBars with the same
// signature so it can be wired wherever a PriceSource is expected:
//   - from and to are date markers (formatted as YYYY-MM-DD in their own
//     Location, matching PriceSource.DailyBars); UTC-midnight or NY-midnight
//     values are recommended.
//   - to is clamped to the last completed session (see LastCompletedSession),
//     so today's forming bar is never fetched, stored, or returned.
//   - Only trading dates from the cached calendar are considered missing;
//     weekends and holidays are never treated as gaps.
//   - Missing (symbol, trade_date) pairs are grouped into contiguous
//     trading-date ranges per symbol, then symbols sharing the same range are
//     fetched together in one underlying DailyBars call. Fetched bars are
//     filtered to [from, effective to] and trading dates, then upserted into
//     daily_closes.
//   - Per-symbol upstream failures are returned in the error map and logged;
//     they do not fail the call. Request/transport failures from the
//     underlying source, calendar failures, and store failures are returned as
//     the overall error with nil maps.
//   - The returned bars merge cached and newly fetched closes, sorted by
//     TradeDate ascending. Cached bars have an empty Source because
//     daily_closes does not store provenance.
//   - Every requested (normalized) symbol appears in the returned bars map,
//     with an empty slice when it has no cached/fetched bars, including when
//     it failed; callers must consult the error map to distinguish a failed
//     symbol from one with no data.
type CachedSource struct {
	source   PriceSource
	daily    DailyCloseStore
	calendar MarketDayStore
	now      func() time.Time
	logger   *slog.Logger
}

// NewCachedSource returns a CachedSource backed by the production
// repositories.
func NewCachedSource(source PriceSource, dailyCloses *repositories.DailyCloseRepo, marketDays *repositories.MarketDayRepo, opts ...CacheOption) *CachedSource {
	return newCachedSource(source, dailyCloses, marketDays, opts...)
}

func newCachedSource(source PriceSource, daily DailyCloseStore, calendar MarketDayStore, opts ...CacheOption) *CachedSource {
	c := &CachedSource{
		source:   source,
		daily:    daily,
		calendar: calendar,
		now:      time.Now,
		logger:   slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

var _ PriceSource = (*CachedSource)(nil)

// Session returns the exchange session for the calendar date carried by date.
// date is a date marker formatted as YYYY-MM-DD in its own Location (same
// convention as MDSSource.Session). The market_days cache is checked first;
// on a miss the underlying source is called and the answer is upserted.
// Cached calendar rows never expire.
func (c *CachedSource) Session(ctx context.Context, date time.Time) (Session, error) {
	return c.sessionDate(ctx, dateFromMarker(date))
}

// EnsureSessions returns the cached/fetched sessions for every calendar date
// in [from, to], in ascending date order, including weekends and holidays.
// Only dates missing from market_days are fetched from the underlying source;
// any calendar failure fails the whole call.
func (c *CachedSource) EnsureSessions(ctx context.Context, from, to core.Date) ([]Session, error) {
	dates, err := dateRange(from, to)
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, 0, len(dates))
	for _, date := range dates {
		sess, err := c.sessionDate(ctx, date)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}
	return sessions, nil
}

// LastCompletedSession resolves the live valuation horizon: the most recent
// session whose close (regular or early) is at or before now. now is converted
// to America/New_York to determine today's local calendar date. If today is a
// trading day and now >= its session_close_utc, today is the completed
// session; otherwise the walk goes back to the previous trading day, skipping
// weekends and holidays. Calendar failures propagate. A zero now uses the
// injected clock.
func (c *CachedSource) LastCompletedSession(ctx context.Context, now time.Time) (core.Date, error) {
	if now.IsZero() {
		now = c.now()
	}
	local := now.In(newYork())
	today := core.Date(local.Format(core.DateLayout))

	sess, err := c.sessionDate(ctx, today)
	if err != nil {
		return "", err
	}
	if sess.IsTradingDay {
		if sess.SessionCloseUTC == nil {
			return "", fmt.Errorf("clients: trading day %s has no session close", today)
		}
		if !now.Before(*sess.SessionCloseUTC) {
			return today, nil
		}
	}

	t, err := time.Parse(core.DateLayout, string(today))
	if err != nil {
		return "", fmt.Errorf("clients: parse date %q: %w", today, err)
	}
	for i := 0; i < maxHorizonLookback; i++ {
		t = t.AddDate(0, 0, -1)
		date := core.Date(t.Format(core.DateLayout))
		sess, err := c.sessionDate(ctx, date)
		if err != nil {
			return "", err
		}
		if sess.IsTradingDay {
			return date, nil
		}
	}
	return "", fmt.Errorf("clients: no trading day found within %d days before %s", maxHorizonLookback, today)
}

// DailyBars fetches raw daily closes for symbols from the daily_closes cache,
// fetching only missing trading-date ranges from the underlying source and
// upserting them. See CachedSource for the exact semantics.
func (c *CachedSource) DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]Bar, map[string]error, error) {
	normalized := normalizeSymbols(symbols)
	if len(normalized) == 0 {
		return map[string][]Bar{}, map[string]error{}, nil
	}
	fromDate := dateFromMarker(from)
	toDate := dateFromMarker(to)
	if fromDate > toDate {
		return emptyBars(normalized), map[string]error{}, nil
	}

	now := c.now()
	horizon, err := c.LastCompletedSession(ctx, now)
	if err != nil {
		return nil, nil, fmt.Errorf("clients: resolve live horizon: %w", err)
	}
	effectiveTo := toDate
	if horizon < effectiveTo {
		effectiveTo = horizon
	}
	if fromDate > effectiveTo {
		return emptyBars(normalized), map[string]error{}, nil
	}

	sessions, err := c.EnsureSessions(ctx, fromDate, effectiveTo)
	if err != nil {
		return nil, nil, fmt.Errorf("clients: ensure calendar %s..%s: %w", fromDate, effectiveTo, err)
	}
	tradingDates := make([]core.Date, 0, len(sessions))
	tradingSet := make(map[core.Date]struct{}, len(sessions))
	for _, sess := range sessions {
		if sess.IsTradingDay {
			tradingDates = append(tradingDates, sess.Date)
			tradingSet[sess.Date] = struct{}{}
		}
	}
	if len(tradingDates) == 0 {
		return emptyBars(normalized), map[string]error{}, nil
	}

	cachedRows, err := c.daily.GetRange(ctx, normalized, fromDate, effectiveTo)
	if err != nil {
		return nil, nil, fmt.Errorf("clients: load cached daily closes: %w", err)
	}
	merged := make(map[string]map[core.Date]Bar, len(normalized))
	for _, sym := range normalized {
		merged[sym] = make(map[core.Date]Bar)
	}
	for _, row := range cachedRows {
		sym := normalizeSymbol(row.Symbol)
		if _, ok := merged[sym]; !ok {
			continue
		}
		if _, ok := tradingSet[row.TradeDate]; !ok {
			continue
		}
		merged[sym][row.TradeDate] = Bar{TradeDate: row.TradeDate, Close: row.Close}
	}

	// Group missing trading dates into contiguous ranges. Symbols needing the
	// same range are fetched together in one underlying call.
	type rangeKey struct{ from, to core.Date }
	groups := make(map[rangeKey][]string)
	for _, sym := range normalized {
		have := merged[sym]
		missing := make([]int, 0, len(tradingDates))
		for i, date := range tradingDates {
			if _, ok := have[date]; !ok {
				missing = append(missing, i)
			}
		}
		if len(missing) == 0 {
			continue
		}
		start, prev := missing[0], missing[0]
		addGroup := func(a, b int) {
			key := rangeKey{from: tradingDates[a], to: tradingDates[b]}
			groups[key] = append(groups[key], sym)
		}
		for _, idx := range missing[1:] {
			if idx == prev+1 {
				prev = idx
				continue
			}
			addGroup(start, prev)
			start, prev = idx, idx
		}
		addGroup(start, prev)
	}

	keys := make([]rangeKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].from != keys[j].from {
			return keys[i].from < keys[j].from
		}
		return keys[i].to < keys[j].to
	})

	fetchedAt := now.UTC()
	errs := make(map[string]error)
	for _, key := range keys {
		groupSymbols := groups[key]
		bars, symErrs, err := c.source.DailyBars(ctx, groupSymbols, dateMarker(key.from), dateMarker(key.to))
		if err != nil {
			return nil, nil, fmt.Errorf("clients: fetch daily bars %s..%s: %w", key.from, key.to, err)
		}
		wanted := make(map[string]struct{}, len(groupSymbols))
		for _, sym := range groupSymbols {
			wanted[sym] = struct{}{}
		}
		for sym, e := range symErrs {
			norm := normalizeSymbol(sym)
			if _, ok := wanted[norm]; !ok {
				continue
			}
			errs[norm] = e
			c.logger.Warn("marketdata: per-symbol daily bars failed",
				"symbol", norm, "from", key.from, "to", key.to, "err", e)
		}

		// Filter to the requested range, trading dates and completed horizon,
		// ignoring any out-of-window/holiday/forming bars.
		upsertByKey := make(map[string]models.DailyClose)
		fetchedBySymbol := make(map[string]map[core.Date]Bar)
		for sym, list := range bars {
			norm := normalizeSymbol(sym)
			if _, ok := wanted[norm]; !ok {
				continue
			}
			for _, bar := range list {
				if bar.TradeDate < key.from || bar.TradeDate > key.to {
					continue
				}
				if bar.TradeDate < fromDate || bar.TradeDate > effectiveTo {
					continue
				}
				if _, ok := tradingSet[bar.TradeDate]; !ok {
					continue
				}
				if fetchedBySymbol[norm] == nil {
					fetchedBySymbol[norm] = make(map[core.Date]Bar)
				}
				fetchedBySymbol[norm][bar.TradeDate] = bar
				rowKey := norm + "|" + string(bar.TradeDate)
				upsertByKey[rowKey] = models.DailyClose{
					Symbol:    norm,
					TradeDate: bar.TradeDate,
					Close:     bar.Close,
					FetchedAt: fetchedAt,
				}
			}
		}
		if len(upsertByKey) > 0 {
			rows := make([]models.DailyClose, 0, len(upsertByKey))
			for _, row := range upsertByKey {
				rows = append(rows, row)
			}
			sort.Slice(rows, func(i, j int) bool {
				if rows[i].Symbol != rows[j].Symbol {
					return rows[i].Symbol < rows[j].Symbol
				}
				return rows[i].TradeDate < rows[j].TradeDate
			})
			if err := c.daily.UpsertBatch(ctx, rows); err != nil {
				return nil, nil, fmt.Errorf("clients: cache daily closes: %w", err)
			}
		}
		for sym, byDate := range fetchedBySymbol {
			for date, bar := range byDate {
				merged[sym][date] = bar
			}
		}
	}

	out := make(map[string][]Bar, len(normalized))
	for _, sym := range normalized {
		byDate := merged[sym]
		list := make([]Bar, 0, len(byDate))
		for _, bar := range byDate {
			list = append(list, bar)
		}
		sort.Slice(list, func(i, j int) bool {
			return list[i].TradeDate < list[j].TradeDate
		})
		out[sym] = list
	}
	return out, errs, nil
}

// sessionDate returns the session for one core.Date, using the market_days
// cache first and fetching/upserting on a miss.
func (c *CachedSource) sessionDate(ctx context.Context, date core.Date) (Session, error) {
	if !date.Valid() {
		return Session{}, fmt.Errorf("clients: invalid calendar date %q", date)
	}
	row, err := c.calendar.Get(ctx, date)
	if err == nil {
		return sessionFromRow(row), nil
	}
	if !errors.Is(err, repositories.ErrNotFound) {
		return Session{}, fmt.Errorf("clients: read market_days %s: %w", date, err)
	}

	sess, err := c.source.Session(ctx, dateMarker(date))
	if err != nil {
		return Session{}, fmt.Errorf("clients: fetch calendar %s: %w", date, err)
	}
	// Normalize to the requested date so miss and cache-hit paths agree and
	// callers can rely on EnsureSessions returning one session per date.
	sess.Date = date
	if sess.SessionCloseUTC != nil {
		closeUTC := sess.SessionCloseUTC.UTC()
		sess.SessionCloseUTC = &closeUTC
	}
	row = &models.MarketDay{
		TradeDate:       date,
		Status:          sess.Status,
		IsTradingDay:    sess.IsTradingDay,
		SessionCloseUTC: copyTimePtr(sess.SessionCloseUTC),
		FetchedAt:       c.now().UTC(),
	}
	if err := c.calendar.UpsertBatch(ctx, []models.MarketDay{*row}); err != nil {
		return Session{}, fmt.Errorf("clients: cache market day %s: %w", date, err)
	}
	return sess, nil
}

func sessionFromRow(row *models.MarketDay) Session {
	sess := Session{
		Date:         row.TradeDate,
		Status:       row.Status,
		IsTradingDay: row.IsTradingDay,
		// market_days has no is_early_close column, so IsEarlyClose is
		// reconstructed from the persisted status ("early_close" per the
		// market-data-service calendar schema).
		IsEarlyClose: row.Status == "early_close",
	}
	if row.SessionCloseUTC != nil {
		closeUTC := row.SessionCloseUTC.UTC()
		sess.SessionCloseUTC = &closeUTC
	}
	return sess
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := t.UTC()
	return &cp
}

// dateFromMarker interprets t as a YYYY-MM-DD date marker in its own
// Location, matching MDSSource's formatting convention.
func dateFromMarker(t time.Time) core.Date {
	return core.Date(t.Format(core.DateLayout))
}

// dateMarker returns the UTC-midnight time.Time for a core.Date, suitable for
// passing to PriceSource methods as a date marker.
func dateMarker(date core.Date) time.Time {
	t, err := time.Parse(core.DateLayout, string(date))
	if err != nil {
		return time.Time{}
	}
	return t
}

// dateRange expands [from, to] into one core.Date per calendar day. An empty
// slice is returned when from > to.
func dateRange(from, to core.Date) ([]core.Date, error) {
	if !from.Valid() {
		return nil, fmt.Errorf("clients: invalid from date %q", from)
	}
	if !to.Valid() {
		return nil, fmt.Errorf("clients: invalid to date %q", to)
	}
	if from > to {
		return []core.Date{}, nil
	}
	start, err := time.Parse(core.DateLayout, string(from))
	if err != nil {
		return nil, fmt.Errorf("clients: parse from date %q: %w", from, err)
	}
	end, err := time.Parse(core.DateLayout, string(to))
	if err != nil {
		return nil, fmt.Errorf("clients: parse to date %q: %w", to, err)
	}
	out := make([]core.Date, 0, int(end.Sub(start)/(24*time.Hour))+1)
	for t := start; !t.After(end); t = t.AddDate(0, 0, 1) {
		out = append(out, core.Date(t.Format(core.DateLayout)))
	}
	return out, nil
}

func emptyBars(symbols []string) map[string][]Bar {
	out := make(map[string][]Bar, len(symbols))
	for _, sym := range symbols {
		out[sym] = []Bar{}
	}
	return out
}

// normalizeSymbol normalizes a single symbol the same way normalizeSymbols
// does for slices.
func normalizeSymbol(symbol string) string {
	return strings.ToUpper(strings.TrimSpace(symbol))
}
