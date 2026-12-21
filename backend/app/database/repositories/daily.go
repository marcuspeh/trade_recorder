package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

// tracker_daily

const dailyColumns = "tracker_id, trade_date, cash, positions_value, equity, " +
	"external_flow, daily_return, flags, computed_at"

const upsertDailyRowPlaceholder = "(?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"

const upsertDailySQLPrefix = "INSERT INTO tracker_daily (" + dailyColumns + ") VALUES "

const upsertDailySQLSuffix = " AS new ON DUPLICATE KEY UPDATE " +
	"cash = new.cash, positions_value = new.positions_value, equity = new.equity, " +
	"external_flow = new.external_flow, daily_return = new.daily_return, " +
	"flags = new.flags, computed_at = new.computed_at"

// DailyRepo queries tracker_daily.
type DailyRepo struct {
	q Querier
}

// NewDailyRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewDailyRepo(q Querier) *DailyRepo {
	return &DailyRepo{q: q}
}

// UpsertBatch inserts or replaces daily rows in one multi-row statement
// (tracker_daily is keyed by (tracker_id, trade_date)). ComputedAt falls back
// to the database clock when zero.
func (r *DailyRepo) UpsertBatch(ctx context.Context, rows []core.DailyRow) error {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(upsertDailySQLPrefix)
	args := make([]any, 0, len(rows)*9)
	for i, row := range rows {
		if err := validateDate(row.TradeDate); err != nil {
			return err
		}
		flags, err := jsonStringsArg(row.Flags)
		if err != nil {
			return fmt.Errorf("tracker_daily: encode flags: %w", err)
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(upsertDailyRowPlaceholder)
		args = append(args,
			row.TrackerID,
			dateArg(row.TradeDate),
			decArg(row.Cash),
			decArg(row.PositionsValue),
			decArg(row.Equity),
			decArg(row.ExternalFlow),
			decArg(row.DailyReturn),
			flags,
			timeOrNilArg(row.ComputedAt),
		)
	}
	b.WriteString(upsertDailySQLSuffix)
	if _, err := r.q.ExecContext(ctx, b.String(), args...); err != nil {
		return fmt.Errorf("tracker_daily: upsert batch: %w", err)
	}
	return nil
}

// DeleteFromDate deletes a tracker's daily rows on or after fromDate
// (trade_date >= fromDate), used when rebuilding from a dirty date.
func (r *DailyRepo) DeleteFromDate(ctx context.Context, trackerID string, fromDate core.Date) error {
	if err := validateDate(fromDate); err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx,
		"DELETE FROM tracker_daily WHERE tracker_id = ? AND trade_date >= ?",
		trackerID, dateArg(fromDate),
	); err != nil {
		return fmt.Errorf("tracker_daily: delete from date: %w", err)
	}
	return nil
}

// DeleteForTracker deletes every daily row for a tracker, used by a full
// rebuild when no dirty marker bounds the replaced range.
func (r *DailyRepo) DeleteForTracker(ctx context.Context, trackerID string) error {
	if _, err := r.q.ExecContext(ctx,
		"DELETE FROM tracker_daily WHERE tracker_id = ?",
		trackerID,
	); err != nil {
		return fmt.Errorf("tracker_daily: delete for tracker: %w", err)
	}
	return nil
}

// DeleteAfterDate deletes a tracker's daily rows strictly after date
// (trade_date > date), used to trim rows beyond the new valuation horizon.
func (r *DailyRepo) DeleteAfterDate(ctx context.Context, trackerID string, date core.Date) error {
	if err := validateDate(date); err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx,
		"DELETE FROM tracker_daily WHERE tracker_id = ? AND trade_date > ?",
		trackerID, dateArg(date),
	); err != nil {
		return fmt.Errorf("tracker_daily: delete after date: %w", err)
	}
	return nil
}

