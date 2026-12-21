package core

import (
	"math"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// --- test helpers ---

func assertAnalyticsDec(t *testing.T, name string, got decimal.Decimal, want string) {
	t.Helper()
	w := mustDec(t, want)
	if !got.Equal(w) {
		t.Errorf("%s = %s, want %s", name, got.String(), want)
	}
}

func assertAnalyticsDecPtr(t *testing.T, name string, got *decimal.Decimal, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %s", name, want)
		return
	}
	assertAnalyticsDec(t, name, *got, want)
}

func assertAnalyticsDecPtrNil(t *testing.T, name string, got *decimal.Decimal) {
	t.Helper()
	if got != nil {
		t.Errorf("%s = %s, want nil", name, got.String())
	}
}

func assertAnalyticsDecPtrNear(t *testing.T, name string, got *decimal.Decimal, want, tol float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want ~%v", name, want)
	}
	if diff := math.Abs(got.InexactFloat64() - want); diff > tol {
		t.Errorf("%s = %s (%v), want ~%v (diff %g > %g)", name, got.String(), got.InexactFloat64(), want, diff, tol)
	}
}

func assertAnalyticsDecNear(t *testing.T, name string, got decimal.Decimal, want, tol float64) {
	t.Helper()
	if diff := math.Abs(got.InexactFloat64() - want); diff > tol {
		t.Errorf("%s = %s (%v), want ~%v (diff %g > %g)", name, got.String(), got.InexactFloat64(), want, diff, tol)
	}
}

func assertAnalyticsRoundReturn(t *testing.T, name string, got *decimal.Decimal, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %s", name, want)
		return
	}
	rounded := got.Round(ReturnPlaces)
	assertAnalyticsDec(t, name, rounded, want)
}

func assertAnalyticsDatePtr(t *testing.T, name string, got *Date, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %s", name, want)
		return
	}
	if string(*got) != want {
		t.Errorf("%s = %s, want %s", name, string(*got), want)
	}
}

func analyticsRow(date, equity, positions, external, dailyReturn string) DailyRow {
	return DailyRow{
		TradeDate:      Date(date),
		Cash:           mustDecNoT(equity).Sub(mustDecNoT(positions)),
		PositionsValue: mustDecNoT(positions),
		Equity:         mustDecNoT(equity),
		ExternalFlow:   mustDecNoT(external),
		DailyReturn:    mustDecNoT(dailyReturn),
	}
}

// mustDecNoT parses a test decimal literal; test fixtures use only valid
// literals, so a malformed literal is a programming error.
func mustDecNoT(s string) decimal.Decimal {
	d, err := decimal.NewFromString(s)
	if err != nil {
		panic("invalid test decimal " + s + ": " + err.Error())
	}
	return d
}

// rowsFromValues builds DailyRows with zero flows and daily returns derived
// from consecutive equity values the same way BuildDailyRows does (first row 0).
func rowsFromValues(t *testing.T, dates, values []string) []DailyRow {
	t.Helper()
	if len(dates) != len(values) {
		t.Fatalf("dates/values length mismatch: %d vs %d", len(dates), len(values))
	}
	rows := make([]DailyRow, len(values))
	prev := decimal.Zero
	for i := range values {
		v := mustDec(t, values[i])
		ret := decimal.Zero
		if i > 0 && prev.IsPositive() {
			ret = v.Sub(prev).DivRound(prev, ReturnPlaces)
		}
		rows[i] = DailyRow{
			TrackerID:      "T1",
			TradeDate:      Date(dates[i]),
			Equity:         v,
			PositionsValue: decimal.Zero,
			Cash:           v,
			DailyReturn:    ret,
		}
		prev = v
	}
	return rows
}

func testClosedTrade(t *testing.T, id string, side Side, pnl string, entryTime, closeTime time.Time, sl, tp *decimal.Decimal) ClosedTrade {
	t.Helper()
	return ClosedTrade{
		EntryID:    id,
		TrackerID:  "T1",
		Symbol:     "AAPL",
		Side:       side,
		Quantity:   mustDec(t, "10"),
		EntryPrice: mustDec(t, "100"),
		EntryTime:  entryTime,
		InitialSL:  sl,
		InitialTP:  tp,
		Exits: []TradeExitAllocation{{
			Quantity:    mustDec(t, "10"),
			Price:       mustDec(t, "100"),
			ExitTime:    closeTime,
			Reason:      ExitReasonManual,
			RealizedPnL: mustDec(t, pnl),
		}},
	}
}

// --- parity vectors adapted from trading_algo_framework/tearsheet/metrics_test.go ---

// TestAnalytics_ParityTearsheetTotalReturnAndDrawdown adapts
// tearsheet.TestMetrics_TotalReturnAndEndingValue and
// tearsheet.TestMetrics_MaxDrawdown: the same equity points produce the same
// total return, starting/ending values and drawdown depth/peak/trough.
func TestAnalytics_ParityTearsheetTotalReturnAndDrawdown(t *testing.T) {
	rows := rowsFromValues(t,
		[]string{"2025-01-02", "2025-01-03", "2025-01-06"},
		[]string{"10000", "10500", "11000"},
	)
	m := ComputePerformance(PerformanceInput{Rows: rows})
	assertAnalyticsDecPtr(t, "starting value", m.StartingValue, "10000")
	assertAnalyticsDecPtr(t, "ending value", m.EndingValue, "11000")
	assertAnalyticsDecPtrNear(t, "total return", m.TotalReturn, 0.1, 1e-9)
	if m.TradingDays != 3 {
		t.Errorf("trading days = %d, want 3", m.TradingDays)
	}
	if m.RangeReturnBasis != RangeReturnBasisFullHistory {
		t.Errorf("range return basis = %q", m.RangeReturnBasis)
	}
	assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "0")
	if m.MaxDrawdownPeakDate != nil || m.MaxDrawdownTroughDate != nil {
		t.Errorf("expected nil drawdown dates with no drawdown, got %v %v", m.MaxDrawdownPeakDate, m.MaxDrawdownTroughDate)
	}

	ddRows := rowsFromValues(t,
		[]string{"2025-01-02", "2025-01-03", "2025-01-06", "2025-01-07"},
		[]string{"10000", "12000", "9000", "11000"},
	)
	m = ComputePerformance(PerformanceInput{Rows: ddRows})
	// From 12000 down to 9000 is a fall of 25%.
	assertAnalyticsDecPtrNear(t, "max drawdown", &m.MaxDrawdown, 0.25, 1e-9)
	assertAnalyticsDatePtr(t, "drawdown peak date", m.MaxDrawdownPeakDate, "2025-01-03")
	assertAnalyticsDatePtr(t, "drawdown trough date", m.MaxDrawdownTroughDate, "2025-01-06")
}

// TestAnalytics_ParityTearsheetVolatilitySharpeSortino adapts
// tearsheet.TestMetrics_SharpeAndVolatility (steady 1% a day) and checks the
// tearsheet volatility/Sharpe/Sortino formulas on a hand-computed return
// vector. Reference values for returns [0.02, -0.01, 0.03, -0.02, 0.01] were
// computed with tearsheet/metrics.go: sample stdev × √252, Sharpe mean×252/vol,
// Sortino mean×252/(downside deviation against the mean ×√252).
func TestAnalytics_ParityTearsheetVolatilitySharpeSortino(t *testing.T) {
	// Steady 1% a day: volatility is zero; tearsheet leaves Sharpe at its zero
	// default, we report null (vol == 0).
	steady := rowsFromValues(t,
		[]string{"2025-01-02", "2025-01-03", "2025-01-06", "2025-01-07"},
		[]string{"10000", "10100", "10201", "10303.01"},
	)
	m := ComputePerformance(PerformanceInput{Rows: steady})
	if m.Volatility == nil || !m.Volatility.IsZero() {
		t.Errorf("expected zero volatility from a flat series, got %v", m.Volatility)
	}
	assertAnalyticsDecPtrNil(t, "sharpe on zero volatility", m.Sharpe)
	assertAnalyticsDecPtrNil(t, "sortino on zero downside deviation", m.Sortino)

	rows := []DailyRow{
		{TradeDate: "2025-01-02", Equity: mustDec(t, "10000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-03", Equity: mustDec(t, "10200"), DailyReturn: mustDec(t, "0.02")},
		{TradeDate: "2025-01-06", Equity: mustDec(t, "10098"), DailyReturn: mustDec(t, "-0.01")},
		{TradeDate: "2025-01-07", Equity: mustDec(t, "10400.94"), DailyReturn: mustDec(t, "0.03")},
		{TradeDate: "2025-01-08", Equity: mustDec(t, "10192.9212"), DailyReturn: mustDec(t, "-0.02")},
		{TradeDate: "2025-01-09", Equity: mustDec(t, "10294.850412"), DailyReturn: mustDec(t, "0.01")},
	}
	m = ComputePerformance(PerformanceInput{Rows: rows})
	assertAnalyticsDecPtrNear(t, "volatility", m.Volatility, 0.3291808013842849, 1e-9)
	assertAnalyticsDecPtrNear(t, "sharpe", m.Sharpe, 4.593220484431881, 1e-9)
	assertAnalyticsDecPtrNear(t, "sortino", m.Sortino, 6.976354914781479, 1e-9)
	// design §7.1 CAGR: (1 + TWR)^(252/N) - 1, N = 5 returns.
	assertAnalyticsDecPtrNear(t, "cagr", m.CAGR, 3.325636719291218, 1e-6)
	assertAnalyticsDecPtrNear(t, "total return", m.TotalReturn, 0.0294850412, 1e-9)
}

// TestAnalytics_ParityTearsheetCAGREdges adapts the edge cases of
// tearsheet.TestMetrics_CAGROnATotalLoss, CAGRWithNoStartingEquity,
// CAGRWithNoTimeToCompound, CAGRWithNegativeElapsedDays and
// CAGRStaysFiniteOnAVeryShortRun. Where tearsheet reports 0 for an undefined
// CAGR we report nil (started at 0 / N == 0) and where tearsheet guards
// non-finite values we report nil; lost-everything matches −1.
func TestAnalytics_ParityTearsheetCAGREdges(t *testing.T) {
	t.Run("total loss", func(t *testing.T) {
		rows := rowsFromValues(t,
			[]string{"2025-01-02", "2025-01-03", "2025-01-06"},
			[]string{"10000", "5000", "0"},
		)
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDecPtr(t, "cagr", m.CAGR, "-1")
	})
	t.Run("negative ending equity", func(t *testing.T) {
		rows := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "10000"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "-500"), DailyReturn: mustDec(t, "-1.05")},
		}
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDecPtr(t, "cagr", m.CAGR, "-1")
	})
	t.Run("started at zero", func(t *testing.T) {
		rows := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "1000"), DailyReturn: mustDec(t, "0")},
		}
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDecPtrNil(t, "cagr", m.CAGR)
	})
	t.Run("no time to compound", func(t *testing.T) {
		rows := rowsFromValues(t, []string{"2025-01-02"}, []string{"10000"})
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDecPtrNil(t, "cagr", m.CAGR)
		assertAnalyticsDecPtrNil(t, "volatility", m.Volatility)
	})
	t.Run("finite guard", func(t *testing.T) {
		// 1e26 growth compounded over 252 days overruns float64; tearsheet
		// does not report a non-finite CAGR.
		rows := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "10000"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "1000000000000000000000000000000"), DailyReturn: mustDec(t, "100000000000000000000000000")},
		}
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDecPtrNil(t, "cagr", m.CAGR)
	})
}

