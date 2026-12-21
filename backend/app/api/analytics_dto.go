package api

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Analytics wire DTOs. Rounding follows the existing conventions: money and
// prices are 6 dp JSON numbers (core.MoneyJSON), returns/ratios/percentages
// are 12 dp JSON numbers (core.ReturnJSON), timestamps are RFC3339 UTC,
// date-only values are YYYY-MM-DD, nullable metrics marshal as null, and
// collections marshal as [] rather than null.

func dateStrPtr(d *core.Date) *string {
	if d == nil || *d == "" {
		return nil
	}
	s := string(*d)
	return &s
}

func durationSecondsJSON(d time.Duration) json.Number {
	secs := decimal.NewFromInt(int64(d)).DivRound(decimal.NewFromInt(int64(time.Second)), 6)
	return json.Number(secs.String())
}

func durationSecondsPtr(d *time.Duration) *json.Number {
	if d == nil {
		return nil
	}
	n := durationSecondsJSON(*d)
	return &n
}

// --- performance metrics (§7.1) ---

type monthlyReturnJSON struct {
	Month  string      `json:"month"`
	Return json.Number `json:"return"`
}

type performanceJSON struct {
	StartingValue         *json.Number          `json:"starting_value"`
	EndingValue           *json.Number          `json:"ending_value"`
	NetDeposits           json.Number           `json:"net_deposits"`
	TradingDays           int                   `json:"trading_days"`
	TotalReturn           *json.Number          `json:"total_return"`
	RangeReturnBasis      core.RangeReturnBasis `json:"range_return_basis"`
	CAGR                  *json.Number          `json:"cagr"`
	Volatility            *json.Number          `json:"volatility"`
	Sharpe                *json.Number          `json:"sharpe"`
	Sortino               *json.Number          `json:"sortino"`
	MaxDrawdown           json.Number           `json:"max_drawdown"`
	MaxDrawdownPeakDate   *string               `json:"max_drawdown_peak_date"`
	MaxDrawdownTroughDate *string               `json:"max_drawdown_trough_date"`
	MonthlyReturns        []monthlyReturnJSON   `json:"monthly_returns"`
	Exposure              json.Number           `json:"exposure"`
	AvgFractionInvested   *json.Number          `json:"avg_fraction_invested"`
}

func toPerformanceJSON(m core.PerformanceMetrics) performanceJSON {
	monthly := make([]monthlyReturnJSON, 0, len(m.MonthlyReturns))
	for _, mr := range m.MonthlyReturns {
		monthly = append(monthly, monthlyReturnJSON{
			Month:  mr.Month,
			Return: core.ReturnJSON(mr.Return),
		})
	}
	return performanceJSON{
		StartingValue:         moneyPtr(m.StartingValue),
		EndingValue:           moneyPtr(m.EndingValue),
		NetDeposits:           core.MoneyJSON(m.NetDeposits),
		TradingDays:           m.TradingDays,
		TotalReturn:           returnPtr(m.TotalReturn),
		RangeReturnBasis:      m.RangeReturnBasis,
		CAGR:                  returnPtr(m.CAGR),
		Volatility:            returnPtr(m.Volatility),
		Sharpe:                returnPtr(m.Sharpe),
		Sortino:               returnPtr(m.Sortino),
		MaxDrawdown:           core.ReturnJSON(m.MaxDrawdown),
		MaxDrawdownPeakDate:   dateStrPtr(m.MaxDrawdownPeakDate),
		MaxDrawdownTroughDate: dateStrPtr(m.MaxDrawdownTroughDate),
		MonthlyReturns:        monthly,
		Exposure:              core.ReturnJSON(m.Exposure),
		AvgFractionInvested:   returnPtr(m.AvgFractionInvested),
	}
}

// --- trade statistics (§7.2) ---

type rDistributionJSON struct {
	BelowNeg2  int `json:"below_neg_2"`
	Neg2ToNeg1 int `json:"neg_2_to_neg_1"`
	Neg1To0    int `json:"neg_1_to_0"`
	ZeroTo1    int `json:"zero_to_1"`
	OneTo2     int `json:"one_to_2"`
	TwoTo3     int `json:"two_to_3"`
	ThreeAndUp int `json:"three_and_up"`
}

type sideStatsJSON struct {
	Count   int          `json:"count"`
	WinRate *json.Number `json:"win_rate"`
	NetPnL  json.Number  `json:"net_pnl"`
}

