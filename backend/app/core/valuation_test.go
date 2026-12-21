package core

import (
	"reflect"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// testCalendar is a map-backed TradingCalendar with regular 16:00 ET sessions
// and optional 13:00 ET early closes.
type testCalendar struct {
	days map[Date]CalendarDay
}

func newTestCalendar(t *testing.T, from, to Date, holidays, earlyCloses map[Date]bool) *testCalendar {
	t.Helper()
	start, err := time.Parse(DateLayout, string(from))
	if err != nil {
		t.Fatalf("parse calendar start %q: %v", from, err)
	}
	end, err := time.Parse(DateLayout, string(to))
	if err != nil {
		t.Fatalf("parse calendar end %q: %v", to, err)
	}
	days := make(map[Date]CalendarDay)
	for cur := start; !cur.After(end); cur = cur.AddDate(0, 0, 1) {
		date := Date(cur.Format(DateLayout))
		trading := cur.Weekday() != time.Saturday && cur.Weekday() != time.Sunday && !holidays[date]
		day := CalendarDay{Date: date, IsTradingDay: trading}
		if trading {
			hour := 16
			if earlyCloses[date] {
				hour = 13
			}
			closeUTC := time.Date(cur.Year(), cur.Month(), cur.Day(), hour, 0, 0, 0, newYorkLocation()).UTC()
			day.SessionCloseUTC = &closeUTC
		}
		days[date] = day
	}
	return &testCalendar{days: days}
}

func (c *testCalendar) Session(date Date) (CalendarDay, bool) {
	day, ok := c.days[date]
	return day, ok
}

func (c *testCalendar) NextTradingDay(date Date) (Date, bool) {
	cur, err := time.Parse(DateLayout, string(date))
	if err != nil {
		return "", false
	}
	for i := 0; i < 60; i++ {
		cur = cur.AddDate(0, 0, 1)
		date := Date(cur.Format(DateLayout))
		day, ok := c.days[date]
		if !ok {
			return "", false
		}
		if day.IsTradingDay {
			return date, true
		}
	}
	return "", false
}

func nyTime(year int, month time.Month, day, hour, min, sec int) time.Time {
	return time.Date(year, month, day, hour, min, sec, 0, newYorkLocation())
}

func assertValuationDec(t *testing.T, name string, got decimal.Decimal, want string) {
	t.Helper()
	w := mustDec(t, want)
	if !got.Equal(w) {
		t.Errorf("%s = %s, want %s", name, got, want)
	}
}

func buildDailyRows(t *testing.T, in ValuationInput) []DailyRow {
	t.Helper()
	rows, err := BuildDailyRows(in)
	if err != nil {
		t.Fatalf("BuildDailyRows() error: %v", err)
	}
	return rows
}

func assertRowDates(t *testing.T, rows []DailyRow, want ...Date) {
	t.Helper()
	got := make([]Date, len(rows))
	for i, row := range rows {
		got[i] = row.TradeDate
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("row dates = %v, want %v", got, want)
	}
}

func rowAt(t *testing.T, rows []DailyRow, date Date) DailyRow {
	t.Helper()
	for _, row := range rows {
		if row.TradeDate == date {
			return row
		}
	}
	got := make([]Date, len(rows))
	for i, row := range rows {
		got[i] = row.TradeDate
	}
	t.Fatalf("row %s not found in %v", date, got)
	return DailyRow{}
}

func assertRowAmounts(t *testing.T, row DailyRow, cash, positions, equity, external, ret string) {
	t.Helper()
	prefix := string(row.TradeDate) + " "
	assertValuationDec(t, prefix+"cash", row.Cash, cash)
	assertValuationDec(t, prefix+"positions", row.PositionsValue, positions)
	assertValuationDec(t, prefix+"equity", row.Equity, equity)
	assertValuationDec(t, prefix+"external_flow", row.ExternalFlow, external)
	assertValuationDec(t, prefix+"daily_return", row.DailyReturn, ret)
}

func assertRowFlags(t *testing.T, row DailyRow, want []string) {
	t.Helper()
	if len(want) == 0 {
		if row.Flags != nil {
			t.Errorf("%s flags = %#v, want nil", row.TradeDate, row.Flags)
		}
		return
	}
	if !reflect.DeepEqual(row.Flags, want) {
		t.Errorf("%s flags = %#v, want %#v", row.TradeDate, row.Flags, want)
	}
}

// --- effective trade date ---

func TestEffectiveDate(t *testing.T) {
	cal := newTestCalendar(t,
		"2025-05-20", "2025-07-15",
		map[Date]bool{"2025-05-26": true, "2025-07-04": true},
		map[Date]bool{"2025-07-03": true},
	)

	tests := []struct {
		name string
		ts   time.Time
		want Date
	}{
		{"during session", nyTime(2025, 6, 2, 10, 0, 0), "2025-06-02"},
		{"before open on trading day", nyTime(2025, 6, 2, 8, 0, 0), "2025-06-02"},
		{"exactly at close is inclusive", nyTime(2025, 6, 2, 16, 0, 0), "2025-06-02"},
		{"one second after close", nyTime(2025, 6, 2, 16, 0, 1), "2025-06-03"},
		{"after hours Friday", nyTime(2025, 6, 6, 16, 30, 0), "2025-06-09"},
		{"weekend Saturday", nyTime(2025, 5, 31, 12, 0, 0), "2025-06-02"},
		{"weekend Sunday evening", nyTime(2025, 6, 1, 22, 0, 0), "2025-06-02"},
		{"holiday Monday", nyTime(2025, 5, 26, 10, 0, 0), "2025-05-27"},
		{"Friday after close before holiday weekend", nyTime(2025, 5, 23, 16, 0, 1), "2025-05-27"},
		{"early close exactly at 13:00", nyTime(2025, 7, 3, 13, 0, 0), "2025-07-03"},
		{"early close after 13:00 skips holiday", nyTime(2025, 7, 3, 13, 0, 1), "2025-07-07"},
		// UTC instants exercise the America/New_York conversion.
		// 2025-06-03 03:30Z = 2025-06-02 23:30 EDT (Monday after close).
		{"UTC instant is prior evening in NY", time.Date(2025, 6, 3, 3, 30, 0, 0, time.UTC), "2025-06-03"},
		// 2025-06-02 00:30Z = 2025-06-01 20:30 EDT (Sunday evening).
		{"UTC instant is Sunday evening in NY", time.Date(2025, 6, 2, 0, 30, 0, 0, time.UTC), "2025-06-02"},
		// 2025-06-02 12:00Z = 2025-06-02 08:00 EDT (Monday before open).
		{"UTC instant before open in NY", time.Date(2025, 6, 2, 12, 0, 0, 0, time.UTC), "2025-06-02"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EffectiveDate(tc.ts, cal)
			if err != nil {
				t.Fatalf("EffectiveDate() error: %v", err)
			}
			if got != tc.want {
				t.Errorf("EffectiveDate(%s) = %s, want %s", tc.ts.Format(time.RFC3339), got, tc.want)
			}
		})
	}

	t.Run("winter DST close boundary in UTC", func(t *testing.T) {
		winter := newTestCalendar(t, "2025-01-10", "2025-01-25", nil, nil)
		// 21:00Z = 16:00 EST, the exact winter close.
		got, err := EffectiveDate(time.Date(2025, 1, 15, 21, 0, 0, 0, time.UTC), winter)
		if err != nil {
			t.Fatalf("EffectiveDate() error: %v", err)
		}
		if got != "2025-01-15" {
			t.Errorf("at winter close = %s, want 2025-01-15", got)
		}
		got, err = EffectiveDate(time.Date(2025, 1, 15, 21, 0, 1, 0, time.UTC), winter)
		if err != nil {
			t.Fatalf("EffectiveDate() error: %v", err)
		}
		if got != "2025-01-16" {
			t.Errorf("after winter close = %s, want 2025-01-16", got)
		}
	})

	t.Run("missing calendar date is an error", func(t *testing.T) {
		if _, err := EffectiveDate(nyTime(2025, 8, 1, 10, 0, 0), cal); err == nil {
			t.Fatal("expected error for date outside calendar range")
		}
	})

	t.Run("trading day without session close is an error", func(t *testing.T) {
		bad := &testCalendar{days: map[Date]CalendarDay{
			"2025-06-02": {Date: "2025-06-02", IsTradingDay: true},
		}}
		if _, err := EffectiveDate(nyTime(2025, 6, 2, 10, 0, 0), bad); err == nil {
			t.Fatal("expected error for trading day with nil session close")
		}
	})

	t.Run("no next trading day is an error", func(t *testing.T) {
		last := newTestCalendar(t, "2025-06-02", "2025-06-02", nil, nil)
		if _, err := EffectiveDate(nyTime(2025, 6, 2, 17, 0, 0), last); err == nil {
			t.Fatal("expected error when no next trading day exists")
		}
	})

	t.Run("zero timestamp is an error", func(t *testing.T) {
		if _, err := EffectiveDate(time.Time{}, cal); err == nil {
			t.Fatal("expected error for zero timestamp")
		}
	})

	t.Run("nil calendar is an error", func(t *testing.T) {
		if _, err := EffectiveDate(nyTime(2025, 6, 2, 10, 0, 0), nil); err == nil {
			t.Fatal("expected error for nil calendar")
		}
	})
}