// TestComputeCAGRBasePrecisionAccuracy pins the CAGR result against 60-digit
// references (Python decimal) to confirm that bounding the growth factor's
// scale before PowWithPrecision keeps ~1e-18 accuracy on small fixtures.
func TestComputeCAGRBasePrecisionAccuracy(t *testing.T) {
	cases := []struct {
		name   string
		growth string
		n      int
		want   string
	}{
		{
			name:   "parity vector",
			growth: "1.0294850412",
			n:      5,
			want:   "3.32563671929120548077580220311468409689223465401714571307637",
		},
		{
			name:   "hand fixture",
			growth: "1.0659",
			n:      3,
			want:   "211.903512024962492605070461039491463798057034640785972668367",
		},
		{
			name:   "mid-history range",
			growth: "0.95",
			n:      1,
			want:   "-0.999997565843299546122733072218280562538754849113930604660170",
		},
	}
	const tol = "0.000000000000000001" // 1e-18
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			twr := mustDec(t, tc.growth).Sub(decOne)
			got := computeCAGR(twr, decOne, decOne, tc.n)
			if got == nil {
				t.Fatalf("computeCAGR returned nil")
			}
			diff := got.Sub(mustDec(t, tc.want)).Abs()
			if diff.GreaterThan(mustDec(t, tol)) {
				t.Errorf("cagr = %s, want %s (diff %s > %s)", got, tc.want, diff, tol)
			}
		})
	}
}

// longSeriesRows builds days rows starting at 10000 with equity compounded at
// ret rounded to money precision each day and stored DailyReturn computed the
// same way BuildDailyRows does. With 250+ rows, chained TWR accumulates 12 dp
// of decimal scale per row — the shape that used to make PowWithPrecision
// take tens of seconds.
func longSeriesRows(days int, ret string) []DailyRow {
	r := mustDecNoT(ret)
	growth := decOne.Add(r)
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]DailyRow, 0, days)
	equity := mustDecNoT("10000")
	rows = append(rows, DailyRow{
		TradeDate:   Date(start.Format(DateLayout)),
		Cash:        equity,
		Equity:      equity,
		DailyReturn: decimal.Zero,
	})
	for i := 1; i < days; i++ {
		prev := equity
		equity = RoundMoney(prev.Mul(growth))
		rows = append(rows, DailyRow{
			TradeDate:   Date(start.AddDate(0, 0, i).Format(DateLayout)),
			Cash:        equity,
			Equity:      equity,
			DailyReturn: equity.Sub(prev).DivRound(prev, ReturnPlaces),
		})
	}
	return rows
}

// TestComputePerformanceLongSeriesWithinReasonableTime is the regression test
// for unbounded decimal scale in computeCAGR: 300 chained 12-dp returns must
// produce sensible metrics without the multi-minute PowWithPrecision hang.
// It deliberately does not assert a wall-clock threshold (timing is logged;
// see BenchmarkComputePerformance300Rows), the call itself is the regression.
func TestComputePerformanceLongSeriesWithinReasonableTime(t *testing.T) {
	const days = 300
	const ret = "0.001234567891"
	rows := longSeriesRows(days, ret)

	begin := time.Now()
	m := ComputePerformance(PerformanceInput{Rows: rows})
	elapsed := time.Since(begin)
	t.Logf("ComputePerformance on %d rows took %s", days, elapsed)

	if m.TotalReturn == nil || m.CAGR == nil {
		t.Fatalf("expected total return and CAGR, got %+v", m)
	}
	// 299 chained returns of (1+ret), annualised by 252/299 → (1+ret)^252 − 1.
	assertAnalyticsDecPtrNear(t, "long series cagr", m.CAGR, 0.3646789814511076, 1e-4)
	if m.Volatility == nil || !m.Volatility.IsZero() {
		t.Errorf("volatility of constant returns = %v, want 0", m.Volatility)
	}
	assertAnalyticsDecPtrNil(t, "sharpe", m.Sharpe)
	assertAnalyticsDecPtrNil(t, "sortino", m.Sortino)
	if m.TradingDays != days {
		t.Errorf("trading days = %d, want %d", m.TradingDays, days)
	}
	if len(m.MonthlyReturns) == 0 {
		t.Errorf("expected monthly returns")
	}
	// Monotonic growth → no drawdown.
	assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "0")

	// The same long series through the aggregate path exercises the combined
	// daily-return chain (also 12 dp per day) and must agree per tracker.
	ovBegin := time.Now()
	ov := ComputeAggregateOverview(AggregateInput{
		Trackers: []AggregateTrackerInput{{TrackerID: "T1", Rows: rows}},
	})
	t.Logf("ComputeAggregateOverview on %d rows took %s", days, time.Since(ovBegin))
	if ov.Performance.CAGR == nil {
		t.Fatalf("aggregate cagr is nil")
	}
	aggRounded := ov.Performance.CAGR.Round(ReturnPlaces)
	trackerRounded := m.CAGR.Round(ReturnPlaces)
	if !aggRounded.Equal(trackerRounded) {
		t.Errorf("aggregate cagr %s != tracker cagr %s", aggRounded, trackerRounded)
	}
}

func BenchmarkComputePerformance300Rows(b *testing.B) {
	rows := longSeriesRows(300, "0.001234567891")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ComputePerformance(PerformanceInput{Rows: rows})
	}
}

// TestAnalytics_ParityTearsheetExposure adapts
// tearsheet.TestRecorder_ExposureCountsTheDaysWithAPosition: 4 daily samples
// with a position open on 2 of them is an exposure of 0.5.
func TestAnalytics_ParityTearsheetExposure(t *testing.T) {
	rows := []DailyRow{
		{TradeDate: "2025-01-02", Equity: mustDec(t, "10000"), PositionsValue: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-03", Equity: mustDec(t, "10000"), PositionsValue: mustDec(t, "5000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-06", Equity: mustDec(t, "10000"), PositionsValue: mustDec(t, "5000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-07", Equity: mustDec(t, "10000"), PositionsValue: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
	}
	openDays := map[Date]int{
		"2025-01-06": 1,
		"2025-01-07": 1,
	}
	m := ComputePerformance(PerformanceInput{Rows: rows, OpenLotDays: openDays})
	assertAnalyticsRoundReturn(t, "exposure", &m.Exposure, "0.5")
	// mean of positions_value / equity over the 4 days = (0 + .5 + .5 + 0) / 4.
	assertAnalyticsDecPtr(t, "avg fraction invested", m.AvgFractionInvested, "0.25")

	// A nil open-lot map means no open lots on any day.
	m = ComputePerformance(PerformanceInput{Rows: rows})
	if !m.Exposure.IsZero() {
		t.Errorf("exposure without open-lot days = %s, want 0", m.Exposure)
	}
}

// TestAnalytics_ParityTearsheetTradeStats adapts
// tearsheet.TestMetrics_WinRateAndProfitFactor.
func TestAnalytics_ParityTearsheetTradeStats(t *testing.T) {
	base := time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC)
	var trades []ClosedTrade
	pnls := []string{"100", "50", "-30", "-20"}
	for i, pnl := range pnls {
		at := base.Add(time.Duration(i) * 24 * time.Hour)
		trades = append(trades, testClosedTrade(t, "T"+pnl, SideLong, pnl, at.Add(-time.Hour), at, nil, nil))
	}
	stats := ComputeTradeStats(trades, DateRange{})
	if stats.TotalTrades != 4 || stats.Wins != 2 || stats.Losses != 2 || stats.Scratches != 0 {
		t.Fatalf("counts = total %d wins %d losses %d scratches %d", stats.TotalTrades, stats.Wins, stats.Losses, stats.Scratches)
	}
	assertAnalyticsRoundReturn(t, "win rate", stats.WinRate, "0.5")
	assertAnalyticsDecPtr(t, "profit factor", stats.ProfitFactor, "3")
	assertAnalyticsDecPtr(t, "average win", stats.AverageWin, "75")
	assertAnalyticsDecPtr(t, "average loss", stats.AverageLoss, "-25")
	assertAnalyticsDecPtr(t, "payoff ratio", stats.PayoffRatio, "3")
	assertAnalyticsDec(t, "gross profit", stats.GrossProfit, "150")
	assertAnalyticsDec(t, "gross loss", stats.GrossLoss, "50")
	assertAnalyticsDec(t, "net realized pnl", stats.NetRealizedPnL, "100")
}

