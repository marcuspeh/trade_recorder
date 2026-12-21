package core

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/shopspring/decimal"
)

// This file holds the pure valuation domain computations (design §6.1–§6.3):
// the effective trade date rule, the incremental daily row builder and the
// TWR chaining helpers. Nothing here reads the clock, the database or HTTP:
// callers inject the trading calendar and marks, and ledger events carry
// effective dates already assigned through EffectiveDate.

// CalendarDay is the exchange session answer for one America/New_York calendar
// date. It mirrors the fields of market_days / clients.Session that valuation
// needs (the calendar adapter lives outside core).
type CalendarDay struct {
	// Date is the calendar date this answer belongs to. It is informational;
	// callers pass the date explicitly to TradingCalendar.Session.
	Date Date
	// IsTradingDay is true when the exchange held a session on Date.
	IsTradingDay bool
	// SessionCloseUTC is the session close as a UTC instant (16:00 ET, or
	// 13:00 ET on an early close). It must be nil on non-trading days and
	// non-nil on trading days.
	SessionCloseUTC *time.Time
}

// TradingCalendar supplies exchange sessions for the effective-date rule
// (§6.1) and the list of trading dates in a valuation horizon (§6.3).
//
// Implementations must be pure lookups over pre-fetched calendar data: Session
// must answer for every calendar date asked about, including weekends and
// holidays (returning IsTradingDay=false). ok=false means the calendar has no
// answer for the date (missing/not fetched); EffectiveDate and BuildDailyRows
// treat a missing calendar answer as an error rather than guessing.
type TradingCalendar interface {
	// Session returns the session for the New York calendar date.
	Session(date Date) (day CalendarDay, ok bool)
	// NextTradingDay returns the first trading day strictly after date, or
	// ok=false when the calendar has no later trading day available.
	NextTradingDay(date Date) (next Date, ok bool)
}

// MarkLookbackTradingDays bounds the backward lookback used to seed
// carry-forward marks before the first valuation date (design §6.3). The
// builder walks at most this many prior trading days, querying Marks, to find
// the latest prior close for each symbol. Missing calendar answers stop the
// lookback without error; symbols with no close in the window fall back to
// NO_MARK and mark at lot cost. Callers that pre-fetch marks before calling
// BuildDailyRows use this constant to cover the same window.
const MarkLookbackTradingDays = 10

// EffectiveDate assigns the effective trade date to a ledger timestamp using
// the one date rule of design §6.1:
//
//	local = ts.In(America/New_York)
//	d     = local calendar date
//	if d is a trading day and ts <= session_close_utc(d): effective = d
//	else:                                                   effective = next trading day after d
//
// The comparison against the close is inclusive (ts == close stays on d), and
// it is done on absolute instants so DST and UTC timestamps are handled
// correctly. An early close uses the session's own SessionCloseUTC.
//
// A zero timestamp, nil calendar, missing calendar answer, a trading day with
// no session close, or a missing next trading day returns an error.
//
// The timestamp conversion uses America/New_York loaded once via
// time.LoadLocation with time/tzdata embedded; no clock is consulted.
func EffectiveDate(ts time.Time, cal TradingCalendar) (Date, error) {
	if cal == nil {
		return "", errors.New("core: effective date: nil calendar")
	}
	if ts.IsZero() {
		return "", errors.New("core: effective date: zero timestamp")
	}
	d := Date(ts.In(newYorkLocation()).Format(DateLayout))
	day, ok := cal.Session(d)
	if !ok {
		return "", fmt.Errorf("core: effective date: calendar has no session for %s", d)
	}
	if day.IsTradingDay {
		if day.SessionCloseUTC == nil {
			return "", fmt.Errorf("core: effective date: trading day %s has no session close", d)
		}
		if !ts.After(*day.SessionCloseUTC) {
			return d, nil
		}
	}
	next, ok := cal.NextTradingDay(d)
	if !ok {
		return "", fmt.Errorf("core: effective date: no trading day after %s", d)
	}
	return next, nil
}