// --- TWR invariants ---

func TestBuildDailyRowsTWRInvariants(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	start := nyTime(2025, 6, 2, 9, 0, 0)

	t.Run("deposit is neutral", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
				{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-03"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "100"),
				"2025-06-04": d(t, "100"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "500", "1000", "1500", "500", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "500", "1000", "1500", "0", "0")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0")
	})

	t.Run("withdrawal is neutral", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "2000"), Date: "2025-06-02"},
				{Type: CashFlowWithdrawal, Amount: d(t, "-700"), Date: "2025-06-03"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "100"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1000", "1000", "2000", "2000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "300", "1000", "1300", "-700", "0")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0")
	})

	t.Run("deposit on a return day does not dilute return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-03"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "110"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "1000", "1100", "2100", "1000", "0.1")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0.1")
	})

	t.Run("dividend raises return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
				{Type: CashFlowDividend, Amount: d(t, "50"), Date: "2025-06-03"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "100"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "50", "1000", "1050", "0", "0.05")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0.05")
	})

	t.Run("entry and exit commissions reduce return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"),
				Commission: d(t, "10"), Date: "2025-06-03",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "10"), Price: d(t, "100"),
				Commission: d(t, "5"), Date: "2025-06-04",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "100"),
				"2025-06-04": d(t, "100"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1000", "0", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "-10", "1000", "990", "0", "-0.01")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "985", "0", "985", "0", "-0.005050505051")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "-0.01500000000049")
	})

	t.Run("first day V=0 gives zero return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-02",
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02")
		assertRowAmounts(t, rows[0], "1000", "0", "1000", "1000", "0")
		assertRowFlags(t, rows[0], nil)
	})

	t.Run("zero prior equity mid-run gives zero return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
				{Type: CashFlowAdjustment, Amount: d(t, "-1000"), Date: "2025-06-03"},
				{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-04"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1000", "0", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "0", "0", "0", "0", "-1")
		// V_{t-1} = 0, so the deposit day return is 0 even though equity rises.
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "500", "0", "500", "500", "0")
	})

	t.Run("negative prior equity gives zero return", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "MSFT", Side: SideShort,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"MSFT": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "250"),
				"2025-06-04": d(t, "200"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "2000", "-1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "2000", "-2500", "-500", "0", "-1.5")
		// V_{t-1} = -500 <= 0, so the return is 0, not -2.
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "2000", "-2000", "0", "0", "0")
	})
}