// TestAnalytics_ParityTearsheetMonthlyReturns adapts
// tearsheet.TestMonthlyReturns_CompoundsWithinAndAcrossMonths.
func TestAnalytics_ParityTearsheetMonthlyReturns(t *testing.T) {
	rows := []DailyRow{
		{TradeDate: "2025-01-01", Equity: mustDec(t, "10000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-31", Equity: mustDec(t, "11000"), DailyReturn: mustDec(t, "0.1")},
		{TradeDate: "2025-02-28", Equity: mustDec(t, "12100"), DailyReturn: mustDec(t, "0.1")},
	}
	m := ComputePerformance(PerformanceInput{Rows: rows})
	if len(m.MonthlyReturns) != 2 {
		t.Fatalf("monthly returns = %d, want 2", len(m.MonthlyReturns))
	}
	if m.MonthlyReturns[0].Month != "2025-01" || m.MonthlyReturns[1].Month != "2025-02" {
		t.Fatalf("months = %+v", m.MonthlyReturns)
	}
	assertAnalyticsDec(t, "january return", m.MonthlyReturns[0].Return, "0.1")
	assertAnalyticsDec(t, "february return", m.MonthlyReturns[1].Return, "0.1")
}

// --- performance metrics hand-computed fixtures and edge cases ---

func handPerformanceRows() []DailyRow {
	// Consolidates the dependency and external flow: d2 has r = 0.1 with a
	// 1000 deposit (equity 12000 = 10000×1.1 + 1000).
	return []DailyRow{
		{TradeDate: "2024-12-30", Cash: mustDecNoT("10000"), PositionsValue: mustDecNoT("0"), Equity: mustDecNoT("10000"), ExternalFlow: mustDecNoT("10000"), DailyReturn: mustDecNoT("0")},
		{TradeDate: "2024-12-31", Cash: mustDecNoT("6000"), PositionsValue: mustDecNoT("6000"), Equity: mustDecNoT("12000"), ExternalFlow: mustDecNoT("1000"), DailyReturn: mustDecNoT("0.1")},
		{TradeDate: "2025-01-02", Cash: mustDecNoT("5700"), PositionsValue: mustDecNoT("5700"), Equity: mustDecNoT("11400"), ExternalFlow: mustDecNoT("0"), DailyReturn: mustDecNoT("-0.05")},
		{TradeDate: "2025-01-03", Cash: mustDecNoT("5814"), PositionsValue: mustDecNoT("5814"), Equity: mustDecNoT("11628"), ExternalFlow: mustDecNoT("0"), DailyReturn: mustDecNoT("0.02")},
	}
}

// TestComputePerformanceHandComputed checks starting/ending values, deposits,
// TWR chaining, CAGR, volatility/Sharpe/Sortino, drawdown on the TWR index,
// monthly returns across a year boundary, exposure and average fraction
// invested on a hand-computed fixture.
func TestComputePerformanceHandComputed(t *testing.T) {
	rows := handPerformanceRows()
	openDays := map[Date]int{
		"2025-01-02": 1,
		"2025-01-03": 2,
	}
	m := ComputePerformance(PerformanceInput{Rows: rows, OpenLotDays: openDays})
	assertAnalyticsDecPtr(t, "starting value", m.StartingValue, "10000")
	assertAnalyticsDecPtr(t, "ending value", m.EndingValue, "11628")
	assertAnalyticsDec(t, "net deposits", m.NetDeposits, "11000")
	if m.TradingDays != 4 {
		t.Errorf("trading days = %d, want 4", m.TradingDays)
	}
	// 1.1 × 0.95 × 1.02 − 1 = 0.0659.
	assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0.0659")
	// (1.0659)^(252/3) − 1.
	assertAnalyticsDecPtrNear(t, "cagr", m.CAGR, 211.90351202496367, 1e-6)
	// Returns after the first row: [0.1, -0.05, 0.02].
	assertAnalyticsDecPtrNear(t, "volatility", m.Volatility, 1.1914696806885186, 1e-9)
	assertAnalyticsDecPtrNear(t, "sharpe", m.Sharpe, 4.9350815176447504, 1e-9)
	assertAnalyticsDecPtrNear(t, "sortino", m.Sortino, 8.739529818205265, 1e-9)
	// TWR index: 1, 1.1, 1.045, 1.0659; peak 1.1 on Dec 31, trough 1.045 on
	// Jan 2 → drawdown 1 − 1.045/1.1 = 0.05.
	assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "0.05")
	assertAnalyticsDatePtr(t, "peak date", m.MaxDrawdownPeakDate, "2024-12-31")
	assertAnalyticsDatePtr(t, "trough date", m.MaxDrawdownTroughDate, "2025-01-02")
	if len(m.MonthlyReturns) != 2 {
		t.Fatalf("monthly returns = %+v", m.MonthlyReturns)
	}
	if m.MonthlyReturns[0].Month != "2024-12" || m.MonthlyReturns[1].Month != "2025-01" {
		t.Fatalf("months = %+v", m.MonthlyReturns)
	}
	// December chains 0 and 0.1; January chains 0.95 × 1.02 − 1 = -0.031.
	assertAnalyticsDec(t, "december return", m.MonthlyReturns[0].Return, "0.1")
	assertAnalyticsDec(t, "january return", m.MonthlyReturns[1].Return, "-0.031")
	assertAnalyticsRoundReturn(t, "exposure", &m.Exposure, "0.5")
	// positions/equity = [0, .5, .5, .5] → mean 0.375.
	assertAnalyticsDecPtr(t, "avg fraction invested", m.AvgFractionInvested, "0.375")

	// TWR series helpers feed GET /equity: cumulative_twr and drawdown per row.
	cum := CumulativeTWRSeries(rows, DateRange{})
	wantCum := []string{"0", "0.1", "0.045", "0.0659"}
	if len(cum) != len(wantCum) {
		t.Fatalf("cumulative series length = %d, want %d", len(cum), len(wantCum))
	}
	for i, want := range wantCum {
		assertAnalyticsDec(t, "cumulative twr", cum[i], want)
	}
	dd := DrawdownSeries(rows, DateRange{})
	wantDD := []string{"0", "0", "-0.05", "-0.031"}
	if len(dd) != len(wantDD) {
		t.Fatalf("drawdown series length = %d, want %d", len(dd), len(wantDD))
	}
	for i, want := range wantDD {
		assertAnalyticsDec(t, "drawdown series", dd[i], want)
	}
}

func TestComputePerformanceRangeBasis(t *testing.T) {
	rows := handPerformanceRows()

	t.Run("mid-history range excludes first day return", func(t *testing.T) {
		rng := DateRange{From: "2024-12-31", To: "2025-01-02"}
		m := ComputePerformance(PerformanceInput{Rows: rows, Range: rng})
		if m.RangeReturnBasis != RangeReturnBasisExcludesFirstDay {
			t.Errorf("range return basis = %q, want %q", m.RangeReturnBasis, RangeReturnBasisExcludesFirstDay)
		}
		// Selected returns: Dec31 0.1 (excluded), Jan2 -0.05 → TWR -0.05.
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "-0.05")
		assertAnalyticsDecPtr(t, "starting value", m.StartingValue, "12000")
		assertAnalyticsDecPtr(t, "ending value", m.EndingValue, "11400")
		if m.TradingDays != 2 {
			t.Errorf("trading days = %d, want 2", m.TradingDays)
		}
		assertAnalyticsDec(t, "net deposits", m.NetDeposits, "1000")
		// N = 1 return [-0.05]: sample stdev of one value is 0, Sharpe/Sortino
		// undefined; CAGR = 0.95^252 − 1.
		if m.Volatility == nil || !m.Volatility.IsZero() {
			t.Errorf("volatility = %v, want 0", m.Volatility)
		}
		assertAnalyticsDecPtrNil(t, "sharpe", m.Sharpe)
		assertAnalyticsDecPtrNil(t, "sortino", m.Sortino)
		assertAnalyticsDecPtrNear(t, "cagr", m.CAGR, -0.9999975658432996, 1e-9)
		// Index points: Dec31 base 1, Jan2 0.95.
		assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "0.05")
		assertAnalyticsDatePtr(t, "peak date", m.MaxDrawdownPeakDate, "2024-12-31")
		assertAnalyticsDatePtr(t, "trough date", m.MaxDrawdownTroughDate, "2025-01-02")
		if len(m.MonthlyReturns) != 2 {
			t.Fatalf("monthly returns = %+v", m.MonthlyReturns)
		}
		// Dec has only the base point → 0; Jan chains −0.05.
		assertAnalyticsDec(t, "december return", m.MonthlyReturns[0].Return, "0")
		assertAnalyticsDec(t, "january return", m.MonthlyReturns[1].Return, "-0.05")
		cum := CumulativeTWRSeries(rows, rng)
		if len(cum) != 2 {
			t.Fatalf("cumulative series = %v", cum)
		}
		assertAnalyticsDec(t, "first cumulative", cum[0], "0")
		assertAnalyticsDec(t, "second cumulative", cum[1], "-0.05")
		dds := DrawdownSeries(rows, rng)
		assertAnalyticsDec(t, "first drawdown", dds[0], "0")
		assertAnalyticsDec(t, "second drawdown", dds[1], "-0.05")
	})

	t.Run("range starting at first overall row includes first day", func(t *testing.T) {
		m := ComputePerformance(PerformanceInput{Rows: rows, Range: DateRange{From: "2024-12-30"}})
		if m.RangeReturnBasis != RangeReturnBasisFullHistory {
			t.Errorf("range return basis = %q, want full_history", m.RangeReturnBasis)
		}
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0.0659")
		if m.TradingDays != 4 {
			t.Errorf("trading days = %d, want 4", m.TradingDays)
		}
	})

	t.Run("from before first row is full history", func(t *testing.T) {
		m := ComputePerformance(PerformanceInput{Rows: rows, Range: DateRange{From: "2024-01-01"}})
		if m.RangeReturnBasis != RangeReturnBasisFullHistory {
			t.Errorf("range return basis = %q", m.RangeReturnBasis)
		}
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0.0659")
	})

	t.Run("to only bounds the end inclusive", func(t *testing.T) {
		m := ComputePerformance(PerformanceInput{Rows: rows, Range: DateRange{To: "2025-01-02"}})
		if m.RangeReturnBasis != RangeReturnBasisFullHistory {
			t.Errorf("range return basis = %q", m.RangeReturnBasis)
		}
		// Returns 0, 0.1, -0.05 → 1.1 × 0.95 − 1 = 0.045.
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0.045")
		assertAnalyticsDecPtr(t, "ending value", m.EndingValue, "11400")
		if m.TradingDays != 3 {
			t.Errorf("trading days = %d, want 3", m.TradingDays)
		}
	})

	t.Run("single mid-history row", func(t *testing.T) {
		m := ComputePerformance(PerformanceInput{
			Rows:        rows,
			Range:       DateRange{From: "2025-01-02", To: "2025-01-02"},
			OpenLotDays: map[Date]int{"2025-01-02": 1},
		})
		if m.RangeReturnBasis != RangeReturnBasisExcludesFirstDay {
			t.Errorf("range return basis = %q", m.RangeReturnBasis)
		}
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0")
		assertAnalyticsDecPtrNil(t, "cagr", m.CAGR)
		assertAnalyticsDecPtrNil(t, "volatility", m.Volatility)
		assertAnalyticsDecPtrNil(t, "sharpe", m.Sharpe)
		if m.TradingDays != 1 {
			t.Errorf("trading days = %d, want 1", m.TradingDays)
		}
		assertAnalyticsRoundReturn(t, "exposure", &m.Exposure, "1")
		assertAnalyticsDecPtr(t, "avg fraction invested", m.AvgFractionInvested, "0.5")
	})

	t.Run("returns before mid-history first row are never chained", func(t *testing.T) {
		r := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "100"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "120"), DailyReturn: mustDec(t, "0.2")},
			{TradeDate: "2025-01-06", Equity: mustDec(t, "132"), DailyReturn: mustDec(t, "0.1")},
		}
		m := ComputePerformance(PerformanceInput{Rows: r, Range: DateRange{From: "2025-01-03"}})
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "0.1")
	})
}