var (
	newYorkOnce sync.Once
	newYorkLoc  *time.Location
)

// newYorkLocation returns America/New_York. The package embeds time/tzdata so
// the lookup works even in images without system zoneinfo; UTC is a
// DST-independent fallback for the unreachable load-failure case.
func newYorkLocation() *time.Location {
	newYorkOnce.Do(func() {
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			loc = time.UTC
		}
		newYorkLoc = loc
	})
	return newYorkLoc
}

// MarkProvider returns the closing price used to mark a symbol on a trading
// date. ok=false means no bar exists for that (symbol, date); the builder then
// carries forward the latest prior close or, when none exists yet, marks the
// lot at its entry price. symbol is normalized (trimmed, uppercased).
type MarkProvider interface {
	Mark(symbol string, date Date) (close decimal.Decimal, ok bool)
}

// MarkFunc adapts a function to MarkProvider.
type MarkFunc func(symbol string, date Date) (close decimal.Decimal, ok bool)

// Mark implements MarkProvider.
func (f MarkFunc) Mark(symbol string, date Date) (decimal.Decimal, bool) {
	return f(symbol, date)
}

// MapMarks is an in-memory MarkProvider backed by nested maps keyed by
// normalized symbol and trade date.
type MapMarks map[string]map[Date]decimal.Decimal

// Mark implements MarkProvider.
func (m MapMarks) Mark(symbol string, date Date) (decimal.Decimal, bool) {
	byDate, ok := m[symbol]
	if !ok {
		return decimal.Zero, false
	}
	price, ok := byDate[date]
	return price, ok
}

// EntryEvent is one entry fill with its effective trade date already assigned
// (§6.1). Price is the per-unit entry price, Commission the full entry
// commission, and ID a non-empty unique identifier referenced by ExitEvent.
// Symbol is trimmed and uppercased when the rows are built.
type EntryEvent struct {
	ID         string
	Symbol     string
	Side       Side
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	Commission decimal.Decimal
	Date       Date
}

// ExitEvent is one exit allocation (the quantity of a single entry it closes)
// with its effective trade date already assigned. EntryID references an
// EntryEvent in the same input. Commission is this allocation's share of the
// exit fill's commission.
type ExitEvent struct {
	EntryID    string
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	Commission decimal.Decimal
	Date       Date
}

// CashFlowEvent is one cash flow with its effective trade date already
// assigned. Amount is the signed cash change (positive into the tracker,
// negative out). External flows are derived from Type: DEPOSIT and WITHDRAWAL
// are external (excluded from TWR), DIVIDEND and ADJUSTMENT are internal.
type CashFlowEvent struct {
	Type   CashFlowType
	Amount decimal.Decimal
	Date   Date
}

// ValuationInput is the complete pure input for BuildDailyRows.
//
// Mode selects the horizon rule:
//   - live: the valuation ends at Horizon (the latest completed session
//     resolved by the caller, e.g. clients.CachedSource.LastCompletedSession).
//   - backtest: if EndedAt is set the valuation ends at its effective date;
//     otherwise it ends at the latest effective date among the ledger events
//     and cash flows (or the first valuation date when there are none).
//     Horizon is ignored in backtest mode.
//
// EndedAt is interpreted via EffectiveDate for backtest mode, matching the
// started_at rule. This resolves the design §6.3 wording "min(ended_at, last
// event date) (or ended_at if set)" by treating EndedAt, when set, as the
// framework-owned end of the backtest range (including trailing flat days);
// events dated after it are outside the horizon.
type ValuationInput struct {
	TrackerID string
	Mode      Mode
	StartedAt time.Time
	EndedAt   *time.Time
	Horizon   Date
	Entries   []EntryEvent
	Exits     []ExitEvent
	CashFlows []CashFlowEvent
	Calendar  TradingCalendar
	Marks     MarkProvider
}