type exitReasonStatJSON struct {
	Count  int         `json:"count"`
	NetPnL json.Number `json:"net_pnl"`
}

type exitReasonsJSON struct {
	SL      exitReasonStatJSON `json:"SL"`
	TP      exitReasonStatJSON `json:"TP"`
	MANUAL  exitReasonStatJSON `json:"MANUAL"`
	UNKNOWN exitReasonStatJSON `json:"UNKNOWN"`
}

type tradeStatsJSON struct {
	TotalTrades                   int               `json:"total_trades"`
	Wins                          int               `json:"wins"`
	Losses                        int               `json:"losses"`
	Scratches                     int               `json:"scratches"`
	WinRate                       *json.Number      `json:"win_rate"`
	GrossProfit                   json.Number       `json:"gross_profit"`
	GrossLoss                     json.Number       `json:"gross_loss"`
	NetRealizedPnL                json.Number       `json:"net_realized_pnl"`
	ProfitFactor                  *json.Number      `json:"profit_factor"`
	AverageWin                    *json.Number      `json:"average_win"`
	AverageLoss                   *json.Number      `json:"average_loss"`
	PayoffRatio                   *json.Number      `json:"payoff_ratio"`
	Expectancy                    *json.Number      `json:"expectancy"`
	ExpectancyR                   *json.Number      `json:"expectancy_r"`
	AverageRealizedR              *json.Number      `json:"average_realized_r"`
	AveragePlannedRR              *json.Number      `json:"average_planned_rr"`
	RDistribution                 rDistributionJSON `json:"r_distribution"`
	MaxConsecutiveWins            int               `json:"max_consecutive_wins"`
	MaxConsecutiveLosses          int               `json:"max_consecutive_losses"`
	AverageHoldingDurationSeconds *json.Number      `json:"average_holding_duration_seconds"`
	Long                          sideStatsJSON     `json:"long"`
	Short                         sideStatsJSON     `json:"short"`
	ExitReasons                   exitReasonsJSON   `json:"exit_reasons"`
}

func toTradeStatsJSON(s core.TradeStats) tradeStatsJSON {
	reason := func(stat core.ExitReasonStat) exitReasonStatJSON {
		return exitReasonStatJSON{Count: stat.Count, NetPnL: core.MoneyJSON(stat.NetPnL)}
	}
	return tradeStatsJSON{
		TotalTrades:      s.TotalTrades,
		Wins:             s.Wins,
		Losses:           s.Losses,
		Scratches:        s.Scratches,
		WinRate:          returnPtr(s.WinRate),
		GrossProfit:      core.MoneyJSON(s.GrossProfit),
		GrossLoss:        core.MoneyJSON(s.GrossLoss),
		NetRealizedPnL:   core.MoneyJSON(s.NetRealizedPnL),
		ProfitFactor:     returnPtr(s.ProfitFactor),
		AverageWin:       moneyPtr(s.AverageWin),
		AverageLoss:      moneyPtr(s.AverageLoss),
		PayoffRatio:      returnPtr(s.PayoffRatio),
		Expectancy:       moneyPtr(s.Expectancy),
		ExpectancyR:      returnPtr(s.ExpectancyR),
		AverageRealizedR: returnPtr(s.AverageRealizedR),
		AveragePlannedRR: returnPtr(s.AveragePlannedRR),
		RDistribution: rDistributionJSON{
			BelowNeg2:  s.RDistribution.BelowNeg2,
			Neg2ToNeg1: s.RDistribution.Neg2ToNeg1,
			Neg1To0:    s.RDistribution.Neg1To0,
			ZeroTo1:    s.RDistribution.ZeroTo1,
			OneTo2:     s.RDistribution.OneTo2,
			TwoTo3:     s.RDistribution.TwoTo3,
			ThreeAndUp: s.RDistribution.ThreeAndUp,
		},
		MaxConsecutiveWins:            s.MaxConsecutiveWins,
		MaxConsecutiveLosses:          s.MaxConsecutiveLosses,
		AverageHoldingDurationSeconds: durationSecondsPtr(s.AverageHoldingDuration),
		Long: sideStatsJSON{
			Count:   s.Long.Count,
			WinRate: returnPtr(s.Long.WinRate),
			NetPnL:  core.MoneyJSON(s.Long.NetPnL),
		},
		Short: sideStatsJSON{
			Count:   s.Short.Count,
			WinRate: returnPtr(s.Short.WinRate),
			NetPnL:  core.MoneyJSON(s.Short.NetPnL),
		},
		ExitReasons: exitReasonsJSON{
			SL:      reason(s.ExitReasons.SL),
			TP:      reason(s.ExitReasons.TP),
			MANUAL:  reason(s.ExitReasons.MANUAL),
			UNKNOWN: reason(s.ExitReasons.UNKNOWN),
		},
	}
}