func TestComputePerformanceEdgeCases(t *testing.T) {
	t.Run("no rows", func(t *testing.T) {
		m := ComputePerformance(PerformanceInput{})
		if m.TradingDays != 0 || !m.NetDeposits.IsZero() || !m.MaxDrawdown.IsZero() || !m.Exposure.IsZero() {
			t.Errorf("unexpected non-zero empty metrics: %+v", m)
		}
		if m.StartingValue != nil || m.EndingValue != nil || m.TotalReturn != nil ||
			m.CAGR != nil || m.Volatility != nil || m.Sharpe != nil || m.Sortino != nil ||
			m.AvgFractionInvested != nil || m.MaxDrawdownPeakDate != nil || m.MaxDrawdownTroughDate != nil {
			t.Errorf("expected all nullable fields nil for empty range")
		}
		if m.MonthlyReturns == nil || len(m.MonthlyReturns) != 0 {
			t.Errorf("monthly returns = %#v, want empty non-nil", m.MonthlyReturns)
		}
	})

	t.Run("range with no rows", func(t *testing.T) {
		rows := handPerformanceRows()
		m := ComputePerformance(PerformanceInput{Rows: rows, Range: DateRange{From: "2026-01-01"}})
		if m.TradingDays != 0 || m.StartingValue != nil || m.TotalReturn != nil {
			t.Errorf("expected empty metrics for date range with no rows, got %+v", m)
		}
	})

	t.Run("equity non-positive days skipped in avg fraction invested", func(t *testing.T) {
		rows := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "0"), PositionsValue: mustDec(t, "100"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "-100"), PositionsValue: mustDec(t, "10"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-06", Equity: mustDec(t, "100"), PositionsValue: mustDec(t, "50"), DailyReturn: mustDec(t, "0")},
		}
		openDays := map[Date]int{"2025-01-02": 1, "2025-01-03": 1, "2025-01-06": 1}
		m := ComputePerformance(PerformanceInput{Rows: rows, OpenLotDays: openDays})
		assertAnalyticsDecPtr(t, "avg fraction invested", m.AvgFractionInvested, "0.5")
		assertAnalyticsRoundReturn(t, "exposure", &m.Exposure, "1")
		assertAnalyticsDecPtrNil(t, "cagr from zero start", m.CAGR)

		allBad := []DailyRow{
			{TradeDate: "2025-01-02", Equity: mustDec(t, "-100"), PositionsValue: mustDec(t, "10"), DailyReturn: mustDec(t, "0")},
			{TradeDate: "2025-01-03", Equity: mustDec(t, "0"), PositionsValue: mustDec(t, "10"), DailyReturn: mustDec(t, "0")},
		}
		m = ComputePerformance(PerformanceInput{Rows: allBad})
		assertAnalyticsDecPtrNil(t, "avg fraction when no positive equity", m.AvgFractionInvested)
	})

	t.Run("drawdown dates cleared when there is no drawdown", func(t *testing.T) {
		rows := rowsFromValues(t,
			[]string{"2025-01-02", "2025-01-03", "2025-01-06"},
			[]string{"100", "110", "120"},
		)
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "0")
		if m.MaxDrawdownPeakDate != nil || m.MaxDrawdownTroughDate != nil {
			t.Errorf("expected nil dates, got %v %v", m.MaxDrawdownPeakDate, m.MaxDrawdownTroughDate)
		}
	})

	t.Run("total loss on TWR index is a 100 percent drawdown", func(t *testing.T) {
		rows := rowsFromValues(t,
			[]string{"2025-01-02", "2025-01-03", "2025-01-06"},
			[]string{"1000", "500", "0"},
		)
		m := ComputePerformance(PerformanceInput{Rows: rows})
		assertAnalyticsDec(t, "max drawdown", m.MaxDrawdown, "1")
		assertAnalyticsDatePtr(t, "peak date", m.MaxDrawdownPeakDate, "2025-01-02")
		assertAnalyticsDatePtr(t, "trough date", m.MaxDrawdownTroughDate, "2025-01-06")
		assertAnalyticsDecPtr(t, "total return", m.TotalReturn, "-1")
	})
}

func TestOpenLotDays(t *testing.T) {
	cal := newTestCalendar(t, "2025-01-01", "2025-01-31", nil, nil)

	entry := func(id string, at time.Time, qty string) Entry {
		return Entry{
			ID: id, TrackerID: "T1", Symbol: "AAPL", Side: SideLong,
			Quantity: mustDec(t, qty), RemainingQuantity: mustDec(t, qty),
			EntryPrice: mustDec(t, "100"), EntryTime: at,
		}
	}
	exit := func(id, entryID, qty string, at time.Time) Exit {
		return Exit{
			ID: id, EntryID: entryID, Quantity: mustDec(t, qty),
			Price: mustDec(t, "100"), ExitTime: at,
		}
	}
	rows := []DailyRow{
		{TradeDate: "2025-01-02"},
		{TradeDate: "2025-01-03"},
		{TradeDate: "2025-01-06"},
		{TradeDate: "2025-01-07"},
	}

	deletedAt := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	delEntry := entry("e4", nyTime(2025, 1, 2, 10, 0, 0), "3")
	delEntry.DeletedAt = &deletedAt
	delExit := exit("xdel", "e1", "3", nyTime(2025, 1, 3, 10, 0, 0))
	delExit.DeletedAt = &deletedAt

	entries := []Entry{
		entry("e1", nyTime(2025, 1, 2, 10, 0, 0), "10"),
		// Friday after the close: effective Monday 2025-01-06.
		entry("e2", nyTime(2025, 1, 3, 17, 0, 0), "5"),
		// Opens and partially closes on the same day, leaving 2 at the close.
		entry("e3", nyTime(2025, 1, 7, 10, 0, 0), "4"),
		delEntry,
	}
	exits := []Exit{
		exit("x1", "e1", "10", nyTime(2025, 1, 6, 10, 0, 0)),
		exit("x2", "e3", "2", nyTime(2025, 1, 7, 15, 0, 0)),
		delExit,
		exit("xunknown", "missing-entry", "1", nyTime(2025, 1, 2, 11, 0, 0)),
	}

	counts, err := OpenLotDays(rows, entries, exits, cal)
	if err != nil {
		t.Fatalf("OpenLotDays error: %v", err)
	}
	want := map[Date]int{
		"2025-01-02": 1,
		"2025-01-03": 1,
		"2025-01-06": 1,
		"2025-01-07": 2,
	}
	for date, w := range want {
		if got := counts[date]; got != w {
			t.Errorf("open lots on %s = %d, want %d", date, got, w)
		}
	}
	if len(counts) != len(want) {
		t.Errorf("counts = %v, want one entry per row date", counts)
	}

	t.Run("missing calendar answer is an error", func(t *testing.T) {
		shortCal := newTestCalendar(t, "2025-01-02", "2025-01-05", nil, nil)
		_, err := OpenLotDays(rows, []Entry{entry("e2", nyTime(2025, 1, 3, 17, 0, 0), "5")}, nil, shortCal)
		if err == nil {
			t.Fatal("expected an error for missing next trading day")
		}
	})
	t.Run("over-closing exit is an error", func(t *testing.T) {
		_, err := OpenLotDays(rows,
			[]Entry{entry("e1", nyTime(2025, 1, 2, 10, 0, 0), "5")},
			[]Exit{exit("x1", "e1", "6", nyTime(2025, 1, 6, 10, 0, 0))},
			cal,
		)
		if err == nil {
			t.Fatal("expected an error for exit exceeding remaining quantity")
		}
	})
	t.Run("no rows returns empty map", func(t *testing.T) {
		got, err := OpenLotDays(nil, entries, exits, cal)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("counts = %v, want empty", got)
		}
	})
}

// --- trade statistics ---

func TestComputeTradeStatsNoTradesAndAllWins(t *testing.T) {
	stats := ComputeTradeStats(nil, DateRange{})
	if stats.TotalTrades != 0 || stats.Wins != 0 || stats.Losses != 0 || stats.Scratches != 0 {
		t.Errorf("unexpected counts: %+v", stats)
	}
	if stats.WinRate != nil || stats.ProfitFactor != nil || stats.AverageWin != nil ||
		stats.AverageLoss != nil || stats.PayoffRatio != nil || stats.Expectancy != nil ||
		stats.ExpectancyR != nil || stats.AverageRealizedR != nil || stats.AveragePlannedRR != nil ||
		stats.AverageHoldingDuration != nil {
		t.Errorf("expected all nullable stats nil with no trades")
	}
	if !stats.NetRealizedPnL.IsZero() || !stats.GrossProfit.IsZero() || !stats.GrossLoss.IsZero() {
		t.Errorf("expected zero sums with no trades")
	}
	if stats.ExitReasons != (ExitReasonBreakdown{}) || stats.RDistribution != (RDistribution{}) {
		t.Errorf("expected zero breakdowns with no trades")
	}

	base := time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC)
	trades := []ClosedTrade{
		testClosedTrade(t, "W1", SideLong, "100", base.Add(-time.Hour), base, decPtr(t, "90"), decPtr(t, "120")),
		testClosedTrade(t, "W2", SideLong, "50", base.Add(23*time.Hour), base.Add(24*time.Hour), decPtr(t, "90"), decPtr(t, "120")),
	}
	stats = ComputeTradeStats(trades, DateRange{})
	if stats.TotalTrades != 2 || stats.Wins != 2 || stats.Losses != 0 || stats.Scratches != 0 {
		t.Fatalf("counts = %+v", stats)
	}
	assertAnalyticsRoundReturn(t, "win rate", stats.WinRate, "1")
	assertAnalyticsDecPtrNil(t, "profit factor with no losses", stats.ProfitFactor)
	assertAnalyticsDecPtrNil(t, "average loss with no losses", stats.AverageLoss)
	assertAnalyticsDecPtrNil(t, "payoff ratio with no losses", stats.PayoffRatio)
	assertAnalyticsDecPtr(t, "average win", stats.AverageWin, "75")
	assertAnalyticsDec(t, "net pnl", stats.NetRealizedPnL, "150")

	// Trades with a nil R are excluded from the R means.
	trades[0].InitialSL = nil
	stats = ComputeTradeStats(trades, DateRange{})
	if stats.ExpectancyR == nil {
		t.Fatal("expected expectancy_r from the trade with non-nil R")
	}
	// W2: pnl 50 / (|100-90| × 10) = 0.5.
	assertAnalyticsDecPtr(t, "expectancy r", stats.ExpectancyR, "0.5")
	assertAnalyticsDecPtr(t, "average realized r", stats.AverageRealizedR, "0.5")
}

