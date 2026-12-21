package core

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// This file holds the pure analytics computations of design §7: performance
// metrics over []DailyRow (§7.1), trade statistics over []ClosedTrade (§7.2),
// open-position marks over []OpenLot (§7.3) and the aggregate overview over
// several live trackers (§7.4). Nothing here reads the clock, the database or
// HTTP; callers pass stored rows and marks in.
//
// Precision (design §3): stored money values are DECIMAL(20,6) and returns are
// DECIMAL(20,12). Products, sums and chains of stored decimals stay exact; any
// metric that requires division or a square root is computed at
// analyticsPrecision (20 dp) and left unrounded in the structs, so the wire
// layer can round money to 6 dp (RoundMoney) and returns/ratios to 12 dp
// (RoundReturn) at serialization. R-multiples and R:R ratios keep the stored
// return precision (12 dp, ReturnPlaces) where stated.

// analyticsPrecision is the internal decimal scale used for division and
// square-root results in analytics. It exceeds the 12 dp return scale so
// rounding at serialization is the only rounding callers observe.
const analyticsPrecision int32 = 20

var (
	decOne   = decimal.NewFromInt(1)
	decTwo   = decimal.NewFromInt(2)
	decThree = decimal.NewFromInt(3)
	decNeg1  = decimal.NewFromInt(-1)
	decNeg2  = decimal.NewFromInt(-2)
	dec252   = decimal.NewFromInt(252)
	dec100   = decimal.NewFromInt(100)
)

func decDiv(a, b decimal.Decimal) decimal.Decimal {
	return a.DivRound(b, analyticsPrecision)
}

// decSqrt returns the square root of d rounded half-up to analyticsPrecision,
// or 0 for non-positive d. It uses big.Float (128-bit mantissa) rather than
// float64 so precision is retained well beyond the 12 dp wire scale.
func decSqrt(d decimal.Decimal) decimal.Decimal {
	if !d.IsPositive() {
		return decimal.Zero
	}
	f := new(big.Float).SetPrec(128).SetRat(d.Rat())
	f.Sqrt(f)
	s := f.Text('f', int(analyticsPrecision)+10)
	out, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero
	}
	return out.Round(analyticsPrecision)
}

func normalizeSymbol(symbol string) string {
	return strings.ToUpper(strings.TrimSpace(symbol))
}

func copyDecPtr(d *decimal.Decimal) *decimal.Decimal {
	if d == nil {
		return nil
	}
	v := *d
	return &v
}

// DateRange is an optional inclusive [From, To] date filter on core.Date
// values. A zero From or To leaves that end unbounded. Dates are compared as
// YYYY-MM-DD calendar dates (core.Date), so lexicographic order is calendar
// order.
type DateRange struct {
	From Date
	To   Date
}

// Contains reports whether d falls within the range (inclusive).
func (r DateRange) Contains(d Date) bool {
	if r.From != "" && d < r.From {
		return false
	}
	if r.To != "" && d > r.To {
		return false
	}
	return true
}

// --- ClosedTrade projection (design §7.2, PRD §6.4) ---

// TradeExitAllocation is one exit allocation of a closed trade, projected from
// exits. RealizedPnL and RealizedR are the stored values.
type TradeExitAllocation struct {
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	Commission decimal.Decimal
	ExitTime   time.Time
	// ExitDate is an optional NY calendar date for the exit. When empty,
	// CloseDate derives the date from ExitTime in America/New_York.
	ExitDate     Date
	Reason       ExitReason
	ReasonSource ReasonSource
	RealizedPnL  decimal.Decimal
	RealizedR    *decimal.Decimal
}

// ClosedTrade is an entry whose remaining quantity reached zero, aggregated
// over its active exit allocations. Stats are computed from the stored exit
// values; the caller builds one with BuildClosedTrade.
type ClosedTrade struct {
	EntryID         string
	TrackerID       string
	Symbol          string
	Side            Side
	Quantity        decimal.Decimal
	EntryPrice      decimal.Decimal
	EntryTime       time.Time
	InitialSL       *decimal.Decimal
	InitialTP       *decimal.Decimal
	EntryCommission decimal.Decimal
	Source          Source
	Notes           *string
	Tags            []string
	Exits           []TradeExitAllocation
}

// TotalRealizedPnL is the sum of the trade's exit allocation realized PnLs.
func (t ClosedTrade) TotalRealizedPnL() decimal.Decimal {
	total := decimal.Zero
	for _, ex := range t.Exits {
		total = total.Add(ex.RealizedPnL)
	}
	return total
}

// TradeR is the trade R-multiple (PRD §6.4):
//
//	total realized PnL / (|entry price − initial SL| × entry quantity)
//
// rounded half-up to 12 dp. It is nil when initial SL is unset or the risk per
// unit is zero.
func (t ClosedTrade) TradeR() *decimal.Decimal {
	if t.InitialSL == nil || !t.Quantity.IsPositive() {
		return nil
	}
	riskPerUnit := t.EntryPrice.Sub(*t.InitialSL).Abs()
	if riskPerUnit.IsZero() {
		return nil
	}
	r := t.TotalRealizedPnL().DivRound(riskPerUnit.Mul(t.Quantity), ReturnPlaces)
	return &r
}

// PlannedRR is the planned reward:risk ratio from the initial levels, matching
// PlannedRR(Entry); nil unless both initial levels are set and the risk
// denominator is non-zero.
func (t ClosedTrade) PlannedRR() *decimal.Decimal {
	return PlannedRR(Entry{
		Side:       t.Side,
		EntryPrice: t.EntryPrice,
		InitialSL:  t.InitialSL,
		InitialTP:  t.InitialTP,
	})
}

func (t ClosedTrade) lastExit() (TradeExitAllocation, bool) {
	idx := -1
	for i := range t.Exits {
		if idx == -1 || t.Exits[i].ExitTime.After(t.Exits[idx].ExitTime) {
			idx = i
		}
	}
	if idx == -1 {
		return TradeExitAllocation{}, false
	}
	return t.Exits[idx], true
}

// CloseTime is the latest exit allocation's ExitTime (zero when there are no
// exit allocations).
func (t ClosedTrade) CloseTime() time.Time {
	last, ok := t.lastExit()
	if !ok {
		return time.Time{}
	}
	return last.ExitTime
}

// CloseDate is the NY calendar date of the trade's close (the latest exit
// allocation). An explicit ExitDate on that allocation wins; otherwise the
// date is ExitTime converted to America/New_York. It returns "" when the trade
// has no exits.
func (t ClosedTrade) CloseDate() Date {
	last, ok := t.lastExit()
	if !ok {
		return ""
	}
	if last.ExitDate != "" {
		return last.ExitDate
	}
	if last.ExitTime.IsZero() {
		return ""
	}
	return Date(last.ExitTime.In(newYorkLocation()).Format(DateLayout))
}