// --- open positions (§7.3) ---

// openPositionJSON is a marked open or partially closed lot. Mark is the
// latest close from daily_closes for the symbol: mark_date is that row's
// trade_date (the session date) and mark_as_of is daily_closes.fetched_at (when
// the cache fetched the close, not the session date).
type openPositionJSON struct {
	EntryID           string           `json:"entry_id"`
	TrackerID         string           `json:"tracker_id"`
	Symbol            string           `json:"symbol"`
	Side              core.Side        `json:"side"`
	Status            core.EntryStatus `json:"status"`
	Quantity          json.Number      `json:"quantity"`
	RemainingQuantity json.Number      `json:"remaining_quantity"`
	EntryPrice        json.Number      `json:"entry_price"`
	EntryTime         string           `json:"entry_time"`
	Commission        json.Number      `json:"commission"`
	InitialSL         *json.Number     `json:"initial_sl"`
	InitialTP         *json.Number     `json:"initial_tp"`
	CurrentSL         *json.Number     `json:"current_sl"`
	CurrentTP         *json.Number     `json:"current_tp"`
	Source            core.Source      `json:"source"`
	Notes             *string          `json:"notes"`
	Tags              []string         `json:"tags"`
	Mark              *json.Number     `json:"mark"`
	MarkDate          *string          `json:"mark_date"`
	MarkAsOf          *string          `json:"mark_as_of"`
	UnrealizedPnL     *json.Number     `json:"unrealized_pnl"`
	UnrealizedR       *json.Number     `json:"unrealized_r"`
	PlannedRR         *json.Number     `json:"planned_rr"`
	CurrentRR         *json.Number     `json:"current_rr"`
	DistanceToSL      *json.Number     `json:"distance_to_sl"`
	DistanceToSLPct   *json.Number     `json:"distance_to_sl_pct"`
	DistanceToTP      *json.Number     `json:"distance_to_tp"`
	DistanceToTPPct   *json.Number     `json:"distance_to_tp_pct"`
	Warnings          []string         `json:"warnings"`
}

type positionsListJSON struct {
	Positions []openPositionJSON `json:"positions"`
}

func toOpenPositionJSON(p core.OpenPosition) openPositionJSON {
	status := core.EntryStatusOpen
	if p.RemainingQuantity.LessThan(p.Quantity) {
		status = core.EntryStatusPartiallyClosed
	}
	return openPositionJSON{
		EntryID:           p.EntryID,
		TrackerID:         p.TrackerID,
		Symbol:            p.Symbol,
		Side:              p.Side,
		Status:            status,
		Quantity:          core.MoneyJSON(p.Quantity),
		RemainingQuantity: core.MoneyJSON(p.RemainingQuantity),
		EntryPrice:        core.MoneyJSON(p.EntryPrice),
		EntryTime:         jsonTime(p.EntryTime),
		Commission:        core.MoneyJSON(p.EntryCommission),
		InitialSL:         moneyPtr(p.InitialSL),
		InitialTP:         moneyPtr(p.InitialTP),
		CurrentSL:         moneyPtr(p.CurrentSL),
		CurrentTP:         moneyPtr(p.CurrentTP),
		Source:            p.Source,
		Notes:             p.Notes,
		Tags:              nonNilStrings(p.Tags),
		Mark:              moneyPtr(p.Mark),
		MarkDate:          dateStrPtr(p.MarkDate),
		MarkAsOf:          jsonTimePtr(p.MarkAsOf),
		UnrealizedPnL:     moneyPtr(p.UnrealizedPnL),
		UnrealizedR:       returnPtr(p.UnrealizedR),
		PlannedRR:         returnPtr(p.PlannedRR),
		CurrentRR:         returnPtr(p.CurrentRR),
		DistanceToSL:      moneyPtr(p.DistanceToSL),
		DistanceToSLPct:   returnPtr(p.DistanceToSLPct),
		DistanceToTP:      moneyPtr(p.DistanceToTP),
		DistanceToTPPct:   returnPtr(p.DistanceToTPPct),
		Warnings:          warningsJSON(p.Warnings),
	}
}

