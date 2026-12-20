package repositories

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestExitInsert(t *testing.T) {
	db, mock := newMock(t)
	exitTime := utc(2026, 12, 15, 16, 0, 0, 125)
	expectedSQL := "INSERT INTO exits (id, tracker_id, entry_id, external_id, quantity, price, exit_time, " +
		"commission, reason, reason_source, source, realized_pnl, realized_r, notes) " +
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"ex_1", "trk_1", "ent_1", "exec-9", "5", "105.25", exitTime,
		"0.75", "TP", "INFERRED", "live", "25", "2.5", "partial",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewExitRepo(db).Insert(context.Background(), core.Exit{
		ID:           "ex_1",
		TrackerID:    "trk_1",
		EntryID:      "ent_1",
		ExternalID:   strPtr("exec-9"),
		Quantity:     dec(t, "5"),
		Price:        dec(t, "105.25"),
		ExitTime:     exitTime,
		Commission:   dec(t, "0.75"),
		Reason:       core.ExitReasonTP,
		ReasonSource: core.ReasonSourceInferred,
		Source:       core.SourceLive,
		RealizedPnL:  dec(t, "25"),
		RealizedR:    decPtr(t, "2.5"),
		Notes:        strPtr("partial"),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestExitInsertNulls(t *testing.T) {
	db, mock := newMock(t)
	exitTime := utc(2026, 12, 15, 16, 0, 0, 0)
	mock.ExpectExec("INSERT INTO exits .*").WithArgs(
		"ex_2", "trk_1", "ent_1", nil, "5", "100", exitTime,
		"0", "UNKNOWN", "INFERRED", "manual", "0", nil, nil,
	).WillReturnResult(sqlmock.NewResult(0, 1))
	err := NewExitRepo(db).Insert(context.Background(), core.Exit{
		ID:           "ex_2",
		TrackerID:    "trk_1",
		EntryID:      "ent_1",
		Quantity:     dec(t, "5"),
		Price:        dec(t, "100"),
		ExitTime:     exitTime,
		Commission:   dec(t, "0"),
		Reason:       core.ExitReasonUnknown,
		ReasonSource: core.ReasonSourceInferred,
		Source:       core.SourceManual,
		RealizedPnL:  dec(t, "0"),
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestExitGetActiveByIDScan(t *testing.T) {
	db, mock := newMock(t)
	exitTime := utc(2026, 12, 15, 16, 0, 0, 125)
	created := utc(2026, 12, 15, 16, 0, 1, 0)
	updated := utc(2026, 12, 15, 16, 0, 1, 0)
	rows := rowsFor(exitColumns)
	rows.AddRow(
		"ex_1", "trk_1", "ent_1", "exec-9", "5.250000", "105.250000", exitTime,
		"0.750000", "TP", "INFERRED", "live", "25.125000", "2.500000000000", "partial note",
		nil, created, updated,
	)
	mock.ExpectQuery(quote(selectActiveExitByIDSQL)).WithArgs("ex_1").WillReturnRows(rows)

	got, err := NewExitRepo(db).GetActiveByID(context.Background(), "ex_1")
	if err != nil {
		t.Fatalf("GetActiveByID: %v", err)
	}
	if got.ID != "ex_1" || got.TrackerID != "trk_1" || got.EntryID != "ent_1" {
		t.Errorf("basic fields = %+v", got)
	}
	if got.ExternalID == nil || *got.ExternalID != "exec-9" {
		t.Errorf("ExternalID = %v", got.ExternalID)
	}
	if !got.Quantity.Equal(dec(t, "5.25")) || !got.Price.Equal(dec(t, "105.25")) || !got.Commission.Equal(dec(t, "0.75")) {
		t.Errorf("quantity/price/commission = %s/%s/%s", got.Quantity, got.Price, got.Commission)
	}
	if got.Reason != core.ExitReasonTP || got.ReasonSource != core.ReasonSourceInferred || got.Source != core.SourceLive {
		t.Errorf("enums = %q/%q/%q", got.Reason, got.ReasonSource, got.Source)
	}
	if !got.RealizedPnL.Equal(dec(t, "25.125")) || got.RealizedR == nil || !got.RealizedR.Equal(dec(t, "2.5")) {
		t.Errorf("pnl/r = %s/%v", got.RealizedPnL, got.RealizedR)
	}
	if got.Notes == nil || *got.Notes != "partial note" {
		t.Errorf("Notes = %v", got.Notes)
	}
	if got.ExitTime.Location() != time.UTC || !got.ExitTime.Equal(exitTime) {
		t.Errorf("ExitTime = %v (%v)", got.ExitTime, got.ExitTime.Location())
	}
	if got.DeletedAt != nil {
		t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
	}
}

func TestExitGetByIDIncludesDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 15, 16, 0, 0, 0)
	deleted := utc(2026, 12, 16, 9, 0, 0, 0)
	rows := rowsFor(exitColumns)
	rows.AddRow(
		"ex_del", "trk_1", "ent_1", nil, "5", "100", now,
		"0", "MANUAL", "MANUAL", "manual", "0", nil, nil,
		deleted, now, now,
	)
	mock.ExpectQuery(quote(selectExitByIDSQL)).WithArgs("ex_del").WillReturnRows(rows)

	got, err := NewExitRepo(db).GetByID(context.Background(), "ex_del")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.DeletedAt == nil || !got.DeletedAt.Equal(deleted) {
		t.Fatalf("DeletedAt = %v, want %v", got.DeletedAt, deleted)
	}
	if got.RealizedR != nil {
		t.Errorf("RealizedR = %v, want nil", got.RealizedR)
	}
	if strings.Contains(selectExitByIDSQL, "deleted_at IS NULL") {
		t.Error("GetByID must include soft-deleted rows")
	}
	if !strings.Contains(selectActiveExitByIDSQL, "AND deleted_at IS NULL") {
		t.Error("GetActiveByID must filter soft-deleted rows")
	}
}

func TestExitGetByIDNotFound(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectQuery(quote(selectActiveExitByIDSQL)).WithArgs("missing").
		WillReturnRows(rowsFor(exitColumns))
	_, err := NewExitRepo(db).GetActiveByID(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestExitListByEntryFiltersDeleted(t *testing.T) {
	base := "SELECT " + exitColumns + " FROM exits WHERE entry_id = ?"
	order := " ORDER BY exit_time ASC, created_at ASC, id ASC"
	tests := []struct {
		name           string
		includeDeleted bool
		wantSQL        string
	}{
		{"active only", false, base + " AND deleted_at IS NULL" + order},
		{"include deleted", true, base + order},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectQuery(quote(tc.wantSQL)).WithArgs("ent_1").
				WillReturnRows(rowsFor(exitColumns))
			got, err := NewExitRepo(db).ListByEntry(context.Background(), "ent_1", tc.includeDeleted)
			if err != nil {
				t.Fatalf("ListByEntry: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("got = %#v, want non-nil empty slice", got)
			}
		})
	}
}

func TestExitListActiveByEntry(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT " + exitColumns + " FROM exits WHERE entry_id = ? AND deleted_at IS NULL " +
		"ORDER BY exit_time ASC, created_at ASC, id ASC"
	mock.ExpectQuery(quote(wantSQL)).WithArgs("ent_1").WillReturnRows(rowsFor(exitColumns))
	if _, err := NewExitRepo(db).ListActiveByEntry(context.Background(), "ent_1"); err != nil {
		t.Fatalf("ListActiveByEntry: %v", err)
	}
}

func TestExitListByTracker(t *testing.T) {
	base := "SELECT " + exitColumns + " FROM exits WHERE tracker_id = ?"
	order := " ORDER BY exit_time ASC, created_at ASC, id ASC"
	tests := []struct {
		name           string
		includeDeleted bool
		wantSQL        string
	}{
		{"active only", false, base + " AND deleted_at IS NULL" + order},
		{"include deleted", true, base + order},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectQuery(quote(tc.wantSQL)).WithArgs("trk_1").
				WillReturnRows(rowsFor(exitColumns))
			got, err := NewExitRepo(db).ListByTracker(context.Background(), "trk_1", tc.includeDeleted)
			if err != nil {
				t.Fatalf("ListByTracker: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("got = %#v, want non-nil empty slice", got)
			}
		})
	}
}

func TestExitFindByExternalIDIncludesDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 15, 16, 0, 0, 0)
	deleted := utc(2026, 12, 16, 9, 0, 0, 0)
	wantSQL := "SELECT " + exitColumns + " FROM exits WHERE tracker_id = ? AND external_id = ? " +
		"ORDER BY exit_time ASC, created_at ASC, id ASC"
	rows := rowsFor(exitColumns)
	rows.AddRow(
		"ex_1", "trk_1", "ent_1", "exec-9", "3", "105", now,
		"0.4", "TP", "INFERRED", "live", "15", nil, nil, nil, now, now,
	)
	rows.AddRow(
		"ex_2", "trk_1", "ent_2", "exec-9", "2", "105", now,
		"0.6", "MANUAL", "MANUAL", "live", "10", nil, nil, deleted, now, now,
	)
	mock.ExpectQuery(quote(wantSQL)).WithArgs("trk_1", "exec-9").WillReturnRows(rows)

	got, err := NewExitRepo(db).FindByExternalID(context.Background(), "trk_1", "exec-9")
	if err != nil {
		t.Fatalf("FindByExternalID: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 allocations", len(got))
	}
	if got[0].DeletedAt != nil {
		t.Errorf("allocation 0 DeletedAt = %v, want active", got[0].DeletedAt)
	}
	if got[1].DeletedAt == nil || !got[1].DeletedAt.Equal(deleted) {
		t.Errorf("allocation 1 DeletedAt = %v, want %v", got[1].DeletedAt, deleted)
	}
	if strings.Contains(wantSQL, "deleted_at IS NULL") {
		t.Error("FindByExternalID must include deleted rows")
	}
}

func TestExitFindByExternalIDEmpty(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT " + exitColumns + " FROM exits WHERE tracker_id = ? AND external_id = ? " +
		"ORDER BY exit_time ASC, created_at ASC, id ASC"
	mock.ExpectQuery(quote(wantSQL)).WithArgs("trk_1", "missing").
		WillReturnRows(rowsFor(exitColumns))
	got, err := NewExitRepo(db).FindByExternalID(context.Background(), "trk_1", "missing")
	if err != nil {
		t.Fatalf("FindByExternalID: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("got = %#v, want non-nil empty slice", got)
	}
}

func TestExitUpdate(t *testing.T) {
	db, mock := newMock(t)
	exitTime := utc(2026, 12, 15, 16, 30, 0, 0)
	expectedSQL := "UPDATE exits SET quantity = ?, price = ?, commission = ?, exit_time = ?, reason = ?, " +
		"reason_source = ?, realized_pnl = ?, realized_r = ?, notes = ? " +
		"WHERE id = ? AND deleted_at IS NULL"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"4", "106", "0.5", exitTime, "MANUAL", "MANUAL", "20", "1.5", "corrected", "ex_1",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewExitRepo(db).Update(context.Background(), core.Exit{
		ID:           "ex_1",
		TrackerID:    "trk_ignored",
		EntryID:      "ent_ignored",
		ExternalID:   strPtr("exec-ignored"),
		Quantity:     dec(t, "4"),
		Price:        dec(t, "106"),
		ExitTime:     exitTime,
		Commission:   dec(t, "0.5"),
		Reason:       core.ExitReasonManual,
		ReasonSource: core.ReasonSourceManual,
		Source:       core.SourceManual,
		RealizedPnL:  dec(t, "20"),
		RealizedR:    decPtr(t, "1.5"),
		Notes:        strPtr("corrected"),
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	setClause := updateExitSQL[:strings.Index(updateExitSQL, "WHERE")]
	for _, immutable := range []string{"tracker_id", "entry_id", "external_id", "source", "deleted_at"} {
		if regexp.MustCompile(`\b` + immutable + `\b`).MatchString(setClause) {
			t.Errorf("exit Update SET clause must not touch %q: %s", immutable, setClause)
		}
	}
	if !strings.Contains(updateExitSQL, "WHERE id = ? AND deleted_at IS NULL") {
		t.Errorf("exit Update must only touch active rows: %s", updateExitSQL)
	}
}

func TestExitSoftDelete(t *testing.T) {
	now := utc(2026, 12, 20, 10, 0, 0, 0)
	t.Run("marks active row deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteExitSQL)).
			WithArgs(now, "ex_1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		if err := NewExitRepo(db).SoftDelete(context.Background(), "ex_1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
	})
	t.Run("missing or already deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteExitSQL)).
			WithArgs(now, "ex_1").
			WillReturnResult(sqlmock.NewResult(0, 0))
		err := NewExitRepo(db).SoftDelete(context.Background(), "ex_1", now)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("SoftDelete error = %v, want ErrNotFound", err)
		}
	})
}