// --- long/short and lot accounting ---

func TestBuildDailyRowsLongShort(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	start := nyTime(2025, 6, 2, 9, 0, 0)

	t.Run("long price rise and exit", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "10"), Price: d(t, "110"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "110"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "1100", "0", "1100", "0", "0.1")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0.1")
	})

	t.Run("short entry equity is zero absent fees", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-02",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "MSFT", Side: SideShort,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			Calendar: cal,
			Marks:    MapMarks{"MSFT": {"2025-06-02": d(t, "100")}},
		})
		assertRowAmounts(t, rows[0], "1000", "-1000", "0", "0", "0")
		assertRowFlags(t, rows[0], nil)
	})

	t.Run("short price fall and cover", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "MSFT", Side: SideShort,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "10"), Price: d(t, "90"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"MSFT": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "90"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "2000", "-1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "1100", "0", "1100", "0", "0.1")
		assertValuationDec(t, "cumulative TWR", CumulativeTWR(rows), "0.1")
	})

	t.Run("multiple lots with partial exit", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{
				{ID: "e1", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02"},
				{ID: "e2", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "10"), Price: d(t, "120"), Date: "2025-06-02"},
			},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "4"), Price: d(t, "115"),
				Commission: d(t, "2"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "3000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "110"),
				"2025-06-03": d(t, "115"),
				"2025-06-04": d(t, "115"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "800", "2200", "3000", "3000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "1258", "1840", "3098", "0", "0.032666666667")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "1258", "1840", "3098", "0", "0")
	})

	t.Run("same-day entry and exit", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "10"), Price: d(t, "105"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1050", "0", "1050", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "1050", "0", "1050", "0", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), nil)
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), nil)
	})
}

// --- marks and flags ---