// BuildDailyRows computes the tracker_daily rows for the trading dates in the
// valuation horizon from the ledger inputs, using the incremental scan of
// design §6.3:
//
//	cash(t)          = sum of flows, exits and entries effective on or before t
//	                   with entry cash = -d*price*qty - commission and
//	                   exit cash = d*price*qty - commission
//	                   where d = +1 for LONG and -1 for SHORT
//	positions(t)     = sum over lots still open at t of d * remaining(t) * mark
//	equity(t)        = cash(t) + positions(t)
//	external_flow(t) = external (DEPOSIT/WITHDRAWAL) flows applied on t
//	r_t              = (equity(t) - external_flow(t)) / equity(t-1) - 1
//	                   when equity(t-1) > 0, else 0
//
// Both the position value and the trade cash are signed by direction, so a
// short entry has zero equity absent fees and equity = cash + positions holds
// for both sides. Inventory is tracked per entry lot: remaining quantity is
// reduced by exits referencing the entry; exits that over-close a lot are
// rejected with an error.
//
// Horizon and dates:
//   - The first valuation date is the earliest effective date among StartedAt
//     (assigned via EffectiveDate) and all entries, exits and cash flows.
//   - Rows are produced for every trading date of the calendar in [first,
//     last] inclusive, including flat/no-activity days.
//   - Events are applied on the first row date on or after their effective
//     date; because EffectiveDate always yields a trading day, this is the
//     event's own date for correctly assigned events.
//   - A live horizon before the first valuation date yields an empty slice
//     (nothing has completed yet). A tracker with no ledger events still
//     yields flat zero-equity rows from its first date to the horizon.
//
// Ledger event and cash flow effective dates must be trading days of the
// calendar; non-trading or missing calendar dates are rejected with an error.
//
// Marks and flags:
//   - If MarkProvider has a bar for (symbol, date), that close is used.
//   - If the bar is missing but a prior close exists for the symbol, the
//     latest prior close is carried forward and MISSING_MARK:<SYMBOL> is added
//     to the row flags. Prior closes are tracked across the valuation trading
//     dates scanned so far; before the first valuation date the builder looks
//     back up to MarkLookbackTradingDays trading days via Calendar.Session and
//     Marks to seed each symbol's last close (a missing calendar answer simply
//     ends that lookback). Thus a missing bar on the first valuation date
//     carries forward an available prior close when one exists in the bound.
//   - If no prior close exists in range or lookback, each open lot is marked at
//     its own entry price (cost) and NO_MARK:<SYMBOL> is added.
//   - Flags are added only for symbols with an open lot on that date (flat
//     days carry no flag), deduplicated and sorted lexicographically; a row
//     with no flags has Flags nil.
//
// Precision: arithmetic is exact decimal.Decimal. Output money fields
// (Cash, PositionsValue, Equity, ExternalFlow) are RoundMoney (6 dp,
// half-up). Because each money field is rounded independently, persisted
// Cash + PositionsValue may differ from persisted Equity by 1e-6; returns do
// not use those rounded values. DailyReturn uses the exact unrounded equities
// and exact external flow of this and the previous row and is rounded once
// half-up to 12 dp via a single DivRound of
// (equity - externalFlow - prevEquity) / prevEquity; this avoids the 16-digit
// default DivisionPrecision and double rounding. Row.ComputedAt is left zero
// (the repository fills the database timestamp).
//
// Reusing DailyRow keeps persistence direct; TrackerID is copied from the
// input.
func BuildDailyRows(in ValuationInput) ([]DailyRow, error) {
	if in.Calendar == nil {
		return nil, errors.New("core: valuation: calendar is required")
	}
	if in.Marks == nil {
		return nil, errors.New("core: valuation: marks provider is required")
	}
	if !in.Mode.Valid() {
		return nil, fmt.Errorf("core: valuation: mode must be live or backtest, got %q", in.Mode)
	}
	if in.StartedAt.IsZero() {
		return nil, errors.New("core: valuation: started_at is required")
	}

	var (
		haveEvent    bool
		minEventDate Date
		maxEventDate Date
	)
	trackEventDate := func(d Date) {
		if !haveEvent {
			minEventDate, maxEventDate, haveEvent = d, d, true
			return
		}
		if d < minEventDate {
			minEventDate = d
		}
		if d > maxEventDate {
			maxEventDate = d
		}
	}

	lots := make([]valuationLot, len(in.Entries))
	entryIndex := make(map[string]int, len(in.Entries))
	symbolSet := make(map[string]struct{}, len(in.Entries))
	for i, e := range in.Entries {
		if e.ID == "" {
			return nil, fmt.Errorf("core: valuation: entry at index %d has an empty id", i)
		}
		if _, dup := entryIndex[e.ID]; dup {
			return nil, fmt.Errorf("core: valuation: duplicate entry id %q", e.ID)
		}
		if !e.Date.Valid() {
			return nil, fmt.Errorf("core: valuation: entry %q has invalid date %q", e.ID, e.Date)
		}
		if err := validateEventTradingDate(in.Calendar, e.Date, fmt.Sprintf("entry %q", e.ID)); err != nil {
			return nil, err
		}
		symbol := normalizeValuationSymbol(e.Symbol)
		if symbol == "" {
			return nil, fmt.Errorf("core: valuation: entry %q has an empty symbol", e.ID)
		}
		if !e.Side.Valid() {
			return nil, fmt.Errorf("core: valuation: entry %q has invalid side %q", e.ID, e.Side)
		}
		if !e.Quantity.IsPositive() {
			return nil, fmt.Errorf("core: valuation: entry %q quantity must be > 0", e.ID)
		}
		if !e.Price.IsPositive() {
			return nil, fmt.Errorf("core: valuation: entry %q price must be > 0", e.ID)
		}
		if e.Commission.IsNegative() {
			return nil, fmt.Errorf("core: valuation: entry %q commission must be >= 0", e.ID)
		}
		entryIndex[e.ID] = i
		lots[i] = valuationLot{
			symbol:     symbol,
			side:       e.Side,
			quantity:   e.Quantity,
			price:      e.Price,
			commission: e.Commission,
			date:       e.Date,
		}
		symbolSet[symbol] = struct{}{}
		trackEventDate(e.Date)
	}

	type valuationExit struct {
		entryIdx   int
		quantity   decimal.Decimal
		price      decimal.Decimal
		commission decimal.Decimal
		date       Date
	}
	exits := make([]valuationExit, 0, len(in.Exits))
	exitTotals := make(map[int]decimal.Decimal, len(in.Exits))
	for i, x := range in.Exits {
		idx, ok := entryIndex[x.EntryID]
		if !ok {
			return nil, fmt.Errorf("core: valuation: exit at index %d references unknown entry %q", i, x.EntryID)
		}
		if !x.Date.Valid() {
			return nil, fmt.Errorf("core: valuation: exit for entry %q has invalid date %q", x.EntryID, x.Date)
		}
		if err := validateEventTradingDate(in.Calendar, x.Date, fmt.Sprintf("exit for entry %q", x.EntryID)); err != nil {
			return nil, err
		}
		if x.Date < lots[idx].date {
			return nil, fmt.Errorf("core: valuation: exit for entry %q effective %s precedes entry effective %s",
				x.EntryID, x.Date, lots[idx].date)
		}
		if !x.Quantity.IsPositive() {
			return nil, fmt.Errorf("core: valuation: exit for entry %q quantity must be > 0", x.EntryID)
		}
		if !x.Price.IsPositive() {
			return nil, fmt.Errorf("core: valuation: exit for entry %q price must be > 0", x.EntryID)
		}
		if x.Commission.IsNegative() {
			return nil, fmt.Errorf("core: valuation: exit for entry %q commission must be >= 0", x.EntryID)
		}
		exitTotals[idx] = exitTotals[idx].Add(x.Quantity)
		exits = append(exits, valuationExit{
			entryIdx:   idx,
			quantity:   x.Quantity,
			price:      x.Price,
			commission: x.Commission,
			date:       x.Date,
		})
		trackEventDate(x.Date)
	}
	for idx, total := range exitTotals {
		if total.GreaterThan(lots[idx].quantity) {
			return nil, fmt.Errorf("core: valuation: exits for entry %q total %s exceed entry quantity %s",
				in.Entries[idx].ID, total, lots[idx].quantity)
		}
	}

	type valuationFlow struct {
		typ    CashFlowType
		amount decimal.Decimal
		date   Date
	}
	flows := make([]valuationFlow, 0, len(in.CashFlows))
	for i, f := range in.CashFlows {
		if !f.Date.Valid() {
			return nil, fmt.Errorf("core: valuation: cash flow at index %d has invalid date %q", i, f.Date)
		}
		if err := validateEventTradingDate(in.Calendar, f.Date, fmt.Sprintf("cash flow at index %d", i)); err != nil {
			return nil, err
		}
		if !f.Type.Valid() {
			return nil, fmt.Errorf("core: valuation: cash flow at index %d has invalid type %q", i, f.Type)
		}
		flows = append(flows, valuationFlow{typ: f.Type, amount: f.Amount, date: f.Date})
		trackEventDate(f.Date)
	}

	startDate, err := EffectiveDate(in.StartedAt, in.Calendar)
	if err != nil {
		return nil, fmt.Errorf("core: valuation: started_at: %w", err)
	}
	first := startDate
	if haveEvent && minEventDate < first {
		first = minEventDate
	}

	var last Date
	switch in.Mode {
	case ModeLive:
		if !in.Horizon.Valid() {
			return nil, fmt.Errorf("core: valuation: live mode requires a valid horizon date, got %q", in.Horizon)
		}
		last = in.Horizon
	case ModeBacktest:
		if in.EndedAt != nil {
			if in.EndedAt.IsZero() {
				return nil, errors.New("core: valuation: ended_at must not be zero when set")
			}
			ended, err := EffectiveDate(*in.EndedAt, in.Calendar)
			if err != nil {
				return nil, fmt.Errorf("core: valuation: ended_at: %w", err)
			}
			last = ended
		} else if haveEvent {
			last = maxEventDate
		} else {
			last = first
		}
	}

	dates, err := tradingDatesBetween(in.Calendar, first, last)
	if err != nil {
		return nil, err
	}
	if len(dates) == 0 {
		return []DailyRow{}, nil
	}

	symbols := make([]string, 0, len(symbolSet))
	for symbol := range symbolSet {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)
	symbolIndex := make(map[string]int, len(symbols))
	for i, symbol := range symbols {
		symbolIndex[symbol] = i
	}
	for i := range lots {
		lots[i].symbolIdx = symbolIndex[lots[i].symbol]
	}

	entryOrder := make([]int, len(lots))
	for i := range lots {
		entryOrder[i] = i
	}
	sort.SliceStable(entryOrder, func(a, b int) bool {
		return lots[entryOrder[a]].date < lots[entryOrder[b]].date
	})
	sort.SliceStable(exits, func(i, j int) bool { return exits[i].date < exits[j].date })
	sort.SliceStable(flows, func(i, j int) bool { return flows[i].date < flows[j].date })

	const (
		markOK uint8 = iota
		markMissing
		markNone
	)
	type markResolution struct {
		price  decimal.Decimal
		status uint8
	}
	type markState struct {
		lastClose decimal.Decimal
		hasClose  bool
	}
	states := make([]markState, len(symbols))
	resolutions := make([]markResolution, len(symbols))

	// Seed carry-forward state with prior closes before the first valuation
	// date, walking backward at most MarkLookbackTradingDays trading days.
	// A missing calendar answer ends the lookback without error.
	if len(symbols) > 0 {
		cur, err := time.Parse(DateLayout, string(dates[0]))
		if err != nil {
			return nil, fmt.Errorf("core: valuation: parse first date %q: %w", dates[0], err)
		}
		seeded, tradingDays := 0, 0
		for tradingDays < MarkLookbackTradingDays && seeded < len(symbols) {
			cur = cur.AddDate(0, 0, -1)
			date := Date(cur.Format(DateLayout))
			day, ok := in.Calendar.Session(date)
			if !ok {
				break
			}
			if !day.IsTradingDay {
				continue
			}
			tradingDays++
			for i, symbol := range symbols {
				if states[i].hasClose {
					continue
				}
				if price, ok := in.Marks.Mark(symbol, date); ok {
					states[i].lastClose = price
					states[i].hasClose = true
					seeded++
				}
			}
		}
	}

	rows := make([]DailyRow, 0, len(dates))
	cash := decimal.Zero
	prevEquity := decimal.Zero
	entryPtr, exitPtr, flowPtr := 0, 0, 0

	for _, date := range dates {
		for entryPtr < len(entryOrder) && lots[entryOrder[entryPtr]].date <= date {
			l := &lots[entryOrder[entryPtr]]
			d := sideDirection(l.side)
			cash = cash.Sub(d.Mul(l.price).Mul(l.quantity)).Sub(l.commission)
			l.remaining = l.quantity
			entryPtr++
		}
		for exitPtr < len(exits) && exits[exitPtr].date <= date {
			x := exits[exitPtr]
			l := &lots[x.entryIdx]
			if x.quantity.GreaterThan(l.remaining) {
				return nil, fmt.Errorf("core: valuation: exit of %s exceeds remaining %s on entry %q",
					x.quantity, l.remaining, in.Entries[x.entryIdx].ID)
			}
			d := sideDirection(l.side)
			cash = cash.Add(d.Mul(x.price).Mul(x.quantity)).Sub(x.commission)
			l.remaining = l.remaining.Sub(x.quantity)
			exitPtr++
		}
		dayExternal := decimal.Zero
		for flowPtr < len(flows) && flows[flowPtr].date <= date {
			f := flows[flowPtr]
			cash = cash.Add(f.amount)
			if isExternalCashFlowType(f.typ) {
				dayExternal = dayExternal.Add(f.amount)
			}
			flowPtr++
		}

		for i, symbol := range symbols {
			st := &states[i]
			if price, ok := in.Marks.Mark(symbol, date); ok {
				st.lastClose = price
				st.hasClose = true
				resolutions[i] = markResolution{price: price, status: markOK}
			} else if st.hasClose {
				resolutions[i] = markResolution{price: st.lastClose, status: markMissing}
			} else {
				resolutions[i] = markResolution{status: markNone}
			}
		}

		positions := decimal.Zero
		var flags []string
		for i := range lots {
			l := &lots[i]
			if !l.remaining.IsPositive() {
				continue
			}
			res := resolutions[l.symbolIdx]
			mark := res.price
			switch res.status {
			case markMissing:
				flags = append(flags, "MISSING_MARK:"+l.symbol)
			case markNone:
				mark = l.price
				flags = append(flags, "NO_MARK:"+l.symbol)
			}
			positions = positions.Add(sideDirection(l.side).Mul(l.remaining).Mul(mark))
		}

		equity := cash.Add(positions)
		dailyReturn := decimal.Zero
		if prevEquity.IsPositive() {
			dailyReturn = equity.Sub(dayExternal).Sub(prevEquity).DivRound(prevEquity, ReturnPlaces)
		}

		rows = append(rows, DailyRow{
			TrackerID:      in.TrackerID,
			TradeDate:      date,
			Cash:           RoundMoney(cash),
			PositionsValue: RoundMoney(positions),
			Equity:         RoundMoney(equity),
			ExternalFlow:   RoundMoney(dayExternal),
			DailyReturn:    dailyReturn,
			Flags:          normalizeValuationFlags(flags),
		})
		prevEquity = equity
	}
	return rows, nil
}