func openPositionsToJSON(positions []core.OpenPosition) []openPositionJSON {
	out := make([]openPositionJSON, 0, len(positions))
	for _, p := range positions {
		out = append(out, toOpenPositionJSON(p))
	}
	return out
}

// --- trades ---

type tradeJSON struct {
	EntryID                string           `json:"entry_id"`
	TrackerID              string           `json:"tracker_id"`
	ExternalID             *string          `json:"external_id"`
	OrderRef               *string          `json:"order_ref"`
	Symbol                 string           `json:"symbol"`
	Side                   core.Side        `json:"side"`
	Status                 core.EntryStatus `json:"status"`
	Kind                   string           `json:"kind"`
	Quantity               json.Number      `json:"quantity"`
	RemainingQuantity      json.Number      `json:"remaining_quantity"`
	EntryPrice             json.Number      `json:"entry_price"`
	EntryTime              string           `json:"entry_time"`
	EntryCommission        json.Number      `json:"entry_commission"`
	ExitCommission         json.Number      `json:"exit_commission"`
	TotalCommission        json.Number      `json:"total_commission"`
	InitialSL              *json.Number     `json:"initial_sl"`
	InitialTP              *json.Number     `json:"initial_tp"`
	CurrentSL              *json.Number     `json:"current_sl"`
	CurrentTP              *json.Number     `json:"current_tp"`
	Source                 core.Source      `json:"source"`
	Notes                  *string          `json:"notes"`
	Tags                   []string         `json:"tags"`
	Exits                  []exitJSON       `json:"exits"`
	History                []historyJSON    `json:"history"`
	RealizedPnL            json.Number      `json:"realized_pnl"`
	RealizedR              *json.Number     `json:"realized_r"`
	PlannedRR              *json.Number     `json:"planned_rr"`
	CloseTime              *string          `json:"close_time"`
	CloseDate              *string          `json:"close_date"`
	HoldingDurationSeconds *json.Number     `json:"holding_duration_seconds"`
}

type tradesListJSON struct {
	Trades []tradeJSON `json:"trades"`
}

func toTradeJSON(t services.Trade) tradeJSON {
	kind := "open"
	if t.Status == core.EntryStatusClosed {
		kind = "closed"
	}
	return tradeJSON{
		EntryID:                t.Entry.ID,
		TrackerID:              t.Entry.TrackerID,
		ExternalID:             t.Entry.ExternalID,
		OrderRef:               t.Entry.OrderRef,
		Symbol:                 t.Entry.Symbol,
		Side:                   t.Entry.Side,
		Status:                 t.Status,
		Kind:                   kind,
		Quantity:               core.MoneyJSON(t.Entry.Quantity),
		RemainingQuantity:      core.MoneyJSON(t.Entry.RemainingQuantity),
		EntryPrice:             core.MoneyJSON(t.Entry.EntryPrice),
		EntryTime:              jsonTime(t.Entry.EntryTime),
		EntryCommission:        core.MoneyJSON(t.EntryCommission),
		ExitCommission:         core.MoneyJSON(t.ExitCommission),
		TotalCommission:        core.MoneyJSON(t.TotalCommission),
		InitialSL:              moneyPtr(t.Entry.InitialSL),
		InitialTP:              moneyPtr(t.Entry.InitialTP),
		CurrentSL:              moneyPtr(t.Entry.CurrentSL),
		CurrentTP:              moneyPtr(t.Entry.CurrentTP),
		Source:                 t.Entry.Source,
		Notes:                  t.Entry.Notes,
		Tags:                   nonNilStrings(t.Entry.Tags),
		Exits:                  exitsToJSON(t.Exits),
		History:                historiesToJSON(t.History),
		RealizedPnL:            core.MoneyJSON(t.RealizedPnL),
		RealizedR:              returnPtr(t.RealizedR),
		PlannedRR:              returnPtr(t.PlannedRR),
		CloseTime:              jsonTimePtr(t.CloseTime),
		CloseDate:              dateStrPtr(t.CloseDate),
		HoldingDurationSeconds: durationSecondsPtr(t.HoldingDuration),
	}
}

func tradesToJSON(trades []services.Trade) []tradeJSON {
	out := make([]tradeJSON, 0, len(trades))
	for _, t := range trades {
		out = append(out, toTradeJSON(t))
	}
	return out
}