func TestBuildDailyRowsMarks(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	start := nyTime(2025, 6, 2, 9, 0, 0)

	t.Run("carry forward and reset", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-06",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "250"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "50"),
				"2025-06-04": d(t, "55"),
				"2025-06-06": d(t, "52"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "250", "250", "250", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "0", "250", "250", "0", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "0", "275", "275", "0", "0.1")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-05"), "0", "275", "275", "0", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-06"), "0", "260", "260", "0", "-0.054545454545")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), nil)
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), []string{"MISSING_MARK:AAPL"})
		assertRowFlags(t, rowAt(t, rows, "2025-06-04"), nil)
		assertRowFlags(t, rowAt(t, rows, "2025-06-05"), []string{"MISSING_MARK:AAPL"})
		assertRowFlags(t, rowAt(t, rows, "2025-06-06"), nil)
	})

	t.Run("no mark marks at lot cost then carries prior close", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-06",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "250"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-04": d(t, "60"),
				"2025-06-06": d(t, "62"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "250", "250", "250", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "0", "250", "250", "0", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "0", "300", "300", "0", "0.2")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-05"), "0", "300", "300", "0", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-06"), "0", "310", "310", "0", "0.033333333333")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), []string{"NO_MARK:AAPL"})
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), []string{"NO_MARK:AAPL"})
		assertRowFlags(t, rowAt(t, rows, "2025-06-04"), nil)
		assertRowFlags(t, rowAt(t, rows, "2025-06-05"), []string{"MISSING_MARK:AAPL"})
		assertRowFlags(t, rowAt(t, rows, "2025-06-06"), nil)
	})

	t.Run("flat days carry no flags", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-06",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-02",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{"AAPL": {"2025-06-02": d(t, "50")}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "250", "250", "500", "500", "0")
		for _, date := range []Date{"2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06"} {
			row := rowAt(t, rows, date)
			assertRowAmounts(t, row, "500", "0", "500", "0", "0")
			assertRowFlags(t, row, nil)
		}
	})

	t.Run("first valuation date lookback carries prior close within bound", func(t *testing.T) {
		d := mustDec
		cal := newTestCalendar(t, "2025-05-01", "2025-06-10", nil, nil)
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-02",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{"AAPL": {"2025-05-28": d(t, "44")}},
		})
		assertRowDates(t, rows, "2025-06-02")
		assertRowAmounts(t, rows[0], "250", "220", "470", "500", "0")
		assertRowFlags(t, rows[0], []string{"MISSING_MARK:AAPL"})
	})

	t.Run("first date lookback is bounded to ten trading days", func(t *testing.T) {
		d := mustDec
		cal := newTestCalendar(t, "2025-05-01", "2025-06-10", nil, nil)
		tests := []struct {
			name       string
			prior      Date
			wantPos    string
			wantEquity string
			wantFlag   []string
		}{
			// 10th trading day before 2025-06-02 is 2025-05-19.
			{"tenth prior trading day is found", "2025-05-19", "220", "470", []string{"MISSING_MARK:AAPL"}},
			// 11th trading day before 2025-06-02 is 2025-05-16.
			{"eleventh prior trading day is outside bound", "2025-05-16", "250", "500", []string{"NO_MARK:AAPL"}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				rows := buildDailyRows(t, ValuationInput{
					TrackerID: "t1",
					Mode:      ModeLive,
					StartedAt: start,
					Horizon:   "2025-06-02",
					Entries: []EntryEvent{{
						ID: "e1", Symbol: "AAPL", Side: SideLong,
						Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-02",
					}},
					CashFlows: []CashFlowEvent{
						{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-02"},
					},
					Calendar: cal,
					Marks:    MapMarks{"AAPL": {tc.prior: d(t, "44")}},
				})
				assertRowDates(t, rows, "2025-06-02")
				assertRowAmounts(t, rows[0], "250", tc.wantPos, tc.wantEquity, "500", "0")
				assertRowFlags(t, rows[0], tc.wantFlag)
			})
		}
	})

	t.Run("newly entered symbol carry-forward takes prior close precedence", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "50"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "250"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "40"),
				"2025-06-04": d(t, "45"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "250", "0", "250", "250", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), nil)
		// Missing 6/3 bar carries the 6/2 close (40), not the 50 entry cost.
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "0", "200", "200", "0", "-0.2")
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), []string{"MISSING_MARK:AAPL"})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "0", "225", "225", "0", "0.125")
		assertRowFlags(t, rowAt(t, rows, "2025-06-04"), nil)
	})

	t.Run("multi-lot no mark uses each lot entry price", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-02",
			Entries: []EntryEvent{
				{ID: "e1", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "2"), Price: d(t, "10"), Date: "2025-06-02"},
				{ID: "e2", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "3"), Price: d(t, "20"), Date: "2025-06-02"},
			},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "80"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02")
		// 2*10 + 3*20 = 80.
		assertRowAmounts(t, rows[0], "0", "80", "80", "80", "0")
		assertRowFlags(t, rows[0], []string{"NO_MARK:AAPL"})
	})

	t.Run("symbol normalization matches marks and flags", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: " aapl ", Side: SideLong,
				Quantity: d(t, "5"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "500"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{"AAPL": {"2025-06-02": d(t, "100")}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "0", "500", "500", "500", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), nil)
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "0", "500", "500", "0", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), []string{"MISSING_MARK:AAPL"})
	})

	t.Run("flags dedupe and sort deterministically", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{
				{ID: "e1", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "2"), Price: d(t, "10"), Date: "2025-06-02"},
				{ID: "e2", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "3"), Price: d(t, "10"), Date: "2025-06-02"},
				{ID: "e3", Symbol: "ZZZ", Side: SideLong, Quantity: d(t, "1"), Price: d(t, "20"), Date: "2025-06-02"},
			},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{"AAPL": {"2025-06-02": d(t, "10")}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "930", "70", "1000", "1000", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-02"), []string{"NO_MARK:ZZZ"})
		// On 6/3 AAPL has a prior close to carry forward (one flag despite two
		// lots), while ZZZ still has none and marks at cost.
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "930", "70", "1000", "0", "0")
		assertRowFlags(t, rowAt(t, rows, "2025-06-03"), []string{"MISSING_MARK:AAPL", "NO_MARK:ZZZ"})
	})
}

