package repositories

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

func TestDailyUpsertBatch(t *testing.T) {
	db, mock := newMock(t)
	computed := utc(2026, 12, 20, 21, 0, 0, 0)
	rowPlaceholder := "(?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"
	expectedSQL := "INSERT INTO tracker_daily (" + dailyColumns + ") VALUES " +
		rowPlaceholder + ", " + rowPlaceholder + " AS new ON DUPLICATE KEY UPDATE " +
		"cash = new.cash, positions_value = new.positions_value, equity = new.equity, " +
		"external_flow = new.external_flow, daily_return = new.daily_return, " +
		"flags = new.flags, computed_at = new.computed_at"

	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"trk_1", "2026-01-02", "0", "0", "0", "0", "0", nil, computed,
		"trk_1", "2026-01-05", "10000", "500.123456", "10500.123456", "10000", "0.000000000001",
		`["MISSING_MARK:AAPL"]`, nil,
	).WillReturnResult(sqlmock.NewResult(0, 2))

	err := NewDailyRepo(db).UpsertBatch(context.Background(), []core.DailyRow{
		{
			TrackerID:      "trk_1",
			TradeDate:      "2026-01-02",
			Cash:           dec(t, "0"),
			PositionsValue: dec(t, "0"),
			Equity:         dec(t, "0"),
			ExternalFlow:   dec(t, "0"),
			DailyReturn:    dec(t, "0"),
			ComputedAt:     computed,
		},
		{
			TrackerID:      "trk_1",
			TradeDate:      "2026-01-05",
			Cash:           dec(t, "10000"),
			PositionsValue: dec(t, "500.123456"),
			Equity:         dec(t, "10500.123456"),
			ExternalFlow:   dec(t, "10000"),
			DailyReturn:    dec(t, "0.000000000001"),
			Flags:          []string{"MISSING_MARK:AAPL"},
		},
	})
	if err != nil {
		t.Fatalf("UpsertBatch: %v", err)
	}
}

func TestDailyUpsertBatchEmptyAndInvalidDate(t *testing.T) {
	t.Run("empty does not query", func(t *testing.T) {
		db, _ := newMock(t)
		if err := NewDailyRepo(db).UpsertBatch(context.Background(), nil); err != nil {
			t.Fatalf("UpsertBatch(nil): %v", err)
		}
	})
	t.Run("invalid date rejected", func(t *testing.T) {
		db, _ := newMock(t)
		err := NewDailyRepo(db).UpsertBatch(context.Background(), []core.DailyRow{{TrackerID: "trk_1", TradeDate: "bad"}})
		if err == nil {
			t.Fatal("UpsertBatch accepted invalid trade_date")
		}
	})
}

func TestDailyDeleteFromDateAndAfterDate(t *testing.T) {
	t.Run("DeleteFromDate", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote("DELETE FROM tracker_daily WHERE tracker_id = ? AND trade_date >= ?")).
			WithArgs("trk_1", "2026-01-05").
			WillReturnResult(sqlmock.NewResult(0, 3))
		if err := NewDailyRepo(db).DeleteFromDate(context.Background(), "trk_1", "2026-01-05"); err != nil {
			t.Fatalf("DeleteFromDate: %v", err)
		}
	})
	t.Run("DeleteAfterDate", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote("DELETE FROM tracker_daily WHERE tracker_id = ? AND trade_date > ?")).
			WithArgs("trk_1", "2026-01-05").
			WillReturnResult(sqlmock.NewResult(0, 1))
		if err := NewDailyRepo(db).DeleteAfterDate(context.Background(), "trk_1", "2026-01-05"); err != nil {
			t.Fatalf("DeleteAfterDate: %v", err)
		}
	})
	t.Run("DeleteForTracker", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote("DELETE FROM tracker_daily WHERE tracker_id = ?")).
			WithArgs("trk_1").
			WillReturnResult(sqlmock.NewResult(0, 4))
		if err := NewDailyRepo(db).DeleteForTracker(context.Background(), "trk_1"); err != nil {
			t.Fatalf("DeleteForTracker: %v", err)
		}
	})
}