// HoldingDuration is CloseTime − EntryTime (zero when there are no exits).
func (t ClosedTrade) HoldingDuration() time.Duration {
	last, ok := t.lastExit()
	if !ok {
		return 0
	}
	return last.ExitTime.Sub(t.EntryTime)
}

// BuildClosedTrade projects an entry and its exit rows into a ClosedTrade.
// Soft-deleted exits and exits belonging to a different entry are ignored;
// the remaining allocations are ordered canonically (ExitTime, CreatedAt, ID)
// ASC, matching RecalculateEntryExits. Stored RealizedPnL/RealizedR are copied
// verbatim (stats use the stored values). The caller is expected to pass an
// active entry that is fully closed (remaining quantity zero).
func BuildClosedTrade(entry Entry, exits []Exit) ClosedTrade {
	active := make([]Exit, 0, len(exits))
	for _, ex := range exits {
		if ex.DeletedAt != nil {
			continue
		}
		if ex.EntryID != "" && ex.EntryID != entry.ID {
			continue
		}
		active = append(active, ex)
	}
	sort.SliceStable(active, func(i, j int) bool { return exitLess(active[i], active[j]) })

	allocations := make([]TradeExitAllocation, len(active))
	for i, ex := range active {
		allocations[i] = TradeExitAllocation{
			Quantity:     ex.Quantity,
			Price:        ex.Price,
			Commission:   ex.Commission,
			ExitTime:     ex.ExitTime,
			Reason:       ex.Reason,
			ReasonSource: ex.ReasonSource,
			RealizedPnL:  ex.RealizedPnL,
			RealizedR:    copyDecPtr(ex.RealizedR),
		}
	}
	var notes *string
	if entry.Notes != nil {
		v := *entry.Notes
		notes = &v
	}
	var tags []string
	if len(entry.Tags) > 0 {
		tags = append([]string(nil), entry.Tags...)
	}
	return ClosedTrade{
		EntryID:         entry.ID,
		TrackerID:       entry.TrackerID,
		Symbol:          entry.Symbol,
		Side:            entry.Side,
		Quantity:        entry.Quantity,
		EntryPrice:      entry.EntryPrice,
		EntryTime:       entry.EntryTime,
		InitialSL:       copyDecPtr(entry.InitialSL),
		InitialTP:       copyDecPtr(entry.InitialTP),
		EntryCommission: entry.Commission,
		Source:          entry.Source,
		Notes:           notes,
		Tags:            tags,
		Exits:           allocations,
	}
}

// --- Open positions (design §7.3) ---

// OpenLot is an entry with remaining quantity > 0, projected from an Entry.
type OpenLot struct {
	EntryID           string
	TrackerID         string
	Symbol            string
	Side              Side
	Quantity          decimal.Decimal
	RemainingQuantity decimal.Decimal
	EntryPrice        decimal.Decimal
	EntryTime         time.Time
	EntryCommission   decimal.Decimal
	InitialSL         *decimal.Decimal
	InitialTP         *decimal.Decimal
	CurrentSL         *decimal.Decimal
	CurrentTP         *decimal.Decimal
	Source            Source
	Notes             *string
	Tags              []string
}

// PlannedRR is the planned reward:risk ratio from the lot's initial levels,
// matching PlannedRR(Entry).
func (l OpenLot) PlannedRR() *decimal.Decimal {
	return PlannedRR(Entry{
		Side:       l.Side,
		EntryPrice: l.EntryPrice,
		InitialSL:  l.InitialSL,
		InitialTP:  l.InitialTP,
	})
}

// BuildOpenLot projects an entry into an OpenLot. The caller supplies active
// entries with positive remaining quantity (e.g. status OPEN or
// PARTIALLY_CLOSED).
func BuildOpenLot(entry Entry) OpenLot {
	var notes *string
	if entry.Notes != nil {
		v := *entry.Notes
		notes = &v
	}
	var tags []string
	if len(entry.Tags) > 0 {
		tags = append([]string(nil), entry.Tags...)
	}
	return OpenLot{
		EntryID:           entry.ID,
		TrackerID:         entry.TrackerID,
		Symbol:            entry.Symbol,
		Side:              entry.Side,
		Quantity:          entry.Quantity,
		RemainingQuantity: entry.RemainingQuantity,
		EntryPrice:        entry.EntryPrice,
		EntryTime:         entry.EntryTime,
		EntryCommission:   entry.Commission,
		InitialSL:         copyDecPtr(entry.InitialSL),
		InitialTP:         copyDecPtr(entry.InitialTP),
		CurrentSL:         copyDecPtr(entry.CurrentSL),
		CurrentTP:         copyDecPtr(entry.CurrentTP),
		Source:            entry.Source,
		Notes:             notes,
		Tags:              tags,
	}
}

// Mark is the latest close supplied for a symbol. AsOf is an optional
// timestamp for the mark (e.g. when it was recorded); Date is its trade date.
type Mark struct {
	Price decimal.Decimal
	Date  Date
	AsOf  *time.Time
}

// WarnMissingMark is emitted on an OpenPosition when no Mark was supplied for
// the lot's symbol; mark-derived fields are then nil.
const WarnMissingMark WarningCode = "MISSING_MARK"

// OpenPosition is the analytics view of one open or partially closed lot
// marked with the latest close.
type OpenPosition struct {
	EntryID           string
	TrackerID         string
	Symbol            string
	Side              Side
	Quantity          decimal.Decimal
	RemainingQuantity decimal.Decimal
	EntryPrice        decimal.Decimal
	EntryTime         time.Time
	EntryCommission   decimal.Decimal
	InitialSL         *decimal.Decimal
	InitialTP         *decimal.Decimal
	CurrentSL         *decimal.Decimal
	CurrentTP         *decimal.Decimal
	Source            Source
	Notes             *string
	Tags              []string

	// Mark fields are nil when no mark was supplied for the symbol.
	Mark          *decimal.Decimal
	MarkDate      *Date
	MarkAsOf      *time.Time
	UnrealizedPnL *decimal.Decimal
	UnrealizedR   *decimal.Decimal
	PlannedRR     *decimal.Decimal
	CurrentRR     *decimal.Decimal
	// DistanceToSL/TP are absolute price distances |mark − current level|;
	// the *Pct fields are that distance divided by |mark| × 100 (percentage
	// points, e.g. 5.2 means 5.2%). They are nil when the mark or the current
	// level is missing (or mark is zero for the percentage).
	DistanceToSL    *decimal.Decimal
	DistanceToSLPct *decimal.Decimal
	DistanceToTP    *decimal.Decimal
	DistanceToTPPct *decimal.Decimal

	// Warnings lists SL/TP level warnings for the current levels against the
	// entry price (SL then TP, same codes as entry validation) followed by
	// MISSING_MARK when no mark was supplied.
	Warnings []WarningCode
}