type valuationLot struct {
	symbol     string
	symbolIdx  int
	side       Side
	quantity   decimal.Decimal
	remaining  decimal.Decimal
	price      decimal.Decimal
	commission decimal.Decimal
	date       Date
}

// validateEventTradingDate rejects event effective dates that are not trading
// days of the calendar (including missing calendar answers and trading days
// without a session close).
func validateEventTradingDate(cal TradingCalendar, date Date, label string) error {
	day, ok := cal.Session(date)
	if !ok {
		return fmt.Errorf("core: valuation: %s date %s: calendar has no session", label, date)
	}
	if !day.IsTradingDay {
		return fmt.Errorf("core: valuation: %s date %s is not a trading day", label, date)
	}
	if day.SessionCloseUTC == nil {
		return fmt.Errorf("core: valuation: %s date %s has no session close", label, date)
	}
	return nil
}

func sideDirection(side Side) decimal.Decimal {
	if side == SideShort {
		return decimal.NewFromInt(-1)
	}
	return decimal.NewFromInt(1)
}

func isExternalCashFlowType(t CashFlowType) bool {
	return t == CashFlowDeposit || t == CashFlowWithdrawal
}

func normalizeValuationSymbol(symbol string) string {
	return strings.ToUpper(strings.TrimSpace(symbol))
}