// --- equity series ---

type equityRowJSON struct {
	TradeDate      string      `json:"trade_date"`
	Cash           json.Number `json:"cash"`
	PositionsValue json.Number `json:"positions_value"`
	Equity         json.Number `json:"equity"`
	ExternalFlow   json.Number `json:"external_flow"`
	DailyReturn    json.Number `json:"daily_return"`
	CumulativeTWR  json.Number `json:"cumulative_twr"`
	Drawdown       json.Number `json:"drawdown"`
	Flags          []string    `json:"flags"`
}

type equitySeriesJSON struct {
	RangeReturnBasis core.RangeReturnBasis `json:"range_return_basis"`
	Rows             []equityRowJSON       `json:"rows"`
}

func equityRowJSONFrom(row core.DailyRow, point core.TWRPoint) equityRowJSON {
	return equityRowJSON{
		TradeDate:      string(row.TradeDate),
		Cash:           core.MoneyJSON(row.Cash),
		PositionsValue: core.MoneyJSON(row.PositionsValue),
		Equity:         core.MoneyJSON(row.Equity),
		ExternalFlow:   core.MoneyJSON(row.ExternalFlow),
		DailyReturn:    core.ReturnJSON(row.DailyReturn),
		CumulativeTWR:  core.ReturnJSON(point.CumulativeTWR),
		Drawdown:       core.ReturnJSON(point.Drawdown),
		Flags:          nonNilStrings(row.Flags),
	}
}

func equityRowsFromAligned(rows []core.DailyRow, points []core.TWRPoint) []equityRowJSON {
	out := make([]equityRowJSON, 0, len(rows))
	for i, row := range rows {
		point := core.TWRPoint{TradeDate: row.TradeDate, DailyReturn: row.DailyReturn}
		if i < len(points) {
			point = points[i]
		}
		out = append(out, equityRowJSONFrom(row, point))
	}
	return out
}

// combinedEquityRowsJSON filters combined rows to rng and derives cumulative
// TWR and drawdown on read from the range start (the same core.TWRSeries call
// used by the equity endpoint).
func combinedEquityRowsJSON(rows []core.DailyRow, rng core.DateRange) []equityRowJSON {
	points := core.TWRSeries(rows, rng)
	byDate := make(map[core.Date]core.DailyRow, len(rows))
	for _, row := range rows {
		byDate[row.TradeDate] = row
	}
	out := make([]equityRowJSON, 0, len(points))
	for _, point := range points {
		row, ok := byDate[point.TradeDate]
		if !ok {
			continue
		}
		out = append(out, equityRowJSONFrom(row, point))
	}
	return out
}

// --- stats ---

type statsJSON struct {
	Performance performanceJSON `json:"performance"`
	TradeStats  tradeStatsJSON  `json:"trade_stats"`
}

// --- overview ---

// Overview per-tracker row status values. Archived trackers are excluded by
// the overview query (archived=false), so rows are always "active" or "stale";
// backtest trackers report "active"/"stale" using the same stale-data
// indicator (expected_last_session is null, so stale reflects
// recompute_pending only).
const (
	overviewStatusActive = "active"
	overviewStatusStale  = "stale"
)

// overviewTrackerJSON is one per-tracker overview row. Its metrics are the
// same full-history TrackerSummary computation used by GET /trackers and
// GET /trackers/{id} (latest equity/cash, full-history TWR, open lots,
// realized PnL over all active exit allocations including partial exits, win
// rate over all closed trades); the overview's from/to range does not restrict
// this row. Status is "active" or "stale".
type overviewTrackerJSON struct {
	trackerSummaryJSON
	Status string       `json:"status"`
	Cash   *json.Number `json:"cash"`
}

// overviewJSON is the overview response. performance, trade_stats and
// equity_series (combined TWR/drawdown) are scoped to the request's range;
// trackers rows are full-history summaries identical to GET /trackers, and
// open_lots/open_positions are the pooled current open lots.
type overviewJSON struct {
	Mode          core.Mode             `json:"mode"`
	Performance   performanceJSON       `json:"performance"`
	TradeStats    tradeStatsJSON        `json:"trade_stats"`
	OpenLots      int                   `json:"open_lots"`
	OpenPositions []openPositionJSON    `json:"open_positions"`
	EquitySeries  []equityRowJSON       `json:"equity_series"`
	Trackers      []overviewTrackerJSON `json:"trackers"`
}