// ComputeOpenPositions marks open lots with their latest Mark and computes
// unrealized PnL/R, distances to the current SL/TP, planned and current R:R,
// and warnings.
//
// marks is keyed by normalized symbol (trimmed, uppercased). Lots with
// non-positive RemainingQuantity are skipped. A lot whose symbol has no mark is
// still returned with nil mark-derived fields and WarnMissingMark appended.
//
// Formulas (PRD §6.4, design §7.3), with d = +1 LONG / −1 SHORT:
//
//	unrealized_pnl = d × (mark − entry price) × remaining qty
//	unrealized_r   = d × (mark − entry price) / |entry price − initial SL|
//	                 (nil when initial SL is unset or risk is zero)
//	planned_rr     = |initial TP − entry price| / |entry price − initial SL|
//	current_rr     = |current TP − mark| / |mark − current SL|
//	                 (nil when either current level is missing or the
//	                 denominator is zero)
//
// Current-level distances use CurrentSL/CurrentTP (not the initial levels).
// Output is sorted by Symbol, EntryTime, EntryID ASC.
func ComputeOpenPositions(lots []OpenLot, marks map[string]Mark) []OpenPosition {
	out := make([]OpenPosition, 0, len(lots))
	for _, lot := range lots {
		if !lot.RemainingQuantity.IsPositive() {
			continue
		}
		pos := OpenPosition{
			EntryID:           lot.EntryID,
			TrackerID:         lot.TrackerID,
			Symbol:            lot.Symbol,
			Side:              lot.Side,
			Quantity:          lot.Quantity,
			RemainingQuantity: lot.RemainingQuantity,
			EntryPrice:        lot.EntryPrice,
			EntryTime:         lot.EntryTime,
			EntryCommission:   lot.EntryCommission,
			InitialSL:         copyDecPtr(lot.InitialSL),
			InitialTP:         copyDecPtr(lot.InitialTP),
			CurrentSL:         copyDecPtr(lot.CurrentSL),
			CurrentTP:         copyDecPtr(lot.CurrentTP),
			Source:            lot.Source,
			Notes:             lot.Notes,
			Tags:              lot.Tags,
			PlannedRR:         lot.PlannedRR(),
		}

		warnings := entryLevelWarnings(lot.Side, lot.EntryPrice, lot.CurrentSL, lot.CurrentTP)
		if mark, ok := marks[normalizeSymbol(lot.Symbol)]; ok {
			m := mark.Price
			pos.Mark = &m
			if mark.Date != "" {
				d := mark.Date
				pos.MarkDate = &d
			}
			if mark.AsOf != nil && !mark.AsOf.IsZero() {
				t := *mark.AsOf
				pos.MarkAsOf = &t
			}

			d := sideDirection(lot.Side)
			pnl := d.Mul(m.Sub(lot.EntryPrice)).Mul(lot.RemainingQuantity)
			pos.UnrealizedPnL = &pnl

			if lot.InitialSL != nil {
				risk := lot.EntryPrice.Sub(*lot.InitialSL).Abs()
				if !risk.IsZero() {
					r := d.Mul(m.Sub(lot.EntryPrice)).DivRound(risk, ReturnPlaces)
					pos.UnrealizedR = &r
				}
			}
			if lot.CurrentSL != nil {
				diff := m.Sub(*lot.CurrentSL).Abs()
				pos.DistanceToSL = &diff
				if !m.IsZero() {
					pct := decDiv(diff, m.Abs()).Mul(dec100)
					pos.DistanceToSLPct = &pct
				}
			}
			if lot.CurrentTP != nil {
				diff := m.Sub(*lot.CurrentTP).Abs()
				pos.DistanceToTP = &diff
				if !m.IsZero() {
					pct := decDiv(diff, m.Abs()).Mul(dec100)
					pos.DistanceToTPPct = &pct
				}
			}
			if lot.CurrentSL != nil && lot.CurrentTP != nil {
				denom := m.Sub(*lot.CurrentSL).Abs()
				if !denom.IsZero() {
					rr := lot.CurrentTP.Sub(m).Abs().DivRound(denom, ReturnPlaces)
					pos.CurrentRR = &rr
				}
			}
		} else {
			warnings = append(warnings, WarnMissingMark)
		}
		pos.Warnings = warnings
		out = append(out, pos)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Symbol != out[j].Symbol {
			return out[i].Symbol < out[j].Symbol
		}
		if !out[i].EntryTime.Equal(out[j].EntryTime) {
			return out[i].EntryTime.Before(out[j].EntryTime)
		}
		return out[i].EntryID < out[j].EntryID
	})
	return out
}

// --- Performance metrics (design §7.1) ---

// RangeReturnBasis documents how the first day of a performance range was
// treated in the TWR chain.
type RangeReturnBasis string

const (
	// RangeReturnBasisFullHistory means the selected range starts at the
	// tracker's first daily row, so its first day's DailyReturn is chained
	// (it is 0 for a valuation-built first row).
	RangeReturnBasisFullHistory RangeReturnBasis = "full_history"
	// RangeReturnBasisExcludesFirstDay means the range starts mid-history:
	// the first selected row's DailyReturn is relative to the day before the
	// range and is excluded from the TWR chain (and from the return set used
	// by volatility, Sharpe, Sortino and CAGR).
	RangeReturnBasisExcludesFirstDay RangeReturnBasis = "excludes_first_day_return"
)

// MonthlyReturn is one calendar month's compounded return from the TWR index.
// Month is "YYYY-MM" in America/New_York calendar dates.
type MonthlyReturn struct {
	Month  string
	Return decimal.Decimal
}

// TWRPoint is one selected daily row's position on the cumulative TWR index.
type TWRPoint struct {
	TradeDate     Date
	DailyReturn   decimal.Decimal
	CumulativeTWR decimal.Decimal
	Index         decimal.Decimal // 1 + CumulativeTWR
	Drawdown      decimal.Decimal // <= 0, index/peak − 1
}

// PerformanceInput is the input for ComputePerformance.
type PerformanceInput struct {
	// Rows is the tracker's daily series sorted by TradeDate ascending.
	Rows []DailyRow
	// Range optionally restricts the rows (inclusive). Zero bounds are
	// unbounded (full history).
	Range DateRange
	// OpenLotDays maps a trade date to the number of lots open at that day's
	// close (see OpenLotDays). Dates missing from the map count as zero; a
	// nil map treats every day as having no open lot. It only drives the
	// Exposure share; AvgFractionInvested uses PositionsValue/Equity.
	OpenLotDays map[Date]int
}