// --- horizon rules ---

func TestBuildDailyRowsHorizon(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-12", nil, nil)
	d := mustDec

	t.Run("live first date is earliest of started_at and events", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Horizon:   "2025-06-06",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-05",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-05"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-05": d(t, "100"),
				"2025-06-06": d(t, "100"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
		for _, date := range []Date{"2025-06-02", "2025-06-03", "2025-06-04"} {
			row := rowAt(t, rows, date)
			assertRowAmounts(t, row, "0", "0", "0", "0", "0")
			assertRowFlags(t, row, nil)
		}
		assertRowAmounts(t, rowAt(t, rows, "2025-06-05"), "0", "1000", "1000", "1000", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-06"), "0", "1000", "1000", "0", "0")
	})

	t.Run("live event before started_at still sets first date", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 4, 9, 0, 0),
			Horizon:   "2025-06-05",
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "100"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05")
		assertRowAmounts(t, rows[0], "100", "0", "100", "100", "0")
		for _, row := range rows[1:] {
			assertRowAmounts(t, row, "100", "0", "100", "0", "0")
		}
	})

	t.Run("live horizon on weekend clamps to prior trading day", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Horizon:   "2025-06-07", // Saturday
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
	})

	t.Run("live ignores events after horizon", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Horizon:   "2025-06-04",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-05",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-06"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04")
		for _, row := range rows {
			assertRowAmounts(t, row, "0", "0", "0", "0", "0")
			assertRowFlags(t, row, nil)
		}
	})

	t.Run("live horizon before first date yields no rows", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 9, 9, 0, 0),
			Horizon:   "2025-06-06",
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		if len(rows) != 0 {
			t.Fatalf("rows = %v, want none", rows)
		}
	})

	t.Run("live empty ledger yields flat zero rows from effective started_at", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 5, 31, 12, 0, 0), // Saturday -> Monday 6/2
			Horizon:   "2025-06-04",
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04")
		for _, row := range rows {
			assertRowAmounts(t, row, "0", "0", "0", "0", "0")
			assertRowFlags(t, row, nil)
		}
	})

	t.Run("live requires a valid horizon", func(t *testing.T) {
		_, err := BuildDailyRows(ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		if err == nil {
			t.Fatal("expected error for missing live horizon")
		}
	})

	t.Run("backtest ended_at is the last date including trailing flat days", func(t *testing.T) {
		ended := nyTime(2025, 6, 5, 16, 0, 0)
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			EndedAt:   &ended,
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-03": d(t, "100"),
				"2025-06-04": d(t, "100"),
				"2025-06-05": d(t, "100"),
			}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1000", "0", "1000", "1000", "0")
		for _, date := range []Date{"2025-06-03", "2025-06-04", "2025-06-05"} {
			assertRowAmounts(t, rowAt(t, rows, date), "0", "1000", "1000", "0", "0")
		}
	})

	t.Run("backtest without ended_at ends at last event date", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-04",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{"AAPL": {"2025-06-04": d(t, "100")}},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "0", "1000", "1000", "0", "0")
	})

	t.Run("backtest ended_at ignores later events", func(t *testing.T) {
		ended := nyTime(2025, 6, 5, 12, 0, 0)
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			EndedAt:   &ended,
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-09",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks:    MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "1000", "0", "1000", "1000", "0")
		for _, date := range []Date{"2025-06-03", "2025-06-04", "2025-06-05"} {
			assertRowAmounts(t, rowAt(t, rows, date), "1000", "0", "1000", "0", "0")
		}
	})

	t.Run("backtest no events no ended_at yields a single flat row", func(t *testing.T) {
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02")
		assertRowAmounts(t, rows[0], "0", "0", "0", "0", "0")
	})

	t.Run("backtest ended_at uses effective date rule", func(t *testing.T) {
		// 16:30 ET Thursday is after close -> effective Friday 6/6.
		ended := nyTime(2025, 6, 5, 16, 30, 0)
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			EndedAt:   &ended,
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
	})

	t.Run("backtest ended_at before first date yields no rows", func(t *testing.T) {
		ended := nyTime(2025, 6, 2, 12, 0, 0)
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeBacktest,
			StartedAt: nyTime(2025, 6, 5, 9, 0, 0),
			EndedAt:   &ended,
			Calendar:  cal,
			Marks:     MapMarks{},
		})
		if len(rows) != 0 {
			t.Fatalf("rows = %v, want none", rows)
		}
	})

	t.Run("backtest ended_at on weekend or holiday uses effective date rule", func(t *testing.T) {
		calWithHoliday := newTestCalendar(t, "2025-05-30", "2025-06-15",
			map[Date]bool{"2025-06-09": true}, nil)
		tests := []struct {
			name    string
			ended   time.Time
			wantEnd []Date
		}{
			{
				// Saturday -> skips Sunday and the Monday 6/9 holiday -> Tuesday 6/10.
				"weekend before holiday rolls to Tuesday",
				nyTime(2025, 6, 7, 12, 0, 0),
				[]Date{"2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06", "2025-06-10"},
			},
			{
				// Holiday Monday 6/9 -> next trading day Tuesday 6/10.
				"holiday rolls to next trading day",
				nyTime(2025, 6, 9, 12, 0, 0),
				[]Date{"2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06", "2025-06-10"},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				ended := tc.ended
				rows := buildDailyRows(t, ValuationInput{
					TrackerID: "t1",
					Mode:      ModeBacktest,
					StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
					EndedAt:   &ended,
					Calendar:  calWithHoliday,
					Marks:     MapMarks{},
				})
				assertRowDates(t, rows, tc.wantEnd...)
				for _, row := range rows {
					assertRowAmounts(t, row, "0", "0", "0", "0", "0")
				}
			})
		}
	})
}

