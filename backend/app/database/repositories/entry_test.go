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

func TestEntryInsert(t *testing.T) {
	db, mock := newMock(t)
	entryTime := utc(2026, 12, 10, 15, 30, 0, 250)
	expectedSQL := "INSERT INTO entries (id, tracker_id, external_id, order_ref, symbol, side, " +
		"quantity, remaining_quantity, entry_price, entry_time, commission, " +
		"initial_sl, initial_tp, current_sl, current_tp, status, source, notes, tags) " +
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"ent_1", "trk_1", "ext-1", "ref-9", "AAPL", "LONG",
		"10.5", "10.5", "100.123456", entryTime, "1.25",
		"95", "110", "95", "110",
		"OPEN", "live", "entry note", `["trend","earnings"]`,
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewEntryRepo(db).Insert(context.Background(), core.Entry{
		ID:                "ent_1",
		TrackerID:         "trk_1",
		ExternalID:        strPtr("ext-1"),
		OrderRef:          strPtr("ref-9"),
		Symbol:            "AAPL",
		Side:              core.SideLong,
		Quantity:          dec(t, "10.500000"),
		RemainingQuantity: dec(t, "10.500000"),
		EntryPrice:        dec(t, "100.123456"),
		EntryTime:         entryTime,
		Commission:        dec(t, "1.250000"),
		InitialSL:         decPtr(t, "95"),
		InitialTP:         decPtr(t, "110"),
		CurrentSL:         decPtr(t, "95"),
		CurrentTP:         decPtr(t, "110"),
		Status:            core.EntryStatusOpen,
		Source:            core.SourceLive,
		Notes:             strPtr("entry note"),
		Tags:              []string{"trend", "earnings"},
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestEntryInsertNulls(t *testing.T) {
	db, mock := newMock(t)
	entryTime := utc(2026, 12, 10, 15, 30, 0, 0)
	mock.ExpectExec("INSERT INTO entries .*").WithArgs(
		"ent_2", "trk_1", nil, nil, "MSFT", "SHORT",
		"5", "5", "50", entryTime, "0",
		nil, nil, nil, nil,
		"OPEN", "manual", nil, nil,
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewEntryRepo(db).Insert(context.Background(), core.Entry{
		ID:                "ent_2",
		TrackerID:         "trk_1",
		Symbol:            "MSFT",
		Side:              core.SideShort,
		Quantity:          dec(t, "5"),
		RemainingQuantity: dec(t, "5"),
		EntryPrice:        dec(t, "50"),
		EntryTime:         entryTime,
		Status:            core.EntryStatusOpen,
		Source:            core.SourceManual,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestEntryGetActiveByIDScan(t *testing.T) {
	db, mock := newMock(t)
	entryTime := utc(2026, 12, 10, 15, 30, 0, 250)
	created := utc(2026, 12, 10, 15, 30, 1, 0)
	updated := utc(2026, 12, 11, 9, 0, 0, 0)
	// Simulate a driver time in a non-UTC location; scan must normalize to UTC.
	loc := time.FixedZone("UTC+2", 2*3600)
	entryTimeLocal := entryTime.In(loc)

	rows := rowsFor(entryColumns)
	rows.AddRow(
		"ent_1", "trk_1", "ext-1", "ref-9", "AAPL", "LONG",
		"10.500000", "5.250000", "100.123456", entryTimeLocal, "1.500000",
		nil, "110.000000", "99.500000", nil,
		"PARTIALLY_CLOSED", "live", "my note", []byte(`["trend","earnings"]`),
		nil, created, updated,
	)
	mock.ExpectQuery(quote(selectActiveEntryByIDSQL)).WithArgs("ent_1").WillReturnRows(rows)

	got, err := NewEntryRepo(db).GetActiveByID(context.Background(), "ent_1")
	if err != nil {
		t.Fatalf("GetActiveByID: %v", err)
	}
	if got.ID != "ent_1" || got.TrackerID != "trk_1" || got.Symbol != "AAPL" {
		t.Errorf("basic fields = %+v", got)
	}
	if got.ExternalID == nil || *got.ExternalID != "ext-1" || got.OrderRef == nil || *got.OrderRef != "ref-9" {
		t.Errorf("external/order refs = %v/%v", got.ExternalID, got.OrderRef)
	}
	if got.Side != core.SideLong || got.Status != core.EntryStatusPartiallyClosed || got.Source != core.SourceLive {
		t.Errorf("enums = %q/%q/%q", got.Side, got.Status, got.Source)
	}
	if !got.Quantity.Equal(dec(t, "10.5")) || !got.RemainingQuantity.Equal(dec(t, "5.25")) {
		t.Errorf("quantities = %s/%s", got.Quantity, got.RemainingQuantity)
	}
	if !got.EntryPrice.Equal(dec(t, "100.123456")) || !got.Commission.Equal(dec(t, "1.5")) {
		t.Errorf("price/commission = %s/%s", got.EntryPrice, got.Commission)
	}
	if got.InitialSL != nil || got.InitialTP == nil || !got.InitialTP.Equal(dec(t, "110")) {
		t.Errorf("initial levels = %v/%v", got.InitialSL, got.InitialTP)
	}
	if got.CurrentSL == nil || !got.CurrentSL.Equal(dec(t, "99.5")) || got.CurrentTP != nil {
		t.Errorf("current levels = %v/%v", got.CurrentSL, got.CurrentTP)
	}
	if got.Notes == nil || *got.Notes != "my note" {
		t.Errorf("Notes = %v", got.Notes)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "trend" || got.Tags[1] != "earnings" {
		t.Errorf("Tags = %v", got.Tags)
	}
	if got.DeletedAt != nil {
		t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
	}
	if !got.EntryTime.Equal(entryTime) || got.EntryTime.Location() != time.UTC {
		t.Errorf("EntryTime = %v (%v), want UTC %v", got.EntryTime, got.EntryTime.Location(), entryTime)
	}
	if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) {
		t.Errorf("timestamps = %v/%v", got.CreatedAt, got.UpdatedAt)
	}
}

func TestEntryGetActiveByIDNotFoundAndBadDecimal(t *testing.T) {
	t.Run("not found", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote(selectActiveEntryByIDSQL)).WithArgs("missing").
			WillReturnRows(rowsFor(entryColumns))
		_, err := NewEntryRepo(db).GetActiveByID(context.Background(), "missing")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})
	t.Run("null decimal in not-null column", func(t *testing.T) {
		db, mock := newMock(t)
		now := utc(2026, 12, 10, 15, 30, 0, 0)
		rows := rowsFor(entryColumns)
		rows.AddRow(
			"ent_bad", "trk_1", nil, nil, "AAPL", "LONG",
			nil, "5", "100", now, "0",
			nil, nil, nil, nil, "OPEN", "live", nil, nil, nil, now, now,
		)
		mock.ExpectQuery(quote(selectActiveEntryByIDSQL)).WithArgs("ent_bad").WillReturnRows(rows)
		_, err := NewEntryRepo(db).GetActiveByID(context.Background(), "ent_bad")
		if err == nil || !strings.Contains(err.Error(), "entries.quantity") {
			t.Fatalf("error = %v, want entries.quantity parse error", err)
		}
	})
}

func TestEntryGetByIDIncludesSoftDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 10, 15, 30, 0, 0)
	deleted := utc(2026, 12, 12, 10, 0, 0, 0)
	rows := rowsFor(entryColumns)
	rows.AddRow(
		"ent_del", "trk_1", nil, nil, "AAPL", "LONG",
		"5", "5", "100", now, "0",
		nil, nil, nil, nil, "OPEN", "live", nil, nil, deleted, now, now,
	)
	// GetByID has no deleted_at filter so services can detect soft-deleted rows.
	mock.ExpectQuery(quote(selectEntryByIDSQL)).WithArgs("ent_del").WillReturnRows(rows)

	got, err := NewEntryRepo(db).GetByID(context.Background(), "ent_del")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.DeletedAt == nil || !got.DeletedAt.Equal(deleted) {
		t.Fatalf("DeletedAt = %v, want %v", got.DeletedAt, deleted)
	}
	if strings.Contains(selectEntryByIDSQL, "deleted_at IS NULL") {
		t.Error("selectEntryByIDSQL must include soft-deleted rows")
	}
}

func TestEntryGetByExternalIDIncludesDeleted(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 10, 15, 30, 0, 0)
	deleted := utc(2026, 12, 12, 10, 0, 0, 0)
	rows := rowsFor(entryColumns)
	rows.AddRow(
		"ent_del", "trk_1", "ext-1", nil, "AAPL", "LONG",
		"5", "5", "100", now, "0",
		nil, nil, nil, nil, "OPEN", "live", nil, nil, deleted, now, now,
	)
	mock.ExpectQuery(quote(selectEntryByExternalIDSQL)).
		WithArgs("trk_1", "ext-1").
		WillReturnRows(rows)

	got, err := NewEntryRepo(db).GetByExternalID(context.Background(), "trk_1", "ext-1")
	if err != nil {
		t.Fatalf("GetByExternalID: %v", err)
	}
	if got.DeletedAt == nil {
		t.Fatal("DeletedAt = nil, want deleted row returned for 409 detection")
	}
	if i := strings.Index(selectEntryByExternalIDSQL, "WHERE"); i >= 0 &&
		strings.Contains(selectEntryByExternalIDSQL[i:], "deleted_at") {
		t.Error("GetByExternalID must not filter deleted rows")
	}
}

func TestEntryGetByExternalIDNotFound(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectQuery(quote(selectEntryByExternalIDSQL)).
		WithArgs("trk_1", "missing").
		WillReturnRows(rowsFor(entryColumns))
	_, err := NewEntryRepo(db).GetByExternalID(context.Background(), "trk_1", "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestEntryListByTrackerFilters(t *testing.T) {
	fromLocal := time.Date(2026, 12, 1, 12, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	fromUTC := fromLocal.UTC()
	to := utc(2026, 12, 20, 0, 0, 0, 0)
	base := "SELECT " + entryColumns + " FROM entries WHERE tracker_id = ? AND deleted_at IS NULL"
	order := " ORDER BY entry_time ASC, created_at ASC, id ASC"
	tests := []struct {
		name     string
		filter   EntryFilter
		wantSQL  string
		wantArgs []driver.Value
	}{
		{
			name:     "no filters",
			filter:   EntryFilter{},
			wantSQL:  base + order,
			wantArgs: []driver.Value{"trk_1"},
		},
		{
			name:     "statuses",
			filter:   EntryFilter{Statuses: []core.EntryStatus{core.EntryStatusOpen, core.EntryStatusPartiallyClosed}},
			wantSQL:  base + " AND status IN (?, ?)" + order,
			wantArgs: []driver.Value{"trk_1", "OPEN", "PARTIALLY_CLOSED"},
		},
		{
			name:     "symbol normalized",
			filter:   EntryFilter{Symbol: " aapl "},
			wantSQL:  base + " AND symbol = ?" + order,
			wantArgs: []driver.Value{"trk_1", "AAPL"},
		},
		{
			name:     "from and to",
			filter:   EntryFilter{From: &fromLocal, To: &to},
			wantSQL:  base + " AND entry_time >= ? AND entry_time <= ?" + order,
			wantArgs: []driver.Value{"trk_1", fromUTC, to},
		},
		{
			name: "all filters",
			filter: EntryFilter{
				Statuses: []core.EntryStatus{core.EntryStatusClosed},
				Symbol:   "msft",
				From:     &fromLocal,
				To:       &to,
			},
			wantSQL:  base + " AND status IN (?) AND symbol = ? AND entry_time >= ? AND entry_time <= ?" + order,
			wantArgs: []driver.Value{"trk_1", "CLOSED", "MSFT", fromUTC, to},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectQuery(quote(tc.wantSQL)).
				WithArgs(tc.wantArgs...).
				WillReturnRows(rowsFor(entryColumns))
			got, err := NewEntryRepo(db).ListByTracker(context.Background(), "trk_1", tc.filter)
			if err != nil {
				t.Fatalf("ListByTracker: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("ListByTracker = %#v, want non-nil empty slice", got)
			}
		})
	}
}

func TestEntryListOpenByTracker(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "SELECT " + entryColumns + " FROM entries " +
		"WHERE tracker_id = ? AND deleted_at IS NULL AND remaining_quantity > 0 " +
		"ORDER BY entry_time ASC, created_at ASC, id ASC"
	mock.ExpectQuery(quote(wantSQL)).WithArgs("trk_1").WillReturnRows(rowsFor(entryColumns))

	if _, err := NewEntryRepo(db).ListOpenByTracker(context.Background(), "trk_1"); err != nil {
		t.Fatalf("ListOpenByTracker: %v", err)
	}
}

func TestEntryUpdate(t *testing.T) {
	db, mock := newMock(t)
	entryTime := utc(2026, 12, 10, 15, 30, 0, 0)
	expectedSQL := "UPDATE entries SET symbol = ?, side = ?, quantity = ?, remaining_quantity = ?, entry_price = ?, " +
		"entry_time = ?, commission = ?, initial_sl = ?, initial_tp = ?, current_sl = ?, " +
		"current_tp = ?, status = ?, notes = ?, tags = ? WHERE id = ? AND deleted_at IS NULL"
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"AAPL", "LONG", "12", "4", "101.5",
		entryTime, "2", "95", "115", "99", "110",
		"PARTIALLY_CLOSED", "edited", `["a"]`, "ent_1",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewEntryRepo(db).Update(context.Background(), core.Entry{
		ID:                "ent_1",
		TrackerID:         "trk_ignored",
		ExternalID:        strPtr("ext-ignored"),
		OrderRef:          strPtr("ref-ignored"),
		Symbol:            "AAPL",
		Side:              core.SideLong,
		Quantity:          dec(t, "12"),
		RemainingQuantity: dec(t, "4"),
		EntryPrice:        dec(t, "101.5"),
		EntryTime:         entryTime,
		Commission:        dec(t, "2"),
		InitialSL:         decPtr(t, "95"),
		InitialTP:         decPtr(t, "115"),
		CurrentSL:         decPtr(t, "99"),
		CurrentTP:         decPtr(t, "110"),
		Status:            core.EntryStatusPartiallyClosed,
		Source:            core.SourceManual,
		Notes:             strPtr("edited"),
		Tags:              []string{"a"},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	setClause := updateEntrySQL[:strings.Index(updateEntrySQL, "WHERE")]
	for _, immutable := range []string{"tracker_id", "external_id", "order_ref", "source", "deleted_at"} {
		if regexp.MustCompile(`\b` + immutable + `\b`).MatchString(setClause) {
			t.Errorf("entry Update SET clause must not touch %q: %s", immutable, setClause)
		}
	}
	if !strings.Contains(updateEntrySQL, "WHERE id = ? AND deleted_at IS NULL") {
		t.Errorf("entry Update must only touch active rows: %s", updateEntrySQL)
	}
}

func TestEntryUpdateRemainingUpdatesStatusTogether(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "UPDATE entries SET remaining_quantity = ?, status = ? WHERE id = ? AND deleted_at IS NULL"
	mock.ExpectExec(quote(wantSQL)).
		WithArgs("0", "CLOSED", "ent_1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := NewEntryRepo(db).UpdateRemaining(context.Background(), "ent_1", dec(t, "0"), core.EntryStatusClosed); err != nil {
		t.Fatalf("UpdateRemaining: %v", err)
	}
}

func TestEntrySoftDelete(t *testing.T) {
	now := utc(2026, 12, 20, 10, 0, 0, 0)
	t.Run("marks active row deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteEntrySQL)).
			WithArgs(now, "ent_1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		if err := NewEntryRepo(db).SoftDelete(context.Background(), "ent_1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
	})
	t.Run("missing or already deleted", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectExec(quote(softDeleteEntrySQL)).
			WithArgs(now, "ent_1").
			WillReturnResult(sqlmock.NewResult(0, 0))
		err := NewEntryRepo(db).SoftDelete(context.Background(), "ent_1", now)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("SoftDelete error = %v, want ErrNotFound", err)
		}
	})
}

func TestEntryHistory(t *testing.T) {
	t.Run("insert", func(t *testing.T) {
		db, mock := newMock(t)
		changedAt := utc(2026, 12, 11, 9, 30, 0, 0)
		mock.ExpectExec(quote(insertEntryHistorySQL)).WithArgs(
			"hist_1", "ent_1", "SL", nil, "98.5", changedAt, "user",
		).WillReturnResult(sqlmock.NewResult(0, 1))
		err := NewEntryRepo(db).InsertHistory(context.Background(), core.EntrySLTPHistory{
			ID:        "hist_1",
			EntryID:   "ent_1",
			Field:     core.SLTPFieldSL,
			OldPrice:  nil,
			NewPrice:  decPtr(t, "98.5"),
			ChangedAt: changedAt,
			Source:    core.SLTPHistorySourceUser,
		})
		if err != nil {
			t.Fatalf("InsertHistory: %v", err)
		}
	})

	t.Run("list by entry scans nulls", func(t *testing.T) {
		db, mock := newMock(t)
		at1 := utc(2026, 12, 11, 9, 30, 0, 0)
		at2 := utc(2026, 12, 11, 10, 0, 0, 0)
		wantSQL := "SELECT " + entryHistoryColumns + " FROM entry_sl_tp_history " +
			"WHERE entry_id = ? ORDER BY changed_at ASC, id ASC"
		rows := rowsFor(entryHistoryColumns)
		rows.AddRow("hist_1", "ent_1", "SL", "95", "98.5", at1, "user")
		rows.AddRow("hist_2", "ent_1", "TP", "110", nil, at2, "framework")
		mock.ExpectQuery(quote(wantSQL)).WithArgs("ent_1").WillReturnRows(rows)

		got, err := NewEntryRepo(db).ListHistoryByEntry(context.Background(), "ent_1")
		if err != nil {
			t.Fatalf("ListHistoryByEntry: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2", len(got))
		}
		if got[0].Field != core.SLTPFieldSL || got[0].NewPrice == nil || !got[0].NewPrice.Equal(dec(t, "98.5")) {
			t.Errorf("history[0] = %+v", got[0])
		}
		if got[0].OldPrice == nil || !got[0].OldPrice.Equal(dec(t, "95")) {
			t.Errorf("history[0].OldPrice = %v", got[0].OldPrice)
		}
		if got[1].Field != core.SLTPFieldTP || got[1].NewPrice != nil || got[1].Source != core.SLTPHistorySourceFramework {
			t.Errorf("history[1] = %+v", got[1])
		}
		if !got[0].ChangedAt.Equal(at1) || !got[1].ChangedAt.Equal(at2) {
			t.Errorf("ChangedAt = %v/%v", got[0].ChangedAt, got[1].ChangedAt)
		}
	})

	t.Run("list by entries", func(t *testing.T) {
		db, mock := newMock(t)
		wantSQL := "SELECT " + entryHistoryColumns + " FROM entry_sl_tp_history " +
			"WHERE entry_id IN (?, ?) ORDER BY changed_at ASC, id ASC"
		mock.ExpectQuery(quote(wantSQL)).WithArgs("ent_1", "ent_2").
			WillReturnRows(rowsFor(entryHistoryColumns))
		got, err := NewEntryRepo(db).ListHistoryByEntries(context.Background(), []string{"ent_1", "ent_2"})
		if err != nil {
			t.Fatalf("ListHistoryByEntries: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("got = %#v, want non-nil empty slice", got)
		}
	})

	t.Run("list by empty entries does not query", func(t *testing.T) {
		db, _ := newMock(t)
		got, err := NewEntryRepo(db).ListHistoryByEntries(context.Background(), nil)
		if err != nil || len(got) != 0 {
			t.Errorf("got = %#v, %v; want empty, nil", got, err)
		}
	})
}
