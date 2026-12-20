package repositories

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestCashFlowInsert(t *testing.T) {
	db, mock := newMock(t)
	occurred := utc(2026, 12, 1, 13, 0, 0, 500)
	expectedSQL := "INSERT INTO cash_flows (id, tracker_id, type, amount, occurred_at, symbol, external_id, note) " +
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?)"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"cf_1", "trk_1", "DEPOSIT", "10000", occurred, nil, "dep-1", "initial funding",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewCashFlowRepo(db).Insert(context.Background(), core.CashFlow{
		ID:         "cf_1",
		TrackerID:  "trk_1",
		Type:       core.CashFlowDeposit,
		Amount:     dec(t, "10000"),
		OccurredAt: occurred,
		ExternalID: strPtr("dep-1"),
		Note:       strPtr("initial funding"),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestCashFlowInsertDividendWithSymbol(t *testing.T) {
	db, mock := newMock(t)
	occurred := utc(2026, 12, 15, 13, 0, 0, 0)
	mock.ExpectExec("INSERT INTO cash_flows .*").WithArgs(
		"cf_2", "trk_1", "DIVIDEND", "12.34", occurred, "AAPL", nil, nil,
	).WillReturnResult(sqlmock.NewResult(0, 1))
	err := NewCashFlowRepo(db).Insert(context.Background(), core.CashFlow{
		ID:         "cf_2",
		TrackerID:  "trk_1",
		Type:       core.CashFlowDividend,
		Amount:     dec(t, "12.34"),
		OccurredAt: occurred,
		Symbol:     strPtr("AAPL"),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestCashFlowGetByIDScan(t *testing.T) {
	db, mock := newMock(t)
	occurred := utc(2026, 12, 1, 13, 0, 0, 500)
	created := utc(2026, 12, 1, 13, 0, 1, 0)
	updated := utc(2026, 12, 2, 8, 0, 0, 0)
	rows := rowsFor(cashFlowColumns)
	rows.AddRow(
		"cf_1", "trk_1", "WITHDRAWAL", "-500", occurred, nil, "wd-1", "cash out",
		nil, created, updated,
	)
	mock.ExpectQuery(quote(selectCashFlowByIDSQL)).WithArgs("cf_1").WillReturnRows(rows)

	got, err := NewCashFlowRepo(db).GetByID(context.Background(), "cf_1")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.ID != "cf_1" || got.TrackerID != "trk_1" || got.Type != core.CashFlowWithdrawal {
		t.Errorf("basic fields = %+v", got)
	}
	if !got.IsExternal() {
		t.Error("WITHDRAWAL should be external")
	}
	if !got.Amount.Equal(dec(t, "-500")) {
		t.Errorf("Amount = %s, want -500", got.Amount)
	}
	if got.Symbol != nil {
		t.Errorf("Symbol = %v, want nil", got.Symbol)
	}
	if got.ExternalID == nil || *got.ExternalID != "wd-1" {
		t.Errorf("ExternalID = %v", got.ExternalID)
	}
	if got.Note == nil || *got.Note != "cash out" {
		t.Errorf("Note = %v", got.Note)
	}
	if got.DeletedAt != nil {
		t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
	}
	if got.OccurredAt.Location() != time.UTC || !got.OccurredAt.Equal(occurred) {
		t.Errorf("OccurredAt = %v (%v)", got.OccurredAt, got.OccurredAt.Location())
	}
}

func TestCashFlowGetByIDIncludesDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 1, 13, 0, 0, 0)
	deleted := utc(2026, 12, 2, 9, 0, 0, 0)
	rows := rowsFor(cashFlowColumns)
	rows.AddRow(
		"cf_del", "trk_1", "ADJUSTMENT", "-1.000000", now, nil, nil, nil,
		deleted, now, now,
	)
	mock.ExpectQuery(quote(selectCashFlowByIDSQL)).WithArgs("cf_del").WillReturnRows(rows)
	got, err := NewCashFlowRepo(db).GetByID(context.Background(), "cf_del")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.DeletedAt == nil || !got.DeletedAt.Equal(deleted) {
		t.Fatalf("DeletedAt = %v, want %v", got.DeletedAt, deleted)
	}
	if strings.Contains(selectCashFlowByIDSQL, "deleted_at IS NULL") {
		t.Error("GetByID must include soft-deleted rows")
	}
}

func TestCashFlowGetActiveByID(t *testing.T) {
	db, mock := newMock(t)
	occurred := utc(2026, 12, 1, 13, 0, 0, 0)
	rows := rowsFor(cashFlowColumns)
	rows.AddRow(
		"cf_active", "trk_1", "DEPOSIT", "250", occurred, nil, nil, nil,
		nil, occurred, occurred,
	)
	mock.ExpectQuery(quote(selectActiveCashFlowByIDSQL)).WithArgs("cf_active").WillReturnRows(rows)

	got, err := NewCashFlowRepo(db).GetActiveByID(context.Background(), "cf_active")
	if err != nil {
		t.Fatalf("GetActiveByID: %v", err)
	}
	if got.ID != "cf_active" || !got.Amount.Equal(dec(t, "250")) {
		t.Errorf("cash flow = %+v", got)
	}
	if !strings.Contains(selectActiveCashFlowByIDSQL, "deleted_at IS NULL") {
		t.Error("GetActiveByID must exclude soft-deleted rows")
	}

	mock.ExpectQuery(quote(selectActiveCashFlowByIDSQL)).WithArgs("cf_del").
		WillReturnRows(rowsFor(cashFlowColumns))
	if _, err := NewCashFlowRepo(db).GetActiveByID(context.Background(), "cf_del"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestCashFlowGetByIDNotFound(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectQuery(quote(selectCashFlowByIDSQL)).WithArgs("missing").
		WillReturnRows(rowsFor(cashFlowColumns))
	_, err := NewCashFlowRepo(db).GetByID(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestCashFlowListByTrackerBounds(t *testing.T) {
	fromLocal := time.Date(2026, 12, 1, 12, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	fromUTC := fromLocal.UTC()
	to := utc(2026, 12, 20, 0, 0, 0, 0)
	base := "SELECT " + cashFlowColumns + " FROM cash_flows WHERE tracker_id = ? AND deleted_at IS NULL"
	order := " ORDER BY occurred_at ASC, created_at ASC, id ASC"
	tests := []struct {
		name     string
		from, to *time.Time
		wantSQL  string
		wantArgs []driver.Value
	}{
		{
			name:     "no bounds",
			wantSQL:  base + order,
			wantArgs: []driver.Value{"trk_1"},
		},
		{
			name:     "from only",
			from:     &fromLocal,
			wantSQL:  base + " AND occurred_at >= ?" + order,
			wantArgs: []driver.Value{"trk_1", fromUTC},
		},
		{
			name:     "to only",
			to:       &to,
			wantSQL:  base + " AND occurred_at <= ?" + order,
			wantArgs: []driver.Value{"trk_1", to},
		},
		{
			name:     "both",
			from:     &fromLocal,
			to:       &to,
			wantSQL:  base + " AND occurred_at >= ? AND occurred_at <= ?" + order,
			wantArgs: []driver.Value{"trk_1", fromUTC, to},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectQuery(quote(tc.wantSQL)).
				WithArgs(tc.wantArgs...).
				WillReturnRows(rowsFor(cashFlowColumns))
			got, err := NewCashFlowRepo(db).ListByTracker(context.Background(), "trk_1", tc.from, tc.to)
			if err != nil {
				t.Fatalf("ListByTracker: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("got = %#v, want non-nil empty slice", got)
			}
		})
	}
}

func TestCashFlowFindByExternalIDIncludesDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 1, 13, 0, 0, 0)
	deleted := utc(2026, 12, 2, 9, 0, 0, 0)
	wantSQL := "SELECT " + cashFlowColumns +
		" FROM cash_flows WHERE tracker_id = ? AND external_id = ?"
	rows := rowsFor(cashFlowColumns)
	rows.AddRow(
		"cf_del", "trk_1", "DEPOSIT", "100", now, nil, "dep-1", nil,
		deleted, now, now,
	)
	mock.ExpectQuery(quote(wantSQL)).WithArgs("trk_1", "dep-1").WillReturnRows(rows)

	got, err := NewCashFlowRepo(db).FindByExternalID(context.Background(), "trk_1", "dep-1")
	if err != nil {
		t.Fatalf("FindByExternalID: %v", err)
	}
	if got.DeletedAt == nil || !got.DeletedAt.Equal(deleted) {
		t.Fatalf("DeletedAt = %v, want deleted row returned for 409 detection", got.DeletedAt)
	}
	if i := strings.Index(wantSQL, "WHERE"); i >= 0 && strings.Contains(wantSQL[i:], "deleted_at") {
		t.Error("FindByExternalID must include soft-deleted rows")
	}
}

func TestCashFlowFindByExternalIDNotFound(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT " + cashFlowColumns +
		" FROM cash_flows WHERE tracker_id = ? AND external_id = ?"
	mock.ExpectQuery(quote(wantSQL)).WithArgs("trk_1", "missing").
		WillReturnRows(rowsFor(cashFlowColumns))
	_, err := NewCashFlowRepo(db).FindByExternalID(context.Background(), "trk_1", "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestCashFlowUpdate(t *testing.T) {
	db, mock := newMock(t)
	occurred := utc(2026, 12, 3, 13, 0, 0, 0)
	expectedSQL := "UPDATE cash_flows SET type = ?, amount = ?, occurred_at = ?, symbol = ?, note = ? " +
		"WHERE id = ? AND deleted_at IS NULL"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"DIVIDEND", "5.5", occurred, "MSFT", "edited", "cf_1",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewCashFlowRepo(db).Update(context.Background(), core.CashFlow{
		ID:         "cf_1",
		TrackerID:  "trk_ignored",
		Type:       core.CashFlowDividend,
		Amount:     dec(t, "5.5"),
		OccurredAt: occurred,
		ExternalID: strPtr("ignored"),
		Symbol:     strPtr("MSFT"),
		Note:       strPtr("edited"),
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	setClause := updateCashFlowSQL[:strings.Index(updateCashFlowSQL, "WHERE")]
	for _, immutable := range []string{"tracker_id", "external_id", "deleted_at"} {
		if regexp.MustCompile(`\b` + immutable + `\b`).MatchString(setClause) {
			t.Errorf("cash flow Update SET clause must not touch %q: %s", immutable, setClause)
		}
	}
}

func TestCashFlowSoftDelete(t *testing.T) {
	now := utc(2026, 12, 20, 10, 0, 0, 0)
	t.Run("marks active row deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteCashFlowSQL)).
			WithArgs(now, "cf_1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		if err := NewCashFlowRepo(db).SoftDelete(context.Background(), "cf_1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
	})
	t.Run("missing or already deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteCashFlowSQL)).
			WithArgs(now, "cf_1").
			WillReturnResult(sqlmock.NewResult(0, 0))
		err := NewCashFlowRepo(db).SoftDelete(context.Background(), "cf_1", now)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("SoftDelete error = %v, want ErrNotFound", err)
		}
	})
}