func TestComputeTradeStatsHandComputed(t *testing.T) {
	base := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	pnls := []string{"100", "50", "0", "25", "-30", "-20", "0", "-10", "10"}
	sides := []Side{SideLong, SideShort, SideLong, SideShort, SideLong, SideShort, SideShort, SideLong, SideShort}
	reasons := []ExitReason{ExitReasonTP, ExitReasonManual, ExitReasonUnknown, ExitReasonTP, ExitReasonSL, ExitReasonManual, ExitReasonUnknown, ExitReasonSL, ExitReasonTP}

	var trades []ClosedTrade
	for i, pnl := range pnls {
		id := "T" + string(rune('1'+i))
		closeAt := base.Add(time.Duration(i+1) * 24 * time.Hour)
		entryAt := closeAt.Add(-time.Duration(i+1) * time.Hour) // holding = i+1 hours
		var sl, tp *decimal.Decimal
		// T1..T6 get SL 90 (risk = |100−90|×10 = 100) and TP 120; T1's TP is
		// 130 → planned R:R 3, the others 2. T7 and T8 have no SL (nil R and
		// nil planned R:R); T9 has SL 90 but no TP.
		switch i {
		case 0:
			sl, tp = decPtr(t, "90"), decPtr(t, "130")
		case 1, 2, 3, 4, 5:
			sl, tp = decPtr(t, "90"), decPtr(t, "120")
		case 6, 7:
			sl, tp = nil, nil
		case 8:
			sl, tp = decPtr(t, "90"), nil
		}

		ct := ClosedTrade{
			EntryID:    id,
			TrackerID:  "T1",
			Symbol:     "AAPL",
			Side:       sides[i],
			Quantity:   mustDec(t, "10"),
			EntryPrice: mustDec(t, "100"),
			EntryTime:  entryAt,
			InitialSL:  sl,
			InitialTP:  tp,
		}
		if i == 0 {
			// Two allocations: SL -20 and TP 120, total 100; last exit is
			// closeAt so the holding duration is 1 hour.
			ct.Exits = []TradeExitAllocation{
				{Quantity: mustDec(t, "4"), Price: mustDec(t, "98"), ExitTime: closeAt.Add(-30 * time.Minute), Reason: ExitReasonSL, RealizedPnL: mustDec(t, "-20")},
				{Quantity: mustDec(t, "6"), Price: mustDec(t, "120"), ExitTime: closeAt, Reason: ExitReasonTP, RealizedPnL: mustDec(t, "120")},
			}
		} else {
			ct.Exits = []TradeExitAllocation{{
				Quantity:    mustDec(t, "10"),
				Price:       mustDec(t, "100"),
				ExitTime:    closeAt,
				Reason:      reasons[i],
				RealizedPnL: mustDec(t, pnl),
			}}
		}
		trades = append(trades, ct)
	}

	stats := ComputeTradeStats(trades, DateRange{})
	if stats.TotalTrades != 9 || stats.Wins != 4 || stats.Losses != 3 || stats.Scratches != 2 {
		t.Fatalf("counts = total %d wins %d losses %d scratches %d", stats.TotalTrades, stats.Wins, stats.Losses, stats.Scratches)
	}
	assertAnalyticsRoundReturn(t, "win rate", stats.WinRate, "0.444444444444")
	assertAnalyticsDec(t, "gross profit", stats.GrossProfit, "185")
	assertAnalyticsDec(t, "gross loss", stats.GrossLoss, "60")
	assertAnalyticsDec(t, "net realized pnl", stats.NetRealizedPnL, "125")
	assertAnalyticsRoundReturn(t, "profit factor", stats.ProfitFactor, "3.083333333333")
	assertAnalyticsDecPtr(t, "average win", stats.AverageWin, "46.25")
	assertAnalyticsDecPtr(t, "average loss", stats.AverageLoss, "-20")
	assertAnalyticsDecPtr(t, "payoff ratio", stats.PayoffRatio, "2.3125")
	assertAnalyticsRoundReturn(t, "expectancy", stats.Expectancy, "13.888888888889")
	// R values: 1, 0.5, 0, 0.25, -0.3, -0.2, (nil), (nil), 0.1 → sum 1.35 / 7.
	assertAnalyticsRoundReturn(t, "expectancy r", stats.ExpectancyR, "0.192857142857")
	assertAnalyticsRoundReturn(t, "average realized r", stats.AverageRealizedR, "0.192857142857")
	// Planned R:R: 3, 2, 2, 2, 2, 2 → 13/6.
	assertAnalyticsRoundReturn(t, "average planned rr", stats.AveragePlannedRR, "2.166666666667")

	wantBuckets := RDistribution{Neg1To0: 2, ZeroTo1: 4, OneTo2: 1}
	if stats.RDistribution != wantBuckets {
		t.Errorf("r distribution = %+v, want %+v", stats.RDistribution, wantBuckets)
	}
	if stats.MaxConsecutiveWins != 2 || stats.MaxConsecutiveLosses != 2 {
		t.Errorf("streaks = wins %d losses %d, want 2 and 2", stats.MaxConsecutiveWins, stats.MaxConsecutiveLosses)
	}
	if stats.AverageHoldingDuration == nil || *stats.AverageHoldingDuration != 5*time.Hour {
		t.Errorf("average holding duration = %v, want 5h", stats.AverageHoldingDuration)
	}

	if stats.Long.Count != 4 {
		t.Errorf("long count = %d, want 4", stats.Long.Count)
	}
	assertAnalyticsRoundReturn(t, "long win rate", stats.Long.WinRate, "0.25")
	assertAnalyticsDec(t, "long net pnl", stats.Long.NetPnL, "60")
	if stats.Short.Count != 5 {
		t.Errorf("short count = %d, want 5", stats.Short.Count)
	}
	assertAnalyticsRoundReturn(t, "short win rate", stats.Short.WinRate, "0.6")
	assertAnalyticsDec(t, "short net pnl", stats.Short.NetPnL, "65")

	er := stats.ExitReasons
	if er.SL.Count != 3 || er.TP.Count != 3 || er.MANUAL.Count != 2 || er.UNKNOWN.Count != 2 {
		t.Errorf("exit reason counts = %+v", er)
	}
	assertAnalyticsDec(t, "SL net pnl", er.SL.NetPnL, "-60")
	assertAnalyticsDec(t, "TP net pnl", er.TP.NetPnL, "155")
	assertAnalyticsDec(t, "MANUAL net pnl", er.MANUAL.NetPnL, "30")
	assertAnalyticsDec(t, "UNKNOWN net pnl", er.UNKNOWN.NetPnL, "0")

	// Range filter on close dates: Jan 5, 6, 7 → T4 (+25, Jan 5),
	// T5 (-30, Jan 6), T6 (-20, Jan 7).
	filtered := ComputeTradeStats(trades, DateRange{From: "2025-01-05", To: "2025-01-07"})
	if filtered.TotalTrades != 3 || filtered.Wins != 1 || filtered.Losses != 2 || filtered.Scratches != 0 {
		t.Fatalf("filtered counts = %+v", filtered)
	}
	assertAnalyticsDec(t, "filtered net pnl", filtered.NetRealizedPnL, "-25")
	assertAnalyticsDecPtr(t, "filtered profit factor", filtered.ProfitFactor, "0.5")
	assertAnalyticsDecPtr(t, "filtered average win", filtered.AverageWin, "25")
	assertAnalyticsDecPtr(t, "filtered average loss", filtered.AverageLoss, "-25")
	assertAnalyticsDecPtr(t, "filtered payoff ratio", filtered.PayoffRatio, "1")
	assertAnalyticsRoundReturn(t, "filtered win rate", filtered.WinRate, "0.333333333333")
	assertAnalyticsRoundReturn(t, "filtered expectancy", filtered.Expectancy, "-8.333333333333")
	// R mean over T4 (0.25), T5 (-0.3) and T6 (-0.2) → -0.25 / 3.
	assertAnalyticsRoundReturn(t, "filtered expectancy r", filtered.ExpectancyR, "-0.083333333333")
	if filtered.ExitReasons.TP.Count != 1 || filtered.ExitReasons.SL.Count != 1 || filtered.ExitReasons.MANUAL.Count != 1 {
		t.Errorf("filtered exit reasons = %+v", filtered.ExitReasons)
	}
	assertAnalyticsDec(t, "filtered TP net pnl", filtered.ExitReasons.TP.NetPnL, "25")
	assertAnalyticsDec(t, "filtered SL net pnl", filtered.ExitReasons.SL.NetPnL, "-30")
	assertAnalyticsDec(t, "filtered MANUAL net pnl", filtered.ExitReasons.MANUAL.NetPnL, "-20")
}

func TestComputeTradeStatsRBucketBoundaries(t *testing.T) {
	base := time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC)
	// Risk = |100 − 90| × 10 = 100, so each R is pnl/100.
	pnls := []string{"-250", "-200", "-150", "-100", "0", "100", "200", "300", "350"}
	var trades []ClosedTrade
	for i, pnl := range pnls {
		at := base.Add(time.Duration(i) * 24 * time.Hour)
		trades = append(trades, testClosedTrade(t, "B"+pnl, SideLong, pnl, at.Add(-time.Hour), at, decPtr(t, "90"), nil))
	}
	stats := ComputeTradeStats(trades, DateRange{})
	want := RDistribution{
		BelowNeg2:  1, // -2.5
		Neg2ToNeg1: 2, // -2, -1.5
		Neg1To0:    1, // -1
		ZeroTo1:    1, // 0
		OneTo2:     1, // 1
		TwoTo3:     1, // 2
		ThreeAndUp: 2, // 3, 3.5
	}
	if stats.RDistribution != want {
		t.Errorf("r distribution = %+v, want %+v", stats.RDistribution, want)
	}
}