// PerformanceMetrics is the design §7.1 metric set. Nil pointers are
// undefined/null values (no rows, no returns, zero volatility, no losses,
// etc.). MaxDrawdown is a positive fraction (0.12 = 12% drawdown); peak and
// trough dates are nil when MaxDrawdown is zero.
type PerformanceMetrics struct {
	StartingValue         *decimal.Decimal
	EndingValue           *decimal.Decimal
	NetDeposits           decimal.Decimal
	TradingDays           int
	TotalReturn           *decimal.Decimal
	RangeReturnBasis      RangeReturnBasis
	CAGR                  *decimal.Decimal
	Volatility            *decimal.Decimal
	Sharpe                *decimal.Decimal
	Sortino               *decimal.Decimal
	MaxDrawdown           decimal.Decimal
	MaxDrawdownPeakDate   *Date
	MaxDrawdownTroughDate *Date
	MonthlyReturns        []MonthlyReturn
	Exposure              decimal.Decimal
	AvgFractionInvested   *decimal.Decimal
}

// filterRows returns the rows within rng, preserving order.
func filterRows(rows []DailyRow, rng DateRange) []DailyRow {
	out := make([]DailyRow, 0, len(rows))
	for _, row := range rows {
		if rng.Contains(row.TradeDate) {
			out = append(out, row)
		}
	}
	return out
}

// rangeReturnBasis applies the design §7.1 range-return rule: when rng.From
// cuts a non-empty series mid-history (From is strictly after the first
// overall row), the range's first day return is relative to a day outside the
// range and is excluded from the chain.
func rangeReturnBasis(rows []DailyRow, rng DateRange) RangeReturnBasis {
	if len(rows) > 0 && rng.From != "" && rng.From > rows[0].TradeDate {
		return RangeReturnBasisExcludesFirstDay
	}
	return RangeReturnBasisFullHistory
}

// TWRSeries builds the cumulative TWR index and drawdown series for the rows
// selected by rng (rows must be sorted by TradeDate ascending). The index
// starts at 1 before the selected range; each selected row multiplies it by
// (1 + DailyReturn), except the first row when the range starts mid-history
// (RangeReturnBasisExcludesFirstDay), whose index stays at the base 1.
// Drawdown is index/peak − 1 where peak is the running maximum index, so it is
// never positive.
func TWRSeries(rows []DailyRow, rng DateRange) []TWRPoint {
	filtered := filterRows(rows, rng)
	points := make([]TWRPoint, 0, len(filtered))
	if len(filtered) == 0 {
		return points
	}
	excludeFirst := rangeReturnBasis(rows, rng) == RangeReturnBasisExcludesFirstDay
	index := decOne
	peak := decimal.Zero
	for i, row := range filtered {
		if i == 0 && excludeFirst {
			// Base point: the first row's return is relative to the day
			// before the range.
		} else {
			index = index.Mul(decOne.Add(row.DailyReturn))
		}
		if i == 0 || index.GreaterThan(peak) {
			peak = index
		}
		dd := decimal.Zero
		if peak.IsPositive() {
			dd = decDiv(index, peak).Sub(decOne)
		}
		points = append(points, TWRPoint{
			TradeDate:     row.TradeDate,
			DailyReturn:   row.DailyReturn,
			CumulativeTWR: index.Sub(decOne),
			Index:         index,
			Drawdown:      dd,
		})
	}
	return points
}

// CumulativeTWRSeries returns the per-row cumulative TWR (Index − 1) for the
// rows selected by rng, aligned to those rows.
func CumulativeTWRSeries(rows []DailyRow, rng DateRange) []decimal.Decimal {
	points := TWRSeries(rows, rng)
	out := make([]decimal.Decimal, len(points))
	for i := range points {
		out[i] = points[i].CumulativeTWR
	}
	return out
}

// DrawdownSeries returns the per-row drawdown (index/peak − 1, never positive)
// for the rows selected by rng, aligned to those rows.
func DrawdownSeries(rows []DailyRow, rng DateRange) []decimal.Decimal {
	points := TWRSeries(rows, rng)
	out := make([]decimal.Decimal, len(points))
	for i := range points {
		out[i] = points[i].Drawdown
	}
	return out
}