// List returns a tracker's daily rows ordered by trade_date ASC. From and To
// bound trade_date inclusively when non-nil.
func (r *DailyRepo) List(ctx context.Context, trackerID string, from, to *core.Date) ([]core.DailyRow, error) {
	if err := validateDatePtr(from); err != nil {
		return nil, err
	}
	if err := validateDatePtr(to); err != nil {
		return nil, err
	}
	query := "SELECT " + dailyColumns + " FROM tracker_daily WHERE tracker_id = ?"
	args := []any{trackerID}
	if from != nil {
		query += " AND trade_date >= ?"
		args = append(args, dateArg(*from))
	}
	if to != nil {
		query += " AND trade_date <= ?"
		args = append(args, dateArg(*to))
	}
	query += " ORDER BY trade_date ASC"

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("tracker_daily: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.DailyRow, 0)
	for rows.Next() {
		row, err := scanDailyRow(rows)
		if err != nil {
			return nil, fmt.Errorf("tracker_daily: scan: %w", err)
		}
		out = append(out, *row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tracker_daily: list: %w", err)
	}
	return out, nil
}

// GetLastDate returns the latest trade_date stored for a tracker, or nil when
// the tracker has no daily rows yet.
func (r *DailyRepo) GetLastDate(ctx context.Context, trackerID string) (*core.Date, error) {
	var raw any
	if err := r.q.QueryRowContext(ctx,
		"SELECT MAX(trade_date) FROM tracker_daily WHERE tracker_id = ?", trackerID,
	).Scan(&raw); err != nil {
		return nil, mapNotFound(err, "tracker_daily last date for "+trackerID)
	}
	d, err := models.DatePtr(raw)
	if err != nil {
		return nil, fmt.Errorf("tracker_daily: last date: %w", err)
	}
	return d, nil
}

func scanDailyRow(sc models.ScanRow) (*core.DailyRow, error) {
	var (
		row                                             core.DailyRow
		tradeDateRaw                                    any
		cash, positions, equity, externalFlow, dailyRet sql.NullString
		flagsRaw                                        []byte
		computedAt                                      time.Time
	)
	if err := sc.Scan(
		&row.TrackerID, &tradeDateRaw, &cash, &positions, &equity,
		&externalFlow, &dailyRet, &flagsRaw, &computedAt,
	); err != nil {
		return nil, err
	}
	var err error
	if row.TradeDate, err = models.Date(tradeDateRaw); err != nil {
		return nil, fmt.Errorf("tracker_daily.trade_date: %w", err)
	}
	if row.Cash, err = models.Decimal(cash); err != nil {
		return nil, fmt.Errorf("tracker_daily.cash: %w", err)
	}
	if row.PositionsValue, err = models.Decimal(positions); err != nil {
		return nil, fmt.Errorf("tracker_daily.positions_value: %w", err)
	}
	if row.Equity, err = models.Decimal(equity); err != nil {
		return nil, fmt.Errorf("tracker_daily.equity: %w", err)
	}
	if row.ExternalFlow, err = models.Decimal(externalFlow); err != nil {
		return nil, fmt.Errorf("tracker_daily.external_flow: %w", err)
	}
	if row.DailyReturn, err = models.Decimal(dailyRet); err != nil {
		return nil, fmt.Errorf("tracker_daily.daily_return: %w", err)
	}
	if row.Flags, err = models.JSONStrings(flagsRaw); err != nil {
		return nil, fmt.Errorf("tracker_daily.flags: %w", err)
	}
	row.ComputedAt = models.TimeUTC(computedAt)
	return &row, nil
}

// daily_closes

const dailyCloseColumns = "symbol, trade_date, `close`, fetched_at"

const upsertDailyCloseRowPlaceholder = "(?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"

const upsertDailyCloseSQLPrefix = "INSERT INTO daily_closes (" + dailyCloseColumns + ") VALUES "

const upsertDailyCloseSQLSuffix = " AS new ON DUPLICATE KEY UPDATE " +
	"`close` = new.`close`, fetched_at = new.fetched_at"

// DailyCloseRepo queries the daily_closes market-data cache.
type DailyCloseRepo struct {
	q Querier
}

// NewDailyCloseRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewDailyCloseRepo(q Querier) *DailyCloseRepo {
	return &DailyCloseRepo{q: q}
}

// GetRange returns cached closes for symbols in the inclusive trade-date
// range [from, to], ordered by (symbol, trade_date) ASC. An empty symbols
// slice returns an empty result without querying.
func (r *DailyCloseRepo) GetRange(ctx context.Context, symbols []string, from, to core.Date) ([]models.DailyClose, error) {
	if len(symbols) == 0 {
		return []models.DailyClose{}, nil
	}
	if err := validateDate(from); err != nil {
		return nil, err
	}
	if err := validateDate(to); err != nil {
		return nil, err
	}
	query := "SELECT " + dailyCloseColumns + " FROM daily_closes WHERE symbol IN " +
		placeholders(len(symbols)) + " AND trade_date >= ? AND trade_date <= ? " +
		"ORDER BY symbol ASC, trade_date ASC"
	args := make([]any, 0, len(symbols)+2)
	for _, s := range symbols {
		args = append(args, s)
	}
	args = append(args, dateArg(from), dateArg(to))

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("daily_closes: get range: %w", err)
	}
	defer rows.Close()

	out := make([]models.DailyClose, 0)
	for rows.Next() {
		c, err := scanDailyClose(rows)
		if err != nil {
			return nil, fmt.Errorf("daily_closes: scan: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("daily_closes: get range: %w", err)
	}
	return out, nil
}

// LatestBySymbols returns the most recent cached close for each requested
// symbol (the row with the maximum trade_date per symbol), ordered by symbol
// ASC. An empty symbols slice returns an empty result without querying.
// latestDailyClosesSQLPrefix and latestDailyClosesSQLSuffix build the
// LatestBySymbols query; the symbol placeholder list is spliced between them.
const (
	latestDailyClosesSQLPrefix = "SELECT dc.symbol, dc.trade_date, dc.`close`, dc.fetched_at " +
		"FROM daily_closes dc JOIN (SELECT symbol, MAX(trade_date) AS trade_date " +
		"FROM daily_closes WHERE symbol IN "
	latestDailyClosesSQLSuffix = " GROUP BY symbol) latest ON latest.symbol = dc.symbol AND latest.trade_date = dc.trade_date " +
		"ORDER BY dc.symbol ASC"
)

func (r *DailyCloseRepo) LatestBySymbols(ctx context.Context, symbols []string) ([]models.DailyClose, error) {
	if len(symbols) == 0 {
		return []models.DailyClose{}, nil
	}
	query := latestDailyClosesSQLPrefix + placeholders(len(symbols)) + latestDailyClosesSQLSuffix
	args := make([]any, len(symbols))
	for i, s := range symbols {
		args[i] = s
	}

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("daily_closes: latest: %w", err)
	}
	defer rows.Close()

	out := make([]models.DailyClose, 0, len(symbols))
	for rows.Next() {
		c, err := scanDailyClose(rows)
		if err != nil {
			return nil, fmt.Errorf("daily_closes: scan: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("daily_closes: latest: %w", err)
	}
	return out, nil
}

// UpsertBatch inserts or updates cached closes in one multi-row statement,
// keyed by (symbol, trade_date). FetchedAt falls back to the database clock
// when zero.
func (r *DailyCloseRepo) UpsertBatch(ctx context.Context, rows []models.DailyClose) error {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(upsertDailyCloseSQLPrefix)
	args := make([]any, 0, len(rows)*4)
	for i, row := range rows {
		if err := validateDate(row.TradeDate); err != nil {
			return err
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(upsertDailyCloseRowPlaceholder)
		args = append(args,
			row.Symbol,
			dateArg(row.TradeDate),
			decArg(row.Close),
			timeOrNilArg(row.FetchedAt),
		)
	}
	b.WriteString(upsertDailyCloseSQLSuffix)
	if _, err := r.q.ExecContext(ctx, b.String(), args...); err != nil {
		return fmt.Errorf("daily_closes: upsert batch: %w", err)
	}
	return nil
}

func scanDailyClose(sc models.ScanRow) (*models.DailyClose, error) {
	var (
		c            models.DailyClose
		tradeDateRaw any
		closeRaw     sql.NullString
		fetchedAt    time.Time
	)
	if err := sc.Scan(&c.Symbol, &tradeDateRaw, &closeRaw, &fetchedAt); err != nil {
		return nil, err
	}
	var err error
	if c.TradeDate, err = models.Date(tradeDateRaw); err != nil {
		return nil, fmt.Errorf("daily_closes.trade_date: %w", err)
	}
	if c.Close, err = models.Decimal(closeRaw); err != nil {
		return nil, fmt.Errorf("daily_closes.close: %w", err)
	}
	c.FetchedAt = models.TimeUTC(fetchedAt)
	return &c, nil
}

// market_days

const marketDayColumns = "trade_date, status, is_trading_day, session_close_utc, fetched_at"

const upsertMarketDayRowPlaceholder = "(?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"

const upsertMarketDaySQLPrefix = "INSERT INTO market_days (" + marketDayColumns + ") VALUES "

const upsertMarketDaySQLSuffix = " AS new ON DUPLICATE KEY UPDATE " +
	"status = new.status, is_trading_day = new.is_trading_day, " +
	"session_close_utc = new.session_close_utc, fetched_at = new.fetched_at"

// MarketDayRepo queries the market_days trading-calendar cache.
type MarketDayRepo struct {
	q Querier
}

// NewMarketDayRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewMarketDayRepo(q Querier) *MarketDayRepo {
	return &MarketDayRepo{q: q}
}

// Get returns the cached calendar row for date, or ErrNotFound (wrapped).
func (r *MarketDayRepo) Get(ctx context.Context, date core.Date) (*models.MarketDay, error) {
	if err := validateDate(date); err != nil {
		return nil, err
	}
	d, err := scanMarketDay(r.q.QueryRowContext(ctx,
		"SELECT "+marketDayColumns+" FROM market_days WHERE trade_date = ?", dateArg(date),
	))
	if err != nil {
		return nil, mapNotFound(err, "market day "+string(date))
	}
	return d, nil
}

// GetRange returns cached calendar rows in the inclusive trade-date range
// [from, to], ordered by trade_date ASC.
func (r *MarketDayRepo) GetRange(ctx context.Context, from, to core.Date) ([]models.MarketDay, error) {
	if err := validateDate(from); err != nil {
		return nil, err
	}
	if err := validateDate(to); err != nil {
		return nil, err
	}
	rows, err := r.q.QueryContext(ctx,
		"SELECT "+marketDayColumns+" FROM market_days "+
			"WHERE trade_date >= ? AND trade_date <= ? ORDER BY trade_date ASC",
		dateArg(from), dateArg(to),
	)
	if err != nil {
		return nil, fmt.Errorf("market_days: get range: %w", err)
	}
	defer rows.Close()

	out := make([]models.MarketDay, 0)
	for rows.Next() {
		d, err := scanMarketDay(rows)
		if err != nil {
			return nil, fmt.Errorf("market_days: scan: %w", err)
		}
		out = append(out, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("market_days: get range: %w", err)
	}
	return out, nil
}

// UpsertBatch inserts or updates calendar rows in one multi-row statement,
// keyed by trade_date. FetchedAt falls back to the database clock when zero.
func (r *MarketDayRepo) UpsertBatch(ctx context.Context, rows []models.MarketDay) error {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString(upsertMarketDaySQLPrefix)
	args := make([]any, 0, len(rows)*5)
	for i, row := range rows {
		if err := validateDate(row.TradeDate); err != nil {
			return err
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(upsertMarketDayRowPlaceholder)
		args = append(args,
			dateArg(row.TradeDate),
			row.Status,
			row.IsTradingDay,
			timePtrArg(row.SessionCloseUTC),
			timeOrNilArg(row.FetchedAt),
		)
	}
	b.WriteString(upsertMarketDaySQLSuffix)
	if _, err := r.q.ExecContext(ctx, b.String(), args...); err != nil {
		return fmt.Errorf("market_days: upsert batch: %w", err)
	}
	return nil
}

func scanMarketDay(sc models.ScanRow) (*models.MarketDay, error) {
	var (
		d            models.MarketDay
		tradeDateRaw any
		sessionClose sql.NullTime
		fetchedAt    time.Time
	)
	if err := sc.Scan(&tradeDateRaw, &d.Status, &d.IsTradingDay, &sessionClose, &fetchedAt); err != nil {
		return nil, err
	}
	var err error
	if d.TradeDate, err = models.Date(tradeDateRaw); err != nil {
		return nil, fmt.Errorf("market_days.trade_date: %w", err)
	}
	d.SessionCloseUTC = models.TimePtr(sessionClose)
	d.FetchedAt = models.TimeUTC(fetchedAt)
	return &d, nil
}