func TestClosedTradeHelpers(t *testing.T) {
	entry := Entry{
		ID:                "E1",
		TrackerID:         "T1",
		Symbol:            "AAPL",
		Side:              SideLong,
		Quantity:          mustDec(t, "10"),
		RemainingQuantity: decimal.Zero,
		EntryPrice:        mustDec(t, "100"),
		EntryTime:         time.Date(2025, 1, 2, 14, 30, 0, 0, time.UTC),
		Commission:        mustDec(t, "1"),
		InitialSL:         decPtr(t, "95"),
		InitialTP:         decPtr(t, "115"),
		Source:            SourceManual,
		Notes:             strPtr("note"),
		Tags:              []string{"a", "b"},
	}
	deletedAt := time.Date(2025, 1, 3, 0, 0, 0, 0, time.UTC)
	exits := []Exit{
		{
			ID: "X2", EntryID: "E1", Quantity: mustDec(t, "4"), Price: mustDec(t, "110"),
			ExitTime: time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC),
			Reason:   ExitReasonTP, ReasonSource: ReasonSourceInferred,
			RealizedPnL: mustDec(t, "20"), RealizedR: decPtr(t, "0.4"),
		},
		{
			ID: "X1", EntryID: "E1", Quantity: mustDec(t, "6"), Price: mustDec(t, "105"),
			ExitTime: time.Date(2025, 1, 2, 16, 0, 0, 0, time.UTC),
			Reason:   ExitReasonManual, ReasonSource: ReasonSourceExplicit,
			RealizedPnL: mustDec(t, "18"), RealizedR: decPtr(t, "0.36"),
		},
		{
			ID: "XDEL", EntryID: "E1", Quantity: mustDec(t, "1"), Price: mustDec(t, "100"),
			ExitTime:    time.Date(2025, 1, 4, 15, 0, 0, 0, time.UTC),
			RealizedPnL: mustDec(t, "999"), DeletedAt: &deletedAt,
		},
		{
			ID: "XOTHER", EntryID: "E2", Quantity: mustDec(t, "1"), Price: mustDec(t, "100"),
			ExitTime:    time.Date(2025, 1, 4, 15, 0, 0, 0, time.UTC),
			RealizedPnL: mustDec(t, "888"),
		},
	}
	ct := BuildClosedTrade(entry, exits)
	if ct.EntryID != "E1" || ct.Symbol != "AAPL" || ct.Side != SideLong || ct.Quantity.String() != "10" {
		t.Fatalf("entry fields not copied: %+v", ct)
	}
	if ct.Notes == nil || *ct.Notes != "note" || len(ct.Tags) != 2 {
		t.Errorf("notes/tags not copied: %+v", ct)
	}
	if len(ct.Exits) != 2 {
		t.Fatalf("exits = %d, want 2 active allocations", len(ct.Exits))
	}
	if ct.Exits[0].Price.String() != "105" || ct.Exits[1].Price.String() != "110" {
		t.Errorf("exits not in canonical order: %+v", ct.Exits)
	}
	assertAnalyticsDec(t, "total realized pnl", ct.TotalRealizedPnL(), "38")
	// Trade R = 38 / (|100 − 95| × 10) = 0.76.
	assertAnalyticsDecPtr(t, "trade r", ct.TradeR(), "0.76")
	// Planned R:R = |115 − 100| / |100 − 95| = 3.
	assertAnalyticsDecPtr(t, "planned rr", ct.PlannedRR(), "3")
	if got := ct.CloseTime(); !got.Equal(time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("close time = %v", got)
	}
	// 2025-01-03 15:00 UTC is 10:00 in New York → same date.
	if got := ct.CloseDate(); got != "2025-01-03" {
		t.Errorf("close date = %s, want 2025-01-03", got)
	}
	if got := ct.HoldingDuration(); got != 24*time.Hour+30*time.Minute {
		t.Errorf("holding duration = %v, want 24h30m", got)
	}

	// Exit at 02:00 UTC on Jan 3 is still Jan 2 in New York.
	late := ct
	late.Exits = []TradeExitAllocation{{
		Quantity: mustDec(t, "10"), Price: mustDec(t, "100"),
		ExitTime: time.Date(2025, 1, 3, 2, 0, 0, 0, time.UTC), Reason: ExitReasonManual,
	}}
	if got := late.CloseDate(); got != "2025-01-02" {
		t.Errorf("new york close date = %s, want 2025-01-02", got)
	}
	// An explicit ExitDate wins over the timestamp.
	late.Exits[0].ExitDate = "2025-01-05"
	if got := late.CloseDate(); got != "2025-01-05" {
		t.Errorf("explicit close date = %s, want 2025-01-05", got)
	}

	// No exits: close date/time/duration are zero and ComputeTradeStats skips it.
	noExits := ct
	noExits.Exits = nil
	if noExits.CloseDate() != "" || !noExits.CloseTime().IsZero() || noExits.HoldingDuration() != 0 {
		t.Errorf("expected zero close fields for trade without exits")
	}
	stats := ComputeTradeStats([]ClosedTrade{noExits}, DateRange{})
	if stats.TotalTrades != 0 {
		t.Errorf("trade without exits was counted: %+v", stats)
	}

	// TradeR nil cases.
	noSL := ct
	noSL.InitialSL = nil
	assertAnalyticsDecPtrNil(t, "trade r without initial sl", noSL.TradeR())
	zeroRisk := ct
	zeroRisk.InitialSL = decPtr(t, "100")
	assertAnalyticsDecPtrNil(t, "trade r with zero risk", zeroRisk.TradeR())
}

func TestComputeTradeStatsCloseDateFilterUsesNewYorkDate(t *testing.T) {
	// Exit at 2025-01-03 02:00 UTC is Jan 2 NY; 15:00 UTC is Jan 3 NY.
	jan2 := time.Date(2025, 1, 3, 2, 0, 0, 0, time.UTC)
	jan3 := time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC)
	trades := []ClosedTrade{
		testClosedTrade(t, "A", SideLong, "10", jan2.Add(-time.Hour), jan2, nil, nil),
		testClosedTrade(t, "B", SideLong, "20", jan3.Add(-time.Hour), jan3, nil, nil),
	}
	stats := ComputeTradeStats(trades, DateRange{From: "2025-01-03"})
	if stats.TotalTrades != 1 {
		t.Fatalf("total trades = %d, want 1", stats.TotalTrades)
	}
	assertAnalyticsDec(t, "net pnl", stats.NetRealizedPnL, "20")
}

// --- open positions ---

func TestComputeOpenPositionsLongShortAndDistances(t *testing.T) {
	asOf := time.Date(2025, 1, 7, 21, 0, 0, 0, time.UTC)
	lots := []OpenLot{
		{
			EntryID: "L1", TrackerID: "T1", Symbol: "AAPL", Side: SideLong,
			Quantity: mustDec(t, "10"), RemainingQuantity: mustDec(t, "6"),
			EntryPrice: mustDec(t, "100"), EntryTime: time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC),
			InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "120"),
			CurrentSL: decPtr(t, "97"), CurrentTP: decPtr(t, "115"),
		},
		{
			EntryID: "S1", TrackerID: "T1", Symbol: "MSFT", Side: SideShort,
			Quantity: mustDec(t, "5"), RemainingQuantity: mustDec(t, "4"),
			EntryPrice: mustDec(t, "100"), EntryTime: time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC),
			InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "80"),
			CurrentSL: decPtr(t, "104"), CurrentTP: decPtr(t, "85"),
		},
	}
	marks := map[string]Mark{
		"AAPL": {Price: mustDec(t, "110"), Date: "2025-01-07", AsOf: &asOf},
		"MSFT": {Price: mustDec(t, "90"), Date: "2025-01-07"},
	}
	positions := ComputeOpenPositions(lots, marks)
	if len(positions) != 2 {
		t.Fatalf("positions = %d, want 2", len(positions))
	}

	long := positions[0]
	if long.EntryID != "L1" || long.Symbol != "AAPL" || long.Side != SideLong {
		t.Fatalf("unexpected first position: %+v", long)
	}
	assertAnalyticsDecPtr(t, "long mark", long.Mark, "110")
	assertAnalyticsDatePtr(t, "long mark date", long.MarkDate, "2025-01-07")
	if long.MarkAsOf == nil || !long.MarkAsOf.Equal(asOf) {
		t.Errorf("long mark as-of = %v, want %v", long.MarkAsOf, asOf)
	}
	// (110 − 100) × 6 = 60; R = 10 / |100 − 95| = 2; planned R:R 20/5 = 4;
	// current R:R |115 − 110| / |110 − 97| = 5/13.
	assertAnalyticsDecPtr(t, "long unrealized pnl", long.UnrealizedPnL, "60")
	assertAnalyticsDecPtr(t, "long unrealized r", long.UnrealizedR, "2")
	assertAnalyticsDecPtr(t, "long planned rr", long.PlannedRR, "4")
	assertAnalyticsRoundReturn(t, "long current rr", long.CurrentRR, "0.384615384615")
	assertAnalyticsDecPtr(t, "long distance to sl", long.DistanceToSL, "13")
	assertAnalyticsDecPtr(t, "long distance to tp", long.DistanceToTP, "5")
	assertAnalyticsDecPtrNear(t, "long distance to sl pct", long.DistanceToSLPct, 11.818181818181818, 1e-9)
	assertAnalyticsDecPtrNear(t, "long distance to tp pct", long.DistanceToTPPct, 4.545454545454546, 1e-9)
	if len(long.Warnings) != 0 {
		t.Errorf("long warnings = %v, want none", long.Warnings)
	}

	short := positions[1]
	if short.EntryID != "S1" || short.Symbol != "MSFT" || short.Side != SideShort {
		t.Fatalf("unexpected second position: %+v", short)
	}
	// Short: −(90 − 100) × 4 = 40; R = −(90 − 100) / |100 − 105| = 2;
	// planned 20/5 = 4; current R:R |85 − 90| / |90 − 104| = 5/14.
	assertAnalyticsDecPtr(t, "short unrealized pnl", short.UnrealizedPnL, "40")
	assertAnalyticsDecPtr(t, "short unrealized r", short.UnrealizedR, "2")
	assertAnalyticsDecPtr(t, "short planned rr", short.PlannedRR, "4")
	assertAnalyticsRoundReturn(t, "short current rr", short.CurrentRR, "0.357142857143")
	assertAnalyticsDecPtr(t, "short distance to sl", short.DistanceToSL, "14")
	assertAnalyticsDecPtr(t, "short distance to tp", short.DistanceToTP, "5")
	assertAnalyticsDecPtrNear(t, "short distance to sl pct", short.DistanceToSLPct, 15.555555555555555, 1e-9)
	assertAnalyticsDecPtrNear(t, "short distance to tp pct", short.DistanceToTPPct, 5.555555555555555, 1e-9)
	if len(short.Warnings) != 0 {
		t.Errorf("short warnings = %v, want none", short.Warnings)
	}
	if short.MarkAsOf != nil {
		t.Errorf("short mark as-of = %v, want nil", short.MarkAsOf)
	}
}