// ComputePerformance computes the design §7.1 performance metrics for the rows
// selected by in.Range. rows must be sorted by TradeDate ascending.
//
// TWR and the statistical return set:
//   - TotalReturn chains the selected rows' DailyReturn via Π(1 + r_t) − 1.
//     For RangeReturnBasisFullHistory the first selected row's DailyReturn is
//     included (0 for a valuation-built series); for
//     RangeReturnBasisExcludesFirstDay it is excluded.
//   - Volatility, Sharpe, Sortino and CAGR's N use the returns of each
//     selected day after the first (matching tearsheet's dailyReturns, which
//     measures each day against the previous day's value). The first selected
//     day has no prior day inside the range, so its DailyReturn is excluded
//     from this set in both bases.
//
// Formulas (matching trading_algo_framework/tearsheet/metrics.go, rf = 0):
//
//	mean          = average(returns)
//	volatility    = sample stdev(returns) × √252
//	sharpe        = mean × 252 / volatility             (nil when vol == 0)
//	downsideDev   = sqrt(mean of min(r − mean, 0)² over all N returns)
//	sortino       = mean × 252 / (downsideDev × √252)   (nil when down == 0)
//	exposure      = days with ≥1 open lot / trading days
//	avg_fraction_invested = mean(positions_value / equity) over days with
//	                        equity > 0 (nil when no day has equity > 0)
//
// CAGR follows design §7.1: (1 + TWR)^(252/N) − 1 with N the number of
// returns in the statistical return set. It is nil when N == 0 or the starting
// equity is not positive; it is −1 when the ending equity is not positive
// (lost everything) or the growth factor is zero; it is nil when the result
// would not be finite. (The tearsheet annualizes over calendar days with
// 365.25, so only the edge behaviour and the finite guard match it.)
//
// Max drawdown is computed on the cumulative TWR index, not raw equity. The
// drawdown depth is positive (0.25 = 25% fall) and its peak/trough dates are
// nil when there is no drawdown. Monthly returns chain the same index, grouped
// by NY calendar month from TradeDate.
func ComputePerformance(in PerformanceInput) PerformanceMetrics {
	m := PerformanceMetrics{
		MonthlyReturns:   []MonthlyReturn{},
		RangeReturnBasis: rangeReturnBasis(in.Rows, in.Range),
	}
	filtered := filterRows(in.Rows, in.Range)
	if len(filtered) == 0 {
		return m
	}

	start := filtered[0].Equity
	end := filtered[len(filtered)-1].Equity
	m.StartingValue = &start
	m.EndingValue = &end
	m.TradingDays = len(filtered)
	for _, row := range filtered {
		m.NetDeposits = m.NetDeposits.Add(row.ExternalFlow)
	}

	points := TWRSeries(in.Rows, in.Range)
	twr := points[len(points)-1].CumulativeTWR
	m.TotalReturn = &twr

	// Statistical returns: each selected day after the first.
	returns := make([]decimal.Decimal, 0, len(filtered)-1)
	for i := 1; i < len(filtered); i++ {
		returns = append(returns, filtered[i].DailyReturn)
	}
	n := len(returns)

	m.CAGR = computeCAGR(twr, start, end, n)

	if n > 0 {
		sqrt252 := decSqrt(dec252)
		sum := decimal.Zero
		for _, r := range returns {
			sum = sum.Add(r)
		}
		mean := decDiv(sum, decimal.NewFromInt(int64(n)))

		var vol decimal.Decimal
		if n >= 2 {
			sq := decimal.Zero
			for _, r := range returns {
				d := r.Sub(mean)
				sq = sq.Add(d.Mul(d))
			}
			variance := decDiv(sq, decimal.NewFromInt(int64(n-1)))
			vol = decSqrt(variance).Mul(sqrt252)
		}
		m.Volatility = &vol
		if vol.IsPositive() {
			s := decDiv(mean.Mul(dec252), vol)
			m.Sharpe = &s
		}

		downSq := decimal.Zero
		for _, r := range returns {
			if d := r.Sub(mean); d.IsNegative() {
				downSq = downSq.Add(d.Mul(d))
			}
		}
		down := decSqrt(decDiv(downSq, decimal.NewFromInt(int64(n))))
		if down.IsPositive() {
			s := decDiv(mean.Mul(dec252), down.Mul(sqrt252))
			m.Sortino = &s
		}
	}

	m.MaxDrawdown, m.MaxDrawdownPeakDate, m.MaxDrawdownTroughDate = maxDrawdown(points)
	m.MonthlyReturns = monthlyReturns(points)
	m.Exposure, m.AvgFractionInvested = exposureMetrics(filtered, in.OpenLotDays)
	return m
}

// cagrBasePrecision bounds the decimal scale of the growth factor passed to
// PowWithPrecision. Chaining N stored returns multiplies decimals whose scale
// grows by 12 dp per row (250 rows → 3000+ decimal places), and decimal's
// fractional Ln/Exp power slows down sharply on such unbounded scales. The
// growth factor is rounded to 30 dp — far beyond the 12 dp wire precision and
// ~1e-18 CAGR accuracy — before the power is taken.
const cagrBasePrecision int32 = 30

func computeCAGR(twr, start, end decimal.Decimal, n int) *decimal.Decimal {
	if n <= 0 || !start.IsPositive() {
		return nil
	}
	if !end.IsPositive() {
		v := decNeg1
		return &v
	}
	growth := decOne.Add(twr).Round(cagrBasePrecision)
	if growth.IsZero() {
		v := decNeg1
		return &v
	}
	if growth.IsNegative() {
		return nil
	}
	expF := float64(252) / float64(n)
	if powF := math.Pow(growth.InexactFloat64(), expF); math.IsNaN(powF) || math.IsInf(powF, 0) {
		return nil
	}
	exp := dec252.DivRound(decimal.NewFromInt(int64(n)), analyticsPrecision)
	pow, err := growth.PowWithPrecision(exp, analyticsPrecision)
	if err != nil {
		return nil
	}
	c := pow.Sub(decOne)
	return &c
}

// maxDrawdown mirrors tearsheet.maxDrawdown over the TWR index: the deepest
// peak-to-trough fall as a positive fraction, with the earliest peak date and
// the trough date.
func maxDrawdown(points []TWRPoint) (worst decimal.Decimal, peakDate, troughDate *Date) {
	if len(points) == 0 {
		return decimal.Zero, nil, nil
	}
	peak := points[0].Index
	peakAt := points[0].TradeDate
	worst = decimal.Zero
	for _, p := range points {
		if p.Index.GreaterThan(peak) {
			peak = p.Index
			peakAt = p.TradeDate
		}
		if !peak.IsPositive() {
			continue
		}
		dd := decOne.Sub(decDiv(p.Index, peak))
		if dd.GreaterThan(worst) {
			worst = dd
			from := peakAt
			to := p.TradeDate
			peakDate, troughDate = &from, &to
		}
	}
	return worst, peakDate, troughDate
}

func monthKey(d Date) string {
	if len(d) >= 7 {
		return string(d[:7])
	}
	return string(d)
}

// monthlyReturns groups the TWR index points by calendar month and returns the
// compounded return of each month. The first month is measured from the base
// index 1; every later month from the previous month's closing index.
func monthlyReturns(points []TWRPoint) []MonthlyReturn {
	if len(points) == 0 {
		return []MonthlyReturn{}
	}
	out := make([]MonthlyReturn, 0)
	base := decOne
	curMonth := monthKey(points[0].TradeDate)
	curIndex := points[0].Index
	for _, p := range points[1:] {
		month := monthKey(p.TradeDate)
		if month != curMonth {
			out = append(out, MonthlyReturn{Month: curMonth, Return: monthReturn(curIndex, base)})
			base = curIndex
			curMonth = month
		}
		curIndex = p.Index
	}
	out = append(out, MonthlyReturn{Month: curMonth, Return: monthReturn(curIndex, base)})
	return out
}

func monthReturn(end, base decimal.Decimal) decimal.Decimal {
	if base.IsZero() {
		// Mirrors tearsheet.ratio(a, 0) == 0, minus 1.
		return decNeg1
	}
	return decDiv(end, base).Sub(decOne)
}

func exposureMetrics(filtered []DailyRow, openLotDays map[Date]int) (decimal.Decimal, *decimal.Decimal) {
	if len(filtered) == 0 {
		return decimal.Zero, nil
	}
	openDays := 0
	ratioSum := decimal.Zero
	ratioCount := 0
	for _, row := range filtered {
		if openLotDays[row.TradeDate] > 0 {
			openDays++
		}
		if row.Equity.IsPositive() {
			ratioSum = ratioSum.Add(decDiv(row.PositionsValue, row.Equity))
			ratioCount++
		}
	}
	exposure := decDiv(decimal.NewFromInt(int64(openDays)), decimal.NewFromInt(int64(len(filtered))))
	if ratioCount == 0 {
		return exposure, nil
	}
	avg := decDiv(ratioSum, decimal.NewFromInt(int64(ratioCount)))
	return exposure, &avg
}