func TestDailyListBoundsAndScan(t *testing.T) {
	from := core.Date("2026-01-02")
	to := core.Date("2026-01-05")
	base := "SELECT " + dailyColumns + " FROM tracker_daily WHERE tracker_id = ?"
	order := " ORDER BY trade_date ASC"
	tests := []struct {
		name     string
		from, to *core.Date
		wantSQL  string
		wantArgs []driver.Value
	}{
		{"no bounds", nil, nil, base + order, []driver.Value{"trk_1"}},
		{"from only", &from, nil, base + " AND trade_date >= ?" + order, []driver.Value{"trk_1", "2026-01-02"}},
		{"to only", nil, &to, base + " AND trade_date <= ?" + order, []driver.Value{"trk_1", "2026-01-05"}},
		{"both", &from, &to, base + " AND trade_date >= ? AND trade_date <= ?" + order,
			[]driver.Value{"trk_1", "2026-01-02", "2026-01-05"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectQuery(quote(tc.wantSQL)).WithArgs(tc.wantArgs...).
				WillReturnRows(rowsFor(dailyColumns))
			got, err := NewDailyRepo(db).List(context.Background(), "trk_1", tc.from, tc.to)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("got = %#v, want non-nil empty slice", got)
			}
		})
	}

	t.Run("scan values", func(t *testing.T) {
		db, mock := newMock(t)
		computed := utc(2026, 1, 5, 21, 0, 0, 0)
		tradeDate := utc(2026, 1, 5, 0, 0, 0, 0)
		rows := rowsFor(dailyColumns)
		rows.AddRow(
			"trk_1", tradeDate, "10000.000000", "500.123456", "10500.123456",
			"10000.000000", "0.000000000001", []byte(`["MISSING_MARK:AAPL"]`), computed,
		)
		rows.AddRow(
			"trk_1", "2026-01-06", "0", "0", "0", "0", "0", nil, computed,
		)
		from05 := core.Date("2026-01-05")
		mock.ExpectQuery(quote(base+" AND trade_date >= ?"+order)).
			WithArgs("trk_1", "2026-01-05").
			WillReturnRows(rows)

		got, err := NewDailyRepo(db).List(context.Background(), "trk_1", &from05, nil)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2", len(got))
		}
		if got[0].TradeDate != "2026-01-05" || got[1].TradeDate != "2026-01-06" {
			t.Errorf("trade dates = %q / %q", got[0].TradeDate, got[1].TradeDate)
		}
		if !got[0].Equity.Equal(dec(t, "10500.123456")) || !got[0].DailyReturn.Equal(dec(t, "0.000000000001")) {
			t.Errorf("equity/return = %s / %s", got[0].Equity, got[0].DailyReturn)
		}
		if len(got[0].Flags) != 1 || got[0].Flags[0] != "MISSING_MARK:AAPL" {
			t.Errorf("flags = %v", got[0].Flags)
		}
		if got[1].Flags != nil {
			t.Errorf("second row flags = %v, want nil", got[1].Flags)
		}
		if !got[0].ComputedAt.Equal(computed) || got[0].ComputedAt.Location() != timeUTC() {
			t.Errorf("ComputedAt = %v", got[0].ComputedAt)
		}
	})
}

func TestDailyGetLastDate(t *testing.T) {
	t.Run("date from time.Time", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote("SELECT MAX(trade_date) FROM tracker_daily WHERE tracker_id = ?")).
			WithArgs("trk_1").
			WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(utc(2026, 1, 5, 0, 0, 0, 0)))
		got, err := NewDailyRepo(db).GetLastDate(context.Background(), "trk_1")
		if err != nil {
			t.Fatalf("GetLastDate: %v", err)
		}
		if got == nil || *got != "2026-01-05" {
			t.Errorf("GetLastDate = %v, want 2026-01-05", got)
		}
	})
	t.Run("date from bytes", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote("SELECT MAX(trade_date) FROM tracker_daily WHERE tracker_id = ?")).
			WithArgs("trk_1").
			WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow([]byte("2026-01-05")))
		got, err := NewDailyRepo(db).GetLastDate(context.Background(), "trk_1")
		if err != nil {
			t.Fatalf("GetLastDate: %v", err)
		}
		if got == nil || *got != "2026-01-05" {
			t.Errorf("GetLastDate = %v, want 2026-01-05", got)
		}
	})
	t.Run("no rows", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote("SELECT MAX(trade_date) FROM tracker_daily WHERE tracker_id = ?")).
			WithArgs("trk_1").
			WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(nil))
		got, err := NewDailyRepo(db).GetLastDate(context.Background(), "trk_1")
		if err != nil {
			t.Fatalf("GetLastDate: %v", err)
		}
		if got != nil {
			t.Errorf("GetLastDate = %v, want nil", *got)
		}
	})
}