// --- rounding and return precision ---

func TestBuildDailyRowsRounding(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	start := nyTime(2025, 6, 2, 9, 0, 0)

	t.Run("money 6dp and return 12dp from exact equities", func(t *testing.T) {
		d := mustDec
		rows := buildDailyRows(t, ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: start,
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity:   d(t, "1.234567"),
				Price:      d(t, "10.111111"),
				Commission: d(t, "0.123457"),
				Date:       "2025-06-02",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "100"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "10.222222"),
				"2025-06-03": d(t, "10.333333"),
			}},
		})
		assertRowAmounts(t, rowAt(t, rows, "2025-06-02"),
			"87.393699", "12.620018", "100.013717", "100", "0")
		assertRowAmounts(t, rowAt(t, rows, "2025-06-03"),
			"87.393699", "12.757192", "100.150891", "0", "0.001371551604")
	})

	t.Run("repeating return rounds half-up at 12dp", func(t *testing.T) {
		tests := []struct {
			name       string
			adjustment string
			wantEquity string
			wantReturn string
		}{
			{"two thirds rounds up", "2", "5", "0.666666666667"},
			{"negative one third rounds away from zero", "-1", "2", "-0.333333333333"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				d := mustDec
				rows := buildDailyRows(t, ValuationInput{
					TrackerID: "t1",
					Mode:      ModeLive,
					StartedAt: start,
					Horizon:   "2025-06-03",
					CashFlows: []CashFlowEvent{
						{Type: CashFlowDeposit, Amount: d(t, "3"), Date: "2025-06-02"},
						{Type: CashFlowAdjustment, Amount: d(t, tc.adjustment), Date: "2025-06-03"},
					},
					Calendar: cal,
					Marks:    MapMarks{},
				})
				assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "3", "0", "3", "3", "0")
				assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), tc.wantEquity, "0", tc.wantEquity, "0", tc.wantReturn)
			})
		}
	})
}

func TestChainReturns(t *testing.T) {
	tests := []struct {
		name    string
		returns []string
		want    string
	}{
		{"empty", nil, "0"},
		{"single return", []string{"0.1"}, "0.1"},
		{"gain then loss", []string{"0.1", "-0.1"}, "-0.01"},
		{"three days", []string{"0.05", "0.05", "-0.02"}, "0.08045"},
		{"total loss", []string{"-1"}, "-1"},
		{"zero returns", []string{"0", "0"}, "0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			returns := make([]decimal.Decimal, len(tc.returns))
			for i, s := range tc.returns {
				returns[i] = mustDec(t, s)
			}
			assertValuationDec(t, "ChainReturns", ChainReturns(returns), tc.want)
		})
	}
}