// OpenLotDays computes the number of open lots at the close of each trade date
// in rows from a tracker's active ledger rows. Effective trade dates are
// assigned with EffectiveDate using cal (the same §6.1 rule as valuation);
// soft-deleted entries and exits are ignored, and each exit reduces its
// entry's remaining quantity on the exit's effective date. The returned map
// contains every row's TradeDate (zero when no lot is open). An exit
// referencing an entry not present in entries is ignored; an exit quantity
// exceeding the remaining quantity, a missing calendar answer or a bad
// timestamp returns an error.
func OpenLotDays(rows []DailyRow, entries []Entry, exits []Exit, cal TradingCalendar) (map[Date]int, error) {
	counts := make(map[Date]int, len(rows))
	if len(rows) == 0 {
		return counts, nil
	}

	type lotState struct {
		remaining decimal.Decimal
		date      Date
		active    bool
	}
	lots := make([]*lotState, 0, len(entries))
	byID := make(map[string]*lotState, len(entries))
	for _, e := range entries {
		if e.DeletedAt != nil || !e.Quantity.IsPositive() {
			continue
		}
		d, err := EffectiveDate(e.EntryTime, cal)
		if err != nil {
			return nil, fmt.Errorf("core: analytics: open lot days: entry %q: %w", e.ID, err)
		}
		lot := &lotState{remaining: e.Quantity, date: d}
		lots = append(lots, lot)
		if e.ID != "" {
			byID[e.ID] = lot
		}
	}

	type exitEvent struct {
		lot  *lotState
		qty  decimal.Decimal
		date Date
	}
	events := make([]exitEvent, 0, len(exits))
	for _, x := range exits {
		if x.DeletedAt != nil {
			continue
		}
		lot, ok := byID[x.EntryID]
		if !ok {
			continue
		}
		d, err := EffectiveDate(x.ExitTime, cal)
		if err != nil {
			return nil, fmt.Errorf("core: analytics: open lot days: exit %q: %w", x.ID, err)
		}
		events = append(events, exitEvent{lot: lot, qty: x.Quantity, date: d})
	}

	sort.SliceStable(lots, func(i, j int) bool { return lots[i].date < lots[j].date })
	sort.SliceStable(events, func(i, j int) bool { return events[i].date < events[j].date })

	entryPtr, exitPtr := 0, 0
	for _, row := range rows {
		date := row.TradeDate
		for entryPtr < len(lots) && lots[entryPtr].date <= date {
			lots[entryPtr].active = true
			entryPtr++
		}
		for exitPtr < len(events) && events[exitPtr].date <= date {
			ev := events[exitPtr]
			if ev.qty.GreaterThan(ev.lot.remaining) {
				return nil, fmt.Errorf("core: analytics: open lot days: exit quantity %s exceeds remaining %s", ev.qty, ev.lot.remaining)
			}
			ev.lot.remaining = ev.lot.remaining.Sub(ev.qty)
			exitPtr++
		}
		open := 0
		for _, l := range lots {
			if l.active && l.remaining.IsPositive() {
				open++
			}
		}
		counts[date] = open
	}
	return counts, nil
}

// --- Trade statistics (design §7.2) ---

// RDistribution counts trades with a non-null trade R in the design §7.2
// buckets. Boundaries are half-open:
//
//	BelowNeg2:  (-∞, -2)
//	Neg2ToNeg1: [-2, -1)
//	Neg1To0:    [-1, 0)
//	ZeroTo1:    [0, 1)
//	OneTo2:     [1, 2)
//	TwoTo3:     [2, 3)
//	ThreeAndUp: [3, +∞)
type RDistribution struct {
	BelowNeg2  int
	Neg2ToNeg1 int
	Neg1To0    int
	ZeroTo1    int
	OneTo2     int
	TwoTo3     int
	ThreeAndUp int
}

// SideStats is the long or short breakdown of closed trades.
type SideStats struct {
	Count   int
	WinRate *decimal.Decimal
	NetPnL  decimal.Decimal
}

// ExitReasonStat is the allocation count and realized PnL sum for one reason.
type ExitReasonStat struct {
	Count  int
	NetPnL decimal.Decimal
}

// ExitReasonBreakdown aggregates exit allocations by reason. All four reasons
// are always present (zero when unused).
type ExitReasonBreakdown struct {
	SL      ExitReasonStat
	TP      ExitReasonStat
	MANUAL  ExitReasonStat
	UNKNOWN ExitReasonStat
}

// TradeStats is the design §7.2 statistics over closed trades. Nil pointers
// are undefined/null values. GrossLoss is reported as a positive magnitude;
// AverageLoss keeps the tearsheet's negative sign. ExpectancyR and
// AverageRealizedR coincide (mean trade R over trades with a non-null R).
type TradeStats struct {
	TotalTrades            int
	Wins                   int
	Losses                 int
	Scratches              int
	WinRate                *decimal.Decimal
	GrossProfit            decimal.Decimal
	GrossLoss              decimal.Decimal
	NetRealizedPnL         decimal.Decimal
	ProfitFactor           *decimal.Decimal
	AverageWin             *decimal.Decimal
	AverageLoss            *decimal.Decimal
	PayoffRatio            *decimal.Decimal
	Expectancy             *decimal.Decimal
	ExpectancyR            *decimal.Decimal
	AverageRealizedR       *decimal.Decimal
	AveragePlannedRR       *decimal.Decimal
	RDistribution          RDistribution
	MaxConsecutiveWins     int
	MaxConsecutiveLosses   int
	AverageHoldingDuration *time.Duration
	Long                   SideStats
	Short                  SideStats
	ExitReasons            ExitReasonBreakdown
}