func TestDailyCloseGetRange(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT " + dailyCloseColumns + " FROM daily_closes WHERE symbol IN (?, ?) " +
		"AND trade_date >= ? AND trade_date <= ? ORDER BY symbol ASC, trade_date ASC"
	fetched := utc(2026, 1, 6, 2, 0, 0, 0)
	rows := rowsFor(dailyCloseColumns)
	rows.AddRow("AAPL", utc(2026, 1, 2, 0, 0, 0, 0), "150.250000", fetched)
	rows.AddRow("MSFT", "2026-01-02", "400.000000", fetched)
	mock.ExpectQuery(quote(wantSQL)).
		WithArgs("AAPL", "MSFT", "2026-01-02", "2026-01-05").
		WillReturnRows(rows)

	got, err := NewDailyCloseRepo(db).GetRange(context.Background(), []string{"AAPL", "MSFT"}, "2026-01-02", "2026-01-05")
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Symbol != "AAPL" || got[0].TradeDate != "2026-01-02" || !got[0].Close.Equal(dec(t, "150.25")) {
		t.Errorf("close[0] = %+v", got[0])
	}
	if got[1].TradeDate != "2026-01-02" || !got[1].Close.Equal(dec(t, "400")) {
		t.Errorf("close[1] = %+v", got[1])
	}
	if !got[0].FetchedAt.Equal(fetched) || got[0].FetchedAt.Location() != timeUTC() {
		t.Errorf("FetchedAt = %v", got[0].FetchedAt)
	}
}

func TestDailyCloseGetRangeEmptySymbols(t *testing.T) {
	db, _ := newMock(t)
	got, err := NewDailyCloseRepo(db).GetRange(context.Background(), nil, "2026-01-02", "2026-01-05")
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("GetRange(nil) = %#v, %v; want non-nil empty, nil", got, err)
	}
}

func TestDailyCloseLatestBySymbols(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT dc.symbol, dc.trade_date, dc.`close`, dc.fetched_at " +
		"FROM daily_closes dc JOIN (SELECT symbol, MAX(trade_date) AS trade_date " +
		"FROM daily_closes WHERE symbol IN (?, ?) " +
		"GROUP BY symbol) latest ON latest.symbol = dc.symbol AND latest.trade_date = dc.trade_date " +
		"ORDER BY dc.symbol ASC"
	fetched := utc(2026, 1, 6, 2, 0, 0, 0)
	rows := rowsFor("symbol, trade_date, `close`, fetched_at")
	rows.AddRow("AAPL", "2026-01-05", "151.250000", fetched)
	rows.AddRow("MSFT", "2026-01-05", "400.000000", fetched)
	mock.ExpectQuery(quote(wantSQL)).
		WithArgs("AAPL", "MSFT").
		WillReturnRows(rows)

	got, err := NewDailyCloseRepo(db).LatestBySymbols(context.Background(), []string{"AAPL", "MSFT"})
	if err != nil {
		t.Fatalf("LatestBySymbols: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Symbol != "AAPL" || got[0].TradeDate != "2026-01-05" || !got[0].Close.Equal(dec(t, "151.25")) {
		t.Errorf("latest[0] = %+v", got[0])
	}
	if got[1].Symbol != "MSFT" || got[1].TradeDate != "2026-01-05" || !got[1].Close.Equal(dec(t, "400")) {
		t.Errorf("latest[1] = %+v", got[1])
	}
	if !got[0].FetchedAt.Equal(fetched) || got[0].FetchedAt.Location() != timeUTC() {
		t.Errorf("FetchedAt = %v", got[0].FetchedAt)
	}
}

func TestDailyCloseLatestBySymbolsEmpty(t *testing.T) {
	db, _ := newMock(t)
	got, err := NewDailyCloseRepo(db).LatestBySymbols(context.Background(), nil)
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("LatestBySymbols(nil) = %#v, %v; want non-nil empty, nil", got, err)
	}
}

func TestDailyCloseUpsertBatch(t *testing.T) {
	db, mock := newMock(t)
	fetched := utc(2026, 1, 6, 2, 0, 0, 0)
	rowPlaceholder := "(?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"
	expectedSQL := "INSERT INTO daily_closes (" + dailyCloseColumns + ") VALUES " +
		rowPlaceholder + ", " + rowPlaceholder + " AS new ON DUPLICATE KEY UPDATE " +
		"`close` = new.`close`, fetched_at = new.fetched_at"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"AAPL", "2026-01-02", "150.25", fetched,
		"AAPL", "2026-01-05", "151", nil,
	).WillReturnResult(sqlmock.NewResult(0, 2))

	err := NewDailyCloseRepo(db).UpsertBatch(context.Background(), []models.DailyClose{
		{Symbol: "AAPL", TradeDate: "2026-01-02", Close: dec(t, "150.25"), FetchedAt: fetched},
		{Symbol: "AAPL", TradeDate: "2026-01-05", Close: dec(t, "151")},
	})
	if err != nil {
		t.Fatalf("UpsertBatch: %v", err)
	}
}