func normalizeValuationFlags(flags []string) []string {
	if len(flags) == 0 {
		return nil
	}
	sort.Strings(flags)
	out := flags[:1]
	for _, f := range flags[1:] {
		if f != out[len(out)-1] {
			out = append(out, f)
		}
	}
	return out
}

// tradingDatesBetween returns every trading date in [first, last] in ascending
// order, using the calendar's sessions and NextTradingDay. A non-trading first
// date is clamped forward to the next trading day; an empty slice is returned
// when first > last or when no trading day falls in the range. Missing
// calendar answers are errors.
func tradingDatesBetween(cal TradingCalendar, first, last Date) ([]Date, error) {
	if first > last {
		return []Date{}, nil
	}
	day, ok := cal.Session(first)
	if !ok {
		return nil, fmt.Errorf("core: valuation: calendar has no session for %s", first)
	}
	cur := first
	if !day.IsTradingDay {
		next, ok := cal.NextTradingDay(first)
		if !ok {
			return nil, fmt.Errorf("core: valuation: calendar has no trading day after %s", first)
		}
		cur = next
	}
	dates := make([]Date, 0)
	for cur <= last {
		dates = append(dates, cur)
		if cur == last {
			break
		}
		next, ok := cal.NextTradingDay(cur)
		if !ok {
			return nil, fmt.Errorf("core: valuation: calendar has no trading day after %s", cur)
		}
		if next <= cur {
			return nil, fmt.Errorf("core: valuation: calendar next trading day after %s (%s) did not advance", cur, next)
		}
		if next > last {
			break
		}
		cur = next
	}
	return dates, nil
}

// ChainReturns compounds daily returns into a cumulative time-weighted return:
// Π(1 + r_i) − 1. The result is exact (unrounded); callers round with
// RoundReturn at serialization. An empty slice returns 0.
func ChainReturns(returns []decimal.Decimal) decimal.Decimal {
	one := decimal.NewFromInt(1)
	growth := one
	for _, r := range returns {
		growth = growth.Mul(one.Add(r))
	}
	return growth.Sub(one)
}

// CumulativeTWR chains the DailyReturn of each row with ChainReturns.
func CumulativeTWR(rows []DailyRow) decimal.Decimal {
	returns := make([]decimal.Decimal, len(rows))
	for i, row := range rows {
		returns[i] = row.DailyReturn
	}
	return ChainReturns(returns)
}