// ComputeTradeStats computes the design §7.2 statistics over the closed trades
// whose close date (last exit time, converted to America/New_York unless the
// allocation carries ExitDate) falls within rng. Trades with no exit
// allocations and trades outside the range are ignored.
//
// Definitions:
//   - win: net realized PnL > 0; loss: < 0; scratch: == 0.
//   - win_rate: wins / total trades; profit_factor: gross profit / gross
//     loss (nil when there are no losses).
//   - average_win is positive; average_loss is negative (tearsheet parity);
//     payoff_ratio = average_win / |average_loss| (nil without wins or losses).
//   - expectancy: net PnL / total trades (nil with no trades); expectancy_r
//     and average_realized_r: mean trade R over trades with non-null R (nil
//     when none). average_planned_rr: mean planned R:R over trades with
//     non-null planned R:R.
//   - streaks are ordered by close time ascending (ties by EntryID); scratches
//     break both streaks.
//   - average_holding_duration: mean (last exit time − entry time) over the
//     selected trades (all of which have exits), nil when none.
//   - exit_reasons aggregates the exit allocations of the selected trades,
//     counting allocations and summing each allocation's stored RealizedPnL
//     by reason (invalid/empty reasons bucket to UNKNOWN); all four reasons
//     are always present.
func ComputeTradeStats(trades []ClosedTrade, rng DateRange) TradeStats {
	selected := make([]ClosedTrade, 0, len(trades))
	for _, t := range trades {
		if len(t.Exits) == 0 {
			continue
		}
		if !rng.Contains(t.CloseDate()) {
			continue
		}
		selected = append(selected, t)
	}
	var stats TradeStats
	if len(selected) == 0 {
		return stats
	}

	stats.TotalTrades = len(selected)
	var rSum, plannedSum decimal.Decimal
	var rCount, plannedCount int
	var longWins, shortWins int
	var holdingSum time.Duration
	var holdingCount int

	for _, t := range selected {
		pnl := t.TotalRealizedPnL()
		stats.NetRealizedPnL = stats.NetRealizedPnL.Add(pnl)
		switch {
		case pnl.IsPositive():
			stats.Wins++
			stats.GrossProfit = stats.GrossProfit.Add(pnl)
		case pnl.IsNegative():
			stats.Losses++
			stats.GrossLoss = stats.GrossLoss.Add(pnl.Abs())
		default:
			stats.Scratches++
		}

		if r := t.TradeR(); r != nil {
			rSum = rSum.Add(*r)
			rCount++
			addRBucket(&stats.RDistribution, *r)
		}
		if rr := t.PlannedRR(); rr != nil {
			plannedSum = plannedSum.Add(*rr)
			plannedCount++
		}

		holdingSum += t.HoldingDuration()
		holdingCount++

		switch t.Side {
		case SideLong:
			stats.Long.Count++
			stats.Long.NetPnL = stats.Long.NetPnL.Add(pnl)
			if pnl.IsPositive() {
				longWins++
			}
		case SideShort:
			stats.Short.Count++
			stats.Short.NetPnL = stats.Short.NetPnL.Add(pnl)
			if pnl.IsPositive() {
				shortWins++
			}
		}

		for _, ex := range t.Exits {
			stat := &stats.ExitReasons.UNKNOWN
			switch ex.Reason {
			case ExitReasonSL:
				stat = &stats.ExitReasons.SL
			case ExitReasonTP:
				stat = &stats.ExitReasons.TP
			case ExitReasonManual:
				stat = &stats.ExitReasons.MANUAL
			}
			stat.Count++
			stat.NetPnL = stat.NetPnL.Add(ex.RealizedPnL)
		}
	}

	tradesDec := decimal.NewFromInt(int64(stats.TotalTrades))
	winRate := decDiv(decimal.NewFromInt(int64(stats.Wins)), tradesDec)
	stats.WinRate = &winRate
	expectancy := decDiv(stats.NetRealizedPnL, tradesDec)
	stats.Expectancy = &expectancy

	if stats.GrossLoss.IsPositive() {
		pf := decDiv(stats.GrossProfit, stats.GrossLoss)
		stats.ProfitFactor = &pf
	}
	if stats.Wins > 0 {
		aw := decDiv(stats.GrossProfit, decimal.NewFromInt(int64(stats.Wins)))
		stats.AverageWin = &aw
	}
	if stats.Losses > 0 {
		al := decDiv(stats.GrossLoss, decimal.NewFromInt(int64(stats.Losses))).Neg()
		stats.AverageLoss = &al
	}
	if stats.AverageWin != nil && stats.AverageLoss != nil {
		pr := decDiv(*stats.AverageWin, stats.AverageLoss.Abs())
		stats.PayoffRatio = &pr
	}
	if rCount > 0 {
		v := decDiv(rSum, decimal.NewFromInt(int64(rCount)))
		stats.ExpectancyR = &v
		w := v
		stats.AverageRealizedR = &w
	}
	if plannedCount > 0 {
		v := decDiv(plannedSum, decimal.NewFromInt(int64(plannedCount)))
		stats.AveragePlannedRR = &v
	}
	if holdingCount > 0 {
		d := time.Duration(int64(holdingSum) / int64(holdingCount))
		stats.AverageHoldingDuration = &d
	}
	if stats.Long.Count > 0 {
		v := decDiv(decimal.NewFromInt(int64(longWins)), decimal.NewFromInt(int64(stats.Long.Count)))
		stats.Long.WinRate = &v
	}
	if stats.Short.Count > 0 {
		v := decDiv(decimal.NewFromInt(int64(shortWins)), decimal.NewFromInt(int64(stats.Short.Count)))
		stats.Short.WinRate = &v
	}

	ordered := append([]ClosedTrade(nil), selected...)
	sort.SliceStable(ordered, func(i, j int) bool {
		ti, tj := ordered[i].CloseTime(), ordered[j].CloseTime()
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return ordered[i].EntryID < ordered[j].EntryID
	})
	winRun, lossRun := 0, 0
	for _, t := range ordered {
		pnl := t.TotalRealizedPnL()
		switch {
		case pnl.IsPositive():
			winRun++
			lossRun = 0
			if winRun > stats.MaxConsecutiveWins {
				stats.MaxConsecutiveWins = winRun
			}
		case pnl.IsNegative():
			lossRun++
			winRun = 0
			if lossRun > stats.MaxConsecutiveLosses {
				stats.MaxConsecutiveLosses = lossRun
			}
		default:
			winRun, lossRun = 0, 0
		}
	}
	return stats
}

func addRBucket(d *RDistribution, r decimal.Decimal) {
	switch {
	case r.LessThan(decNeg2):
		d.BelowNeg2++
	case r.LessThan(decNeg1):
		d.Neg2ToNeg1++
	case r.IsNegative():
		d.Neg1To0++
	case r.LessThan(decOne):
		d.ZeroTo1++
	case r.LessThan(decTwo):
		d.OneTo2++
	case r.LessThan(decThree):
		d.TwoTo3++
	default:
		d.ThreeAndUp++
	}
}

// --- Aggregate overview (design §7.4) ---

// AggregateTrackerInput is one tracker's data for the aggregate overview.
// Callers select the trackers (mode=live, non-archived).
type AggregateTrackerInput struct {
	TrackerID string
	// Rows is the tracker's full daily series sorted by TradeDate ascending.
	Rows []DailyRow
	// Trades are the tracker's closed trades.
	Trades []ClosedTrade
	// OpenLots are the tracker's active lots with remaining quantity > 0.
	OpenLots []OpenLot
	// OpenLotDays is the tracker's per-day open lot counts (see OpenLotDays);
	// used for exposure. nil counts as all-zero.
	OpenLotDays map[Date]int
}