func TestCumulativeTWR(t *testing.T) {
	rows := []DailyRow{
		{DailyReturn: mustDec(t, "0.1")},
		{DailyReturn: mustDec(t, "-0.1")},
	}
	assertValuationDec(t, "CumulativeTWR", CumulativeTWR(rows), "-0.01")
	assertValuationDec(t, "empty CumulativeTWR", CumulativeTWR(nil), "0")
}

// --- end-to-end hand-computed multi-day scenario ---

func TestBuildDailyRowsRealisticScenario(t *testing.T) {
	d := mustDec
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	rows := buildDailyRows(t, ValuationInput{
		TrackerID: "trk_1",
		Mode:      ModeLive,
		StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
		Horizon:   "2025-06-06",
		Entries: []EntryEvent{
			{ID: "e1", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "10"), Price: d(t, "100"), Commission: d(t, "5"), Date: "2025-06-02"},
			{ID: "e2", Symbol: "MSFT", Side: SideShort, Quantity: d(t, "20"), Price: d(t, "50"), Commission: d(t, "2"), Date: "2025-06-02"},
			{ID: "e3", Symbol: "AAPL", Side: SideLong, Quantity: d(t, "5"), Price: d(t, "105"), Date: "2025-06-05"},
		},
		Exits: []ExitEvent{
			{EntryID: "e1", Quantity: d(t, "4"), Price: d(t, "110"), Commission: d(t, "3"), Date: "2025-06-03"},
			{EntryID: "e2", Quantity: d(t, "10"), Price: d(t, "40"), Commission: d(t, "1"), Date: "2025-06-04"},
			{EntryID: "e1", Quantity: d(t, "6"), Price: d(t, "105"), Commission: d(t, "2"), Date: "2025-06-06"},
			{EntryID: "e2", Quantity: d(t, "10"), Price: d(t, "50"), Commission: d(t, "1"), Date: "2025-06-06"},
		},
		CashFlows: []CashFlowEvent{
			{Type: CashFlowDeposit, Amount: d(t, "10000"), Date: "2025-06-02"},
			{Type: CashFlowDividend, Amount: d(t, "30"), Date: "2025-06-04"},
			{Type: CashFlowWithdrawal, Amount: d(t, "-500"), Date: "2025-06-05"},
		},
		Calendar: cal,
		Marks: MapMarks{
			"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "110"),
				"2025-06-05": d(t, "105"),
			},
			"MSFT": {
				"2025-06-02": d(t, "50"),
				"2025-06-03": d(t, "45"),
				"2025-06-04": d(t, "40"),
				"2025-06-05": d(t, "45"),
				"2025-06-06": d(t, "50"),
			},
		},
	})

	assertRowDates(t, rows, "2025-06-02", "2025-06-03", "2025-06-04", "2025-06-05", "2025-06-06")
	for _, row := range rows {
		if row.TrackerID != "trk_1" {
			t.Errorf("%s TrackerID = %q, want trk_1", row.TradeDate, row.TrackerID)
		}
		if !row.ComputedAt.IsZero() {
			t.Errorf("%s ComputedAt = %v, want zero", row.TradeDate, row.ComputedAt)
		}
	}

	assertRowAmounts(t, rowAt(t, rows, "2025-06-02"), "9993", "0", "9993", "10000", "0")
	assertRowAmounts(t, rowAt(t, rows, "2025-06-03"), "10430", "-240", "10190", "0", "0.019713799660")
	assertRowAmounts(t, rowAt(t, rows, "2025-06-04"), "10059", "260", "10319", "0", "0.012659470069")
	assertRowAmounts(t, rowAt(t, rows, "2025-06-05"), "9034", "705", "9739", "-500", "-0.007752689214")
	assertRowAmounts(t, rowAt(t, rows, "2025-06-06"), "9161", "525", "9686", "0", "-0.005442037170")

	assertRowFlags(t, rowAt(t, rows, "2025-06-02"), nil)
	assertRowFlags(t, rowAt(t, rows, "2025-06-03"), nil)
	assertRowFlags(t, rowAt(t, rows, "2025-06-04"), []string{"MISSING_MARK:AAPL"})
	assertRowFlags(t, rowAt(t, rows, "2025-06-05"), nil)
	assertRowFlags(t, rowAt(t, rows, "2025-06-06"), []string{"MISSING_MARK:AAPL"})

	// Hand-computed chained TWR ≈ 1.9041227001%.
	assertValuationDec(t, "rounded cumulative TWR", RoundReturn(CumulativeTWR(rows)), "0.019041227001")
}

// --- validation ---