func TestComputeOpenPositionsWarningsAndMissingMark(t *testing.T) {
	// Long with mis-oriented current levels relative to the entry price.
	misLong := OpenLot{
		EntryID: "L1", Symbol: "AAPL", Side: SideLong,
		Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
		EntryPrice: mustDec(t, "100"),
		CurrentSL:  decPtr(t, "100"), // equal to entry counts as mis-oriented
		CurrentTP:  decPtr(t, "95"),
	}
	// Short with mis-oriented current levels.
	misShort := OpenLot{
		EntryID: "S1", Symbol: "MSFT", Side: SideShort,
		Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
		EntryPrice: mustDec(t, "100"),
		CurrentSL:  decPtr(t, "99"),
		CurrentTP:  decPtr(t, "101"),
		InitialSL:  decPtr(t, "100"), // equal → zero risk → unrealized R nil
	}
	marks := map[string]Mark{
		"AAPL": {Price: mustDec(t, "105")},
		"MSFT": {Price: mustDec(t, "95")},
	}
	positions := ComputeOpenPositions([]OpenLot{misLong, misShort}, marks)
	if len(positions) != 2 {
		t.Fatalf("positions = %d, want 2", len(positions))
	}
	wantLong := []WarningCode{WarnSLAboveEntry, WarnTPBelowEntry}
	if len(positions[0].Warnings) != 2 || positions[0].Warnings[0] != wantLong[0] || positions[0].Warnings[1] != wantLong[1] {
		t.Errorf("long warnings = %v, want %v", positions[0].Warnings, wantLong)
	}
	wantShort := []WarningCode{WarnSLBelowEntry, WarnTPAboveEntry}
	if len(positions[1].Warnings) != 2 || positions[1].Warnings[0] != wantShort[0] || positions[1].Warnings[1] != wantShort[1] {
		t.Errorf("short warnings = %v, want %v", positions[1].Warnings, wantShort)
	}
	assertAnalyticsDecPtrNil(t, "unrealized r with zero risk", positions[1].UnrealizedR)
	// Current SL equals mark → current R:R denominator zero → nil.
	misShortMark := OpenLot{
		EntryID: "S2", Symbol: "MSFT", Side: SideShort,
		Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
		EntryPrice: mustDec(t, "100"),
		CurrentSL:  decPtr(t, "95"),
		CurrentTP:  decPtr(t, "80"),
	}
	pos := ComputeOpenPositions([]OpenLot{misShortMark}, marks)
	if len(pos) != 1 {
		t.Fatalf("positions = %d", len(pos))
	}
	assertAnalyticsDecPtrNil(t, "current rr with zero denominator", pos[0].CurrentRR)

	// Missing levels: mark-derived PnL still computed, level-derived fields nil.
	noLevels := OpenLot{
		EntryID: "N1", Symbol: "nvda", Side: SideLong,
		Quantity: mustDec(t, "2"), RemainingQuantity: mustDec(t, "2"),
		EntryPrice: mustDec(t, "10"),
	}
	lowerMarks := map[string]Mark{"NVDA": {Price: mustDec(t, "12"), Date: "2025-01-07"}}
	pos = ComputeOpenPositions([]OpenLot{noLevels}, lowerMarks)
	if len(pos) != 1 {
		t.Fatalf("positions = %d", len(pos))
	}
	if pos[0].Mark == nil || !pos[0].Mark.Equal(mustDec(t, "12")) {
		t.Errorf("mark = %v, want 12 (normalized symbol lookup)", pos[0].Mark)
	}
	assertAnalyticsDecPtr(t, "unrealized pnl without levels", pos[0].UnrealizedPnL, "4")
	assertAnalyticsDecPtrNil(t, "unrealized r without levels", pos[0].UnrealizedR)
	assertAnalyticsDecPtrNil(t, "planned rr without levels", pos[0].PlannedRR)
	assertAnalyticsDecPtrNil(t, "current rr without levels", pos[0].CurrentRR)
	assertAnalyticsDecPtrNil(t, "distance to sl without levels", pos[0].DistanceToSL)
	assertAnalyticsDecPtrNil(t, "distance to sl pct without levels", pos[0].DistanceToSLPct)
	assertAnalyticsDecPtrNil(t, "distance to tp without levels", pos[0].DistanceToTP)
	assertAnalyticsDecPtrNil(t, "distance to tp pct without levels", pos[0].DistanceToTPPct)
	if len(pos[0].Warnings) != 2 || pos[0].Warnings[0] != WarnMissingSL || pos[0].Warnings[1] != WarnMissingTP {
		t.Errorf("warnings = %v, want [MISSING_SL MISSING_TP]", pos[0].Warnings)
	}

	// Missing mark: included with nil mark-derived fields and MISSING_MARK.
	pos = ComputeOpenPositions([]OpenLot{noLevels}, nil)
	if len(pos) != 1 {
		t.Fatalf("position without mark should still be returned")
	}
	if pos[0].Mark != nil || pos[0].MarkDate != nil || pos[0].MarkAsOf != nil ||
		pos[0].UnrealizedPnL != nil || pos[0].UnrealizedR != nil ||
		pos[0].DistanceToSL != nil || pos[0].DistanceToTP != nil || pos[0].CurrentRR != nil {
		t.Errorf("expected nil mark-derived fields without a mark: %+v", pos[0])
	}
	if len(pos[0].Warnings) != 3 || pos[0].Warnings[2] != WarnMissingMark {
		t.Errorf("warnings without mark = %v, want MISSING_MARK appended", pos[0].Warnings)
	}
}