// AggregateTrackerSummary is one tracker's summary row inside the aggregate
// overview, computed with the same per-tracker functions.
type AggregateTrackerSummary struct {
	TrackerID    string
	Performance  PerformanceMetrics
	TradeStats   TradeStats
	OpenLotCount int
	// LatestCash and LatestDate come from the tracker's latest daily row
	// (independent of the range filter); nil when the tracker has no rows.
	LatestCash *decimal.Decimal
	LatestDate *Date
}

// AggregateInput is the input for ComputeAggregateOverview.
type AggregateInput struct {
	Trackers []AggregateTrackerInput
	// Marks is the latest mark per normalized symbol across all trackers,
	// used to mark the pooled open lots. nil leaves all marks missing.
	Marks map[string]Mark
	// Range optionally restricts the performance metrics, trade stats and
	// per-tracker metrics (inclusive). Combined daily rows are always built
	// over the full union of dates so the range-start return basis is
	// preserved.
	Range DateRange
}

// AggregateOverview is the design §7.4 aggregate across live, non-archived
// trackers.
type AggregateOverview struct {
	CombinedRows  []DailyRow
	Performance   PerformanceMetrics
	TradeStats    TradeStats
	OpenPositions []OpenPosition
	OpenLotCount  int
	Trackers      []AggregateTrackerSummary
}

// CombineDailyRows sums the tracker_daily columns (cash, positions_value,
// equity, external_flow) of several trackers across the union of their trade
// dates. A tracker absent on a date contributes 0. The combined daily return
// is computed from the summed equity and external flow with the valuation
// formula r_t = (equity_t − external_flow_t) / equity_{t−1} − 1 when
// equity_{t−1} > 0, else 0, using the previous combined date. Combined rows
// have an empty TrackerID and no flags. rows must be sorted by TradeDate
// ascending within each group; the returned rows are sorted by TradeDate.
func CombineDailyRows(groups [][]DailyRow) []DailyRow {
	type sums struct {
		cash      decimal.Decimal
		positions decimal.Decimal
		equity    decimal.Decimal
		external  decimal.Decimal
	}
	byDate := make(map[Date]*sums)
	dates := make([]Date, 0)
	for _, rows := range groups {
		for _, row := range rows {
			s, ok := byDate[row.TradeDate]
			if !ok {
				s = &sums{
					cash:      decimal.Zero,
					positions: decimal.Zero,
					equity:    decimal.Zero,
					external:  decimal.Zero,
				}
				byDate[row.TradeDate] = s
				dates = append(dates, row.TradeDate)
			}
			s.cash = s.cash.Add(row.Cash)
			s.positions = s.positions.Add(row.PositionsValue)
			s.equity = s.equity.Add(row.Equity)
			s.external = s.external.Add(row.ExternalFlow)
		}
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i] < dates[j] })

	out := make([]DailyRow, 0, len(dates))
	prevEquity := decimal.Zero
	for _, date := range dates {
		s := byDate[date]
		dailyReturn := decimal.Zero
		if prevEquity.IsPositive() {
			dailyReturn = s.equity.Sub(s.external).Sub(prevEquity).DivRound(prevEquity, ReturnPlaces)
		}
		out = append(out, DailyRow{
			TradeDate:      date,
			Cash:           s.cash,
			PositionsValue: s.positions,
			Equity:         s.equity,
			ExternalFlow:   s.external,
			DailyReturn:    dailyReturn,
		})
		prevEquity = s.equity
	}
	return out
}

// ComputeAggregateOverview combines the given trackers per design §7.4:
//
//   - CombinedRows sums cash/positions_value/equity/external_flow across the
//     union of trade dates (absent tracker = 0) and computes the daily return
//     on the summed columns (CombineDailyRows).
//   - Performance runs the same ComputePerformance over CombinedRows, with
//     combined open-lot days = per-date sum of the trackers' OpenLotDays.
//   - TradeStats pools all trackers' closed trades and applies Range.
//   - OpenPositions marks the pooled open lots with Marks (Marks nil leaves
//     marks missing); OpenLotCount is the number of pooled open lots.
//   - Trackers holds one summary per input tracker reusing ComputePerformance,
//     ComputeTradeStats, the tracker's open lot count and latest cash.
func ComputeAggregateOverview(in AggregateInput) AggregateOverview {
	out := AggregateOverview{
		CombinedRows:  []DailyRow{},
		OpenPositions: []OpenPosition{},
		Trackers:      make([]AggregateTrackerSummary, 0, len(in.Trackers)),
	}

	rowGroups := make([][]DailyRow, 0, len(in.Trackers))
	var pooledTrades []ClosedTrade
	var pooledLots []OpenLot
	combinedOpenLotDays := map[Date]int{}
	anyOpenLotDays := false

	for _, t := range in.Trackers {
		rowGroups = append(rowGroups, t.Rows)
		pooledTrades = append(pooledTrades, t.Trades...)
		pooledLots = append(pooledLots, t.OpenLots...)
		if t.OpenLotDays != nil {
			anyOpenLotDays = true
			for date, count := range t.OpenLotDays {
				if count > 0 {
					combinedOpenLotDays[date] += count
				}
			}
		}

		summary := AggregateTrackerSummary{
			TrackerID:   t.TrackerID,
			Performance: ComputePerformance(PerformanceInput{Rows: t.Rows, Range: in.Range, OpenLotDays: t.OpenLotDays}),
			TradeStats:  ComputeTradeStats(t.Trades, in.Range),
		}
		for _, lot := range t.OpenLots {
			if lot.RemainingQuantity.IsPositive() {
				summary.OpenLotCount++
			}
		}
		if len(t.Rows) > 0 {
			last := t.Rows[len(t.Rows)-1]
			cash := last.Cash
			date := last.TradeDate
			summary.LatestCash = &cash
			summary.LatestDate = &date
		}
		out.Trackers = append(out.Trackers, summary)
	}

	out.CombinedRows = CombineDailyRows(rowGroups)
	var lotDays map[Date]int
	if anyOpenLotDays {
		lotDays = combinedOpenLotDays
	}
	out.Performance = ComputePerformance(PerformanceInput{
		Rows:        out.CombinedRows,
		Range:       in.Range,
		OpenLotDays: lotDays,
	})
	out.TradeStats = ComputeTradeStats(pooledTrades, in.Range)
	out.OpenPositions = ComputeOpenPositions(pooledLots, in.Marks)
	out.OpenLotCount = len(out.OpenPositions)
	return out
}