func TestBuildDailyRowsValidation(t *testing.T) {
	cal := newTestCalendar(t, "2025-05-30", "2025-06-10", nil, nil)
	d := mustDec

	valid := func() ValuationInput {
		return ValuationInput{
			TrackerID: "t1",
			Mode:      ModeLive,
			StartedAt: nyTime(2025, 6, 2, 9, 0, 0),
			Horizon:   "2025-06-03",
			Entries: []EntryEvent{{
				ID: "e1", Symbol: "AAPL", Side: SideLong,
				Quantity: d(t, "10"), Price: d(t, "100"), Date: "2025-06-02",
			}},
			Exits: []ExitEvent{{
				EntryID: "e1", Quantity: d(t, "4"), Price: d(t, "110"), Date: "2025-06-03",
			}},
			CashFlows: []CashFlowEvent{
				{Type: CashFlowDeposit, Amount: d(t, "1000"), Date: "2025-06-02"},
			},
			Calendar: cal,
			Marks: MapMarks{"AAPL": {
				"2025-06-02": d(t, "100"),
				"2025-06-03": d(t, "110"),
			}},
		}
	}
	if _, err := BuildDailyRows(valid()); err != nil {
		t.Fatalf("valid input failed: %v", err)
	}

	tests := []struct {
		name string
		mut  func(*ValuationInput)
	}{
		{"nil calendar", func(in *ValuationInput) { in.Calendar = nil }},
		{"nil marks", func(in *ValuationInput) { in.Marks = nil }},
		{"invalid mode", func(in *ValuationInput) { in.Mode = Mode("paper") }},
		{"zero started_at", func(in *ValuationInput) { in.StartedAt = time.Time{} }},
		{"empty entry id", func(in *ValuationInput) { in.Entries[0].ID = "" }},
		{"duplicate entry id", func(in *ValuationInput) {
			in.Entries = append(in.Entries, EntryEvent{
				ID: "e1", Symbol: "MSFT", Side: SideLong,
				Quantity: d(t, "1"), Price: d(t, "1"), Date: "2025-06-02",
			})
		}},
		{"empty symbol", func(in *ValuationInput) { in.Entries[0].Symbol = "  " }},
		{"invalid side", func(in *ValuationInput) { in.Entries[0].Side = Side("FLAT") }},
		{"non-positive quantity", func(in *ValuationInput) { in.Entries[0].Quantity = decimal.Zero }},
		{"non-positive price", func(in *ValuationInput) { in.Entries[0].Price = decimal.Zero }},
		{"negative commission", func(in *ValuationInput) { in.Entries[0].Commission = d(t, "-1") }},
		{"invalid entry date", func(in *ValuationInput) { in.Entries[0].Date = "2025-13-01" }},
		{"exit references unknown entry", func(in *ValuationInput) { in.Exits[0].EntryID = "nope" }},
		{"exit before entry effective date", func(in *ValuationInput) {
			in.Entries[0].Date = "2025-06-03"
			in.Exits[0].Date = "2025-06-02"
		}},
		{"entry date is not a trading day", func(in *ValuationInput) { in.Entries[0].Date = "2025-05-31" }},
		{"exit date is not a trading day", func(in *ValuationInput) { in.Exits[0].Date = "2025-06-07" }},
		{"flow date is not a trading day", func(in *ValuationInput) { in.CashFlows[0].Date = "2025-06-01" }},
		{"event date missing from calendar", func(in *ValuationInput) { in.Exits[0].Date = "2025-06-20" }},
		{"over-closing exits", func(in *ValuationInput) {
			in.Exits = append(in.Exits, ExitEvent{
				EntryID: "e1", Quantity: d(t, "7"), Price: d(t, "110"), Date: "2025-06-03",
			})
		}},
		{"invalid exit date", func(in *ValuationInput) { in.Exits[0].Date = "bad" }},
		{"invalid flow type", func(in *ValuationInput) { in.CashFlows[0].Type = CashFlowType("BONUS") }},
		{"invalid flow date", func(in *ValuationInput) { in.CashFlows[0].Date = "bad" }},
		{"zero ended_at pointer", func(in *ValuationInput) {
			in.Mode = ModeBacktest
			zero := time.Time{}
			in.EndedAt = &zero
		}},
		{"missing started_at calendar date", func(in *ValuationInput) {
			in.StartedAt = nyTime(2025, 8, 1, 9, 0, 0)
		}},
		{"missing calendar date in range", func(in *ValuationInput) {
			short := newTestCalendar(t, "2025-06-02", "2025-06-02", nil, nil)
			in.Exits = nil
			in.Horizon = "2025-06-04"
			in.Calendar = short
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := valid()
			tc.mut(&in)
			if _, err := BuildDailyRows(in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

// Ensure the fake calendar satisfies the public interface.
var _ TradingCalendar = (*testCalendar)(nil)