func TestMarketDayGet(t *testing.T) {
	db, mock := newMock(t)
	sessionClose := utc(2026, 1, 2, 21, 0, 0, 0)
	fetched := utc(2026, 1, 6, 2, 0, 0, 0)
	rows := rowsFor(marketDayColumns)
	rows.AddRow(utc(2026, 1, 2, 0, 0, 0, 0), "closed", int64(1), sessionClose, fetched)
	mock.ExpectQuery(quote("SELECT " + marketDayColumns + " FROM market_days WHERE trade_date = ?")).
		WithArgs("2026-01-02").
		WillReturnRows(rows)

	got, err := NewMarketDayRepo(db).Get(context.Background(), "2026-01-02")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.TradeDate != "2026-01-02" || got.Status != "closed" || !got.IsTradingDay {
		t.Errorf("fields = %+v", got)
	}
	if got.SessionCloseUTC == nil || !got.SessionCloseUTC.Equal(sessionClose) || got.SessionCloseUTC.Location() != timeUTC() {
		t.Errorf("SessionCloseUTC = %v", got.SessionCloseUTC)
	}
	if !got.FetchedAt.Equal(fetched) {
		t.Errorf("FetchedAt = %v", got.FetchedAt)
	}
}

func TestMarketDayGetNotFoundAndNullSessionClose(t *testing.T) {
	t.Run("not found", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote("SELECT " + marketDayColumns + " FROM market_days WHERE trade_date = ?")).
			WithArgs("2026-01-03").
			WillReturnRows(rowsFor(marketDayColumns))
		_, err := NewMarketDayRepo(db).Get(context.Background(), "2026-01-03")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})
	t.Run("null session close and weekend", func(t *testing.T) {
		db, mock := newMock(t)
		fetched := utc(2026, 1, 3, 0, 0, 0, 0)
		rows := rowsFor(marketDayColumns)
		rows.AddRow("2026-01-03", "weekend", int64(0), nil, fetched)
		mock.ExpectQuery(quote("SELECT " + marketDayColumns + " FROM market_days WHERE trade_date = ?")).
			WithArgs("2026-01-03").
			WillReturnRows(rows)
		got, err := NewMarketDayRepo(db).Get(context.Background(), "2026-01-03")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.SessionCloseUTC != nil || got.IsTradingDay {
			t.Errorf("got = %+v, want non-trading with nil close", got)
		}
	})
}

func TestMarketDayGetRangeAndUpsertBatch(t *testing.T) {
	t.Run("range", func(t *testing.T) {
		db, mock := newMock(t)
		wantSQL := "SELECT " + marketDayColumns + " FROM market_days " +
			"WHERE trade_date >= ? AND trade_date <= ? ORDER BY trade_date ASC"
		mock.ExpectQuery(quote(wantSQL)).WithArgs("2026-01-02", "2026-01-05").
			WillReturnRows(rowsFor(marketDayColumns))
		got, err := NewMarketDayRepo(db).GetRange(context.Background(), "2026-01-02", "2026-01-05")
		if err != nil {
			t.Fatalf("GetRange: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("got = %#v, want non-nil empty slice", got)
		}
	})

	t.Run("upsert batch", func(t *testing.T) {
		db, mock := newMock(t)
		sessionClose := utc(2026, 1, 2, 21, 0, 0, 0)
		rowPlaceholder := "(?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)))"
		expectedSQL := "INSERT INTO market_days (" + marketDayColumns + ") VALUES " +
			rowPlaceholder + ", " + rowPlaceholder + " AS new ON DUPLICATE KEY UPDATE " +
			"status = new.status, is_trading_day = new.is_trading_day, " +
			"session_close_utc = new.session_close_utc, fetched_at = new.fetched_at"
		mock.ExpectExec(quote(expectedSQL)).WithArgs(
			"2026-01-02", "closed", true, sessionClose, nil,
			"2026-01-03", "weekend", false, nil, nil,
		).WillReturnResult(sqlmock.NewResult(0, 2))

		err := NewMarketDayRepo(db).UpsertBatch(context.Background(), []models.MarketDay{
			{TradeDate: "2026-01-02", Status: "closed", IsTradingDay: true, SessionCloseUTC: &sessionClose},
			{TradeDate: "2026-01-03", Status: "weekend", IsTradingDay: false},
		})
		if err != nil {
			t.Fatalf("UpsertBatch: %v", err)
		}
	})
}

func TestDailyInvalidBoundsRejected(t *testing.T) {
	db, _ := newMock(t)
	bad := core.Date("2026/01/02")
	if _, err := NewDailyRepo(db).List(context.Background(), "trk_1", &bad, nil); err == nil {
		t.Error("Daily.List accepted invalid from date")
	}
	if _, err := NewDailyCloseRepo(db).GetRange(context.Background(), []string{"AAPL"}, bad, "2026-01-05"); err == nil {
		t.Error("DailyClose.GetRange accepted invalid from date")
	}
	if _, err := NewMarketDayRepo(db).Get(context.Background(), bad); err == nil {
		t.Error("MarketDay.Get accepted invalid date")
	}
}