func TestComputeOpenPositionsSkipsClosedAndSorts(t *testing.T) {
	lots := []OpenLot{
		{EntryID: "B", Symbol: "MSFT", Side: SideLong, Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "0"), EntryPrice: mustDec(t, "10")},
		{EntryID: "A2", Symbol: "AAPL", Side: SideLong, Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"), EntryPrice: mustDec(t, "10"), EntryTime: time.Date(2025, 1, 3, 0, 0, 0, 0, time.UTC)},
		{EntryID: "A1", Symbol: "AAPL", Side: SideLong, Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"), EntryPrice: mustDec(t, "10"), EntryTime: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)},
	}
	pos := ComputeOpenPositions(lots, nil)
	if len(pos) != 2 {
		t.Fatalf("positions = %d, want 2 (closed lot skipped)", len(pos))
	}
	if pos[0].EntryID != "A1" || pos[1].EntryID != "A2" {
		t.Errorf("order = %s, %s; want A1, A2", pos[0].EntryID, pos[1].EntryID)
	}
}

func TestBuildOpenLot(t *testing.T) {
	entry := Entry{
		ID: "E1", TrackerID: "T1", Symbol: "AAPL", Side: SideShort,
		Quantity: mustDec(t, "10"), RemainingQuantity: mustDec(t, "4"),
		EntryPrice: mustDec(t, "100"), EntryTime: time.Date(2025, 1, 2, 15, 0, 0, 0, time.UTC),
		Commission: mustDec(t, "1"),
		InitialSL:  decPtr(t, "105"), InitialTP: decPtr(t, "80"),
		CurrentSL: decPtr(t, "104"), CurrentTP: decPtr(t, "85"),
		Source: SourceLive, Notes: strPtr("n"), Tags: []string{"x"},
	}
	lot := BuildOpenLot(entry)
	if lot.EntryID != "E1" || lot.RemainingQuantity.String() != "4" || lot.Side != SideShort {
		t.Fatalf("lot = %+v", lot)
	}
	if lot.PlannedRR() == nil || !lot.PlannedRR().Equal(mustDec(t, "4")) {
		t.Errorf("planned rr = %v, want 4", lot.PlannedRR())
	}
	if lot.Notes == nil || *lot.Notes != "n" || len(lot.Tags) != 1 {
		t.Errorf("notes/tags not copied")
	}
	// Mutating the entry's pointers must not change the lot copy.
	*lot.InitialSL = mustDec(t, "999")
	if entry.InitialSL.Equal(mustDec(t, "999")) {
		t.Errorf("lot aliases entry initial SL")
	}
}

// --- aggregate overview ---

func TestAggregateOverviewCombinesTrackers(t *testing.T) {
	rowsA := []DailyRow{
		{TradeDate: "2025-01-02", Cash: mustDec(t, "10000"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "10000"), ExternalFlow: mustDec(t, "10000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-03", Cash: mustDec(t, "10000"), PositionsValue: mustDec(t, "500"), Equity: mustDec(t, "10500"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.05")},
		{TradeDate: "2025-01-06", Cash: mustDec(t, "9000"), PositionsValue: mustDec(t, "1000"), Equity: mustDec(t, "10000"), ExternalFlow: mustDec(t, "-500"), DailyReturn: mustDec(t, "0")},
	}
	rowsB := []DailyRow{
		{TradeDate: "2025-01-03", Cash: mustDec(t, "5000"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "5000"), ExternalFlow: mustDec(t, "5000"), DailyReturn: mustDec(t, "0")},
		{TradeDate: "2025-01-06", Cash: mustDec(t, "5000"), PositionsValue: mustDec(t, "250"), Equity: mustDec(t, "5250"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0.05")},
		{TradeDate: "2025-01-07", Cash: mustDec(t, "5000"), PositionsValue: mustDec(t, "250"), Equity: mustDec(t, "5250"), ExternalFlow: mustDec(t, "0"), DailyReturn: mustDec(t, "0")},
	}

	atA := time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC)
	tradeA := testClosedTrade(t, "A1", SideLong, "100", atA.Add(-time.Hour), atA, nil, nil)
	atB := time.Date(2025, 1, 4, 15, 0, 0, 0, time.UTC)
	tradeB := testClosedTrade(t, "B1", SideShort, "-40", atB.Add(-time.Hour), atB, nil, nil)

	lotA := OpenLot{
		EntryID: "LA", TrackerID: "A", Symbol: "AAPL", Side: SideLong,
		Quantity: mustDec(t, "10"), RemainingQuantity: mustDec(t, "10"),
		EntryPrice: mustDec(t, "100"), EntryTime: time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC),
		InitialSL: decPtr(t, "90"), CurrentSL: decPtr(t, "95"), CurrentTP: decPtr(t, "120"),
	}
	lotB := OpenLot{
		EntryID: "LB", TrackerID: "B", Symbol: "MSFT", Side: SideShort,
		Quantity: mustDec(t, "2"), RemainingQuantity: mustDec(t, "2"),
		EntryPrice: mustDec(t, "200"), EntryTime: time.Date(2025, 1, 3, 15, 0, 0, 0, time.UTC),
	}
	marks := map[string]Mark{
		"AAPL": {Price: mustDec(t, "110"), Date: "2025-01-07"},
		"MSFT": {Price: mustDec(t, "190"), Date: "2025-01-07"},
	}
	in := AggregateInput{
		Trackers: []AggregateTrackerInput{
			{
				TrackerID: "A",
				Rows:      rowsA,
				Trades:    []ClosedTrade{tradeA},
				OpenLots:  []OpenLot{lotA},
				OpenLotDays: map[Date]int{
					"2025-01-03": 1,
					"2025-01-06": 1,
				},
			},
			{
				TrackerID: "B",
				Rows:      rowsB,
				Trades:    []ClosedTrade{tradeB},
				OpenLots:  []OpenLot{lotB},
				OpenLotDays: map[Date]int{
					"2025-01-06": 1,
					"2025-01-07": 1,
				},
			},
		},
		Marks: marks,
	}
	ov := ComputeAggregateOverview(in)

	// Combined rows: union of dates, absent tracker contributes 0.
	if len(ov.CombinedRows) != 4 {
		t.Fatalf("combined rows = %d, want 4", len(ov.CombinedRows))
	}
	wantDates := []Date{"2025-01-02", "2025-01-03", "2025-01-06", "2025-01-07"}
	want := []struct {
		cash, pos, eq, flow, ret string
	}{
		{"10000", "0", "10000", "10000", "0"},
		{"15000", "500", "15500", "5000", "0.05"},
		{"14000", "1250", "15250", "-500", "0.016129032258"},
		{"5000", "250", "5250", "0", "-0.655737704918"},
	}
	for i, row := range ov.CombinedRows {
		if row.TradeDate != wantDates[i] {
			t.Errorf("combined date[%d] = %s, want %s", i, row.TradeDate, wantDates[i])
		}
		assertAnalyticsDec(t, "combined cash", row.Cash, want[i].cash)
		assertAnalyticsDec(t, "combined positions", row.PositionsValue, want[i].pos)
		assertAnalyticsDec(t, "combined equity", row.Equity, want[i].eq)
		assertAnalyticsDec(t, "combined external flow", row.ExternalFlow, want[i].flow)
		assertAnalyticsDec(t, "combined daily return", row.DailyReturn, want[i].ret)
		if row.TrackerID != "" || row.Flags != nil {
			t.Errorf("combined row has tracker id/flags: %+v", row)
		}
	}

	// Combined TWR equals chaining the combined rows' returns and the manual
	// formula on the summed columns.
	returns := make([]decimal.Decimal, len(ov.CombinedRows))
	for i, row := range ov.CombinedRows {
		returns[i] = row.DailyReturn
	}
	manualTWR := ChainReturns(returns)
	if ov.Performance.TotalReturn == nil || !ov.Performance.TotalReturn.Equal(manualTWR) {
		t.Errorf("combined twr = %v, want %s (chain of combined daily returns)", ov.Performance.TotalReturn, manualTWR)
	}
	assertAnalyticsDecPtrNear(t, "combined twr value", ov.Performance.TotalReturn, -0.6326943416181798, 1e-9)
	assertAnalyticsDecPtr(t, "combined starting", ov.Performance.StartingValue, "10000")
	assertAnalyticsDecPtr(t, "combined ending", ov.Performance.EndingValue, "5250")
	assertAnalyticsDec(t, "combined net deposits", ov.Performance.NetDeposits, "14500")
	if ov.Performance.TradingDays != 4 {
		t.Errorf("combined trading days = %d, want 4", ov.Performance.TradingDays)
	}
	// Open on Jan 3 (A), Jan 6 (A+B), Jan 7 (B) → 3 of 4 days.
	assertAnalyticsRoundReturn(t, "combined exposure", &ov.Performance.Exposure, "0.75")
	assertAnalyticsDecPtrNear(t, "combined avg fraction invested", ov.Performance.AvgFractionInvested, 0.04046108131248269, 1e-9)

	// Pooled trade stats.
	if ov.TradeStats.TotalTrades != 2 || ov.TradeStats.Wins != 1 || ov.TradeStats.Losses != 1 {
		t.Fatalf("pooled trade counts = %+v", ov.TradeStats)
	}
	assertAnalyticsDec(t, "pooled net pnl", ov.TradeStats.NetRealizedPnL, "60")
	assertAnalyticsDecPtr(t, "pooled profit factor", ov.TradeStats.ProfitFactor, "2.5")
	assertAnalyticsDecPtr(t, "pooled average win", ov.TradeStats.AverageWin, "100")
	assertAnalyticsDecPtr(t, "pooled average loss", ov.TradeStats.AverageLoss, "-40")
	assertAnalyticsDecPtr(t, "pooled payoff", ov.TradeStats.PayoffRatio, "2.5")
	assertAnalyticsRoundReturn(t, "pooled win rate", ov.TradeStats.WinRate, "0.5")

	// Pooled open positions marked with the shared marks.
	if ov.OpenLotCount != 2 || len(ov.OpenPositions) != 2 {
		t.Fatalf("combined open lots = %d (%d positions), want 2", ov.OpenLotCount, len(ov.OpenPositions))
	}
	if ov.OpenPositions[0].Symbol != "AAPL" || ov.OpenPositions[1].Symbol != "MSFT" {
		t.Errorf("open positions order = %s, %s", ov.OpenPositions[0].Symbol, ov.OpenPositions[1].Symbol)
	}
	assertAnalyticsDecPtr(t, "AAPL unrealized", ov.OpenPositions[0].UnrealizedPnL, "100")
	assertAnalyticsDecPtr(t, "MSFT unrealized", ov.OpenPositions[1].UnrealizedPnL, "20")

	// Per-tracker summaries reuse per-tracker computation and latest cash.
	if len(ov.Trackers) != 2 {
		t.Fatalf("tracker summaries = %d, want 2", len(ov.Trackers))
	}
	sumA, sumB := ov.Trackers[0], ov.Trackers[1]
	if sumA.TrackerID != "A" || sumB.TrackerID != "B" {
		t.Fatalf("tracker ids = %q, %q", sumA.TrackerID, sumB.TrackerID)
	}
	assertAnalyticsDecPtr(t, "A total return", sumA.Performance.TotalReturn, "0.05")
	assertAnalyticsDecPtr(t, "B total return", sumB.Performance.TotalReturn, "0.05")
	assertAnalyticsRoundReturn(t, "A exposure", &sumA.Performance.Exposure, "0.666666666667")
	assertAnalyticsRoundReturn(t, "B exposure", &sumB.Performance.Exposure, "0.666666666667")
	assertAnalyticsDecPtr(t, "A latest cash", sumA.LatestCash, "9000")
	assertAnalyticsDatePtr(t, "A latest date", sumA.LatestDate, "2025-01-06")
	assertAnalyticsDecPtr(t, "B latest cash", sumB.LatestCash, "5000")
	assertAnalyticsDatePtr(t, "B latest date", sumB.LatestDate, "2025-01-07")
	if sumA.OpenLotCount != 1 || sumB.OpenLotCount != 1 {
		t.Errorf("per-tracker open lots = %d, %d", sumA.OpenLotCount, sumB.OpenLotCount)
	}
	if sumA.TradeStats.TotalTrades != 1 || sumB.TradeStats.TotalTrades != 1 {
		t.Errorf("per-tracker trade stats = %d, %d", sumA.TradeStats.TotalTrades, sumB.TradeStats.TotalTrades)
	}
	assertAnalyticsDec(t, "A net pnl", sumA.TradeStats.NetRealizedPnL, "100")
	assertAnalyticsDec(t, "B net pnl", sumB.TradeStats.NetRealizedPnL, "-40")

	// Range filter on the aggregate: from Jan 3 excludes the first selected
	// combined day return (0.05); remaining chain 1.016129032258 × 0.344262295082 − 1.
	withRange := in
	withRange.Range = DateRange{From: "2025-01-03"}
	ovRange := ComputeAggregateOverview(withRange)
	if ovRange.Performance.RangeReturnBasis != RangeReturnBasisExcludesFirstDay {
		t.Errorf("range basis = %q", ovRange.Performance.RangeReturnBasis)
	}
	assertAnalyticsDecPtrNear(t, "ranged combined twr", ovRange.Performance.TotalReturn, -0.6501850872554092, 1e-9)
	// Pooled stats filtered by close date: trade A closed Jan 3 (included),
	// trade B closed Jan 4 (included) → both remain.
	if ovRange.TradeStats.TotalTrades != 2 {
		t.Errorf("ranged pooled trades = %d, want 2", ovRange.TradeStats.TotalTrades)
	}
	// Tracker A's selected rows are Jan 3 (first selected day return 0.05
	// excluded) and Jan 6 (0), so its ranged TWR is 0.
	assertAnalyticsDecPtr(t, "ranged A total return", ovRange.Trackers[0].Performance.TotalReturn, "0")
}

func TestComputeAggregateOverviewEmptyAndNoMarks(t *testing.T) {
	ov := ComputeAggregateOverview(AggregateInput{})
	if len(ov.CombinedRows) != 0 || ov.Performance.StartingValue != nil || ov.TradeStats.TotalTrades != 0 {
		t.Errorf("unexpected empty aggregate: %+v", ov)
	}
	if ov.OpenPositions == nil || len(ov.OpenPositions) != 0 || ov.OpenLotCount != 0 {
		t.Errorf("expected empty open positions")
	}
	if ov.Trackers == nil || len(ov.Trackers) != 0 {
		t.Errorf("expected empty tracker summaries")
	}

	lot := OpenLot{
		EntryID: "L1", TrackerID: "T1", Symbol: "AAPL", Side: SideLong,
		Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
		EntryPrice: mustDec(t, "10"),
	}
	ov = ComputeAggregateOverview(AggregateInput{
		Trackers: []AggregateTrackerInput{{TrackerID: "T1", OpenLots: []OpenLot{lot}}},
	})
	if ov.OpenLotCount != 1 || len(ov.OpenPositions) != 1 {
		t.Fatalf("open lots = %d", ov.OpenLotCount)
	}
	pos := ov.OpenPositions[0]
	if pos.Mark != nil || pos.UnrealizedPnL != nil {
		t.Errorf("expected nil mark without marks map")
	}
	foundMissing := false
	for _, w := range pos.Warnings {
		if w == WarnMissingMark {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Errorf("warnings = %v, want MISSING_MARK", pos.Warnings)
	}
	if ov.Trackers[0].LatestCash != nil || ov.Trackers[0].LatestDate != nil {
		t.Errorf("expected nil latest cash/date for tracker with no rows")
	}
}

func TestCombineDailyRows(t *testing.T) {
	if got := CombineDailyRows(nil); len(got) != 0 {
		t.Errorf("CombineDailyRows(nil) = %v, want empty", got)
	}
	g1 := []DailyRow{
		{TradeDate: "2025-01-03", Cash: mustDec(t, "10"), PositionsValue: mustDec(t, "5"), Equity: mustDec(t, "15"), ExternalFlow: mustDec(t, "15")},
		{TradeDate: "2025-01-02", Cash: mustDec(t, "10"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "10"), ExternalFlow: mustDec(t, "10")},
	}
	g2 := []DailyRow{
		{TradeDate: "2025-01-02", Cash: mustDec(t, "20"), PositionsValue: mustDec(t, "0"), Equity: mustDec(t, "20"), ExternalFlow: mustDec(t, "20")},
	}
	got := CombineDailyRows([][]DailyRow{g1, g2})
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2", len(got))
	}
	if got[0].TradeDate != "2025-01-02" || got[1].TradeDate != "2025-01-03" {
		t.Fatalf("dates not sorted: %s, %s", got[0].TradeDate, got[1].TradeDate)
	}
	assertAnalyticsDec(t, "day1 equity", got[0].Equity, "30")
	assertAnalyticsDec(t, "day1 cash", got[0].Cash, "30")
	assertAnalyticsDec(t, "day1 daily return", got[0].DailyReturn, "0")
	assertAnalyticsDec(t, "day2 equity", got[1].Equity, "15")
	// (15 − 15) / 30 − 1 = -1.
	assertAnalyticsDec(t, "day2 daily return", got[1].DailyReturn, "-1")
}
