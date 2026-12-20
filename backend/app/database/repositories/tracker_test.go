package repositories

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestTrackerUpsertSQLPreservesUserOwnedFields(t *testing.T) {
	updateAt := strings.Index(upsertTrackerSQL, "ON DUPLICATE KEY UPDATE")
	if updateAt < 0 {
		t.Fatal("upsertTrackerSQL has no ON DUPLICATE KEY UPDATE clause")
	}
	updateClause := upsertTrackerSQL[updateAt:]
	for _, forbidden := range []string{"notes", "tags", "archived"} {
		if strings.Contains(updateClause, forbidden) {
			t.Errorf("upsert update clause must not overwrite user-owned column %q: %s", forbidden, updateClause)
		}
	}
	for _, required := range []string{
		"mode = new.mode", "name = new.name", "strategy_name = new.strategy_name",
		"run_id = new.run_id", "broker_account = new.broker_account",
		"base_currency = new.base_currency", "started_at = new.started_at",
		"ended_at = new.ended_at", "meta = new.meta", "last_seen_at = new.last_seen_at",
	} {
		if !strings.Contains(updateClause, required) {
			t.Errorf("upsert update clause missing framework field %q", required)
		}
	}
}

func TestTrackerUpsertDefaultsAndNilFields(t *testing.T) {
	db, mock := newMock(t)
	started := utc(2026, 12, 1, 14, 30, 0, 0)
	ended := utc(2026, 12, 20, 20, 0, 0, 0)
	meta := json.RawMessage(`{"backtest":{"start":"2026-12-01"}}`)

	expectedExec := "INSERT INTO trackers (id, `key`, mode, name, strategy_name, run_id, broker_account, " +
		"base_currency, started_at, ended_at, meta, notes, tags, archived, last_seen_at) " +
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3))) AS new " +
		"ON DUPLICATE KEY UPDATE mode = new.mode, name = new.name, strategy_name = new.strategy_name, " +
		"run_id = new.run_id, broker_account = new.broker_account, base_currency = new.base_currency, " +
		"started_at = new.started_at, ended_at = new.ended_at, meta = new.meta, last_seen_at = new.last_seen_at"
	mock.ExpectExec(quote(expectedExec)).WithArgs(
		"trk_new", "strategy-a", "live", "Strategy A",
		"sma", "run-7", "DU123",
		"USD", // empty BaseCurrency falls back to the column default
		started, ended, string(meta),
		nil, nil, false,
		nil, // zero LastSeenAt falls back to the database clock
	).WillReturnResult(sqlmock.NewResult(0, 1))

	storedCreated := utc(2026, 11, 1, 0, 0, 0, 0)
	storedLastSeen := utc(2026, 12, 20, 9, 0, 0, 0)
	rows := rowsFor(trackerColumns)
	rows.AddRow(
		"trk_stored", "strategy-a", "live", "Strategy A", "sma", "run-7", "DU123",
		"USD", started, ended, []byte(meta), "user notes", []byte(`["user-tag"]`), int64(1),
		nil, storedCreated, storedCreated, storedLastSeen,
	)
	mock.ExpectQuery(quote(selectTrackerByKeySQL)).
		WithArgs("strategy-a").
		WillReturnRows(rows)

	repo := NewTrackerRepo(db)
	got, err := repo.Upsert(context.Background(), core.Tracker{
		ID:            "trk_new",
		Key:           "strategy-a",
		Mode:          core.ModeLive,
		Name:          "Strategy A",
		StrategyName:  strPtr("sma"),
		RunID:         strPtr("run-7"),
		BrokerAccount: strPtr("DU123"),
		StartedAt:     started,
		EndedAt:       &ended,
		Meta:          meta,
	})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if got.ID != "trk_stored" {
		t.Errorf("returned ID = %q, want stored ID trk_stored", got.ID)
	}
	if got.Notes == nil || *got.Notes != "user notes" {
		t.Errorf("returned Notes = %v, want preserved user notes", got.Notes)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "user-tag" {
		t.Errorf("returned Tags = %v, want preserved [user-tag]", got.Tags)
	}
	if !got.Archived {
		t.Error("returned Archived = false, want preserved true")
	}
}

func TestTrackerUpsertPassesInsertUserFields(t *testing.T) {
	db, mock := newMock(t)
	started := utc(2026, 12, 1, 14, 30, 0, 0)
	lastSeen := utc(2026, 12, 20, 9, 0, 0, 0)
	mock.ExpectExec("INSERT INTO trackers .*").
		WithArgs(
			"trk_1", "k1", "backtest", "Manual", nil,
			nil, nil, "EUR", started, nil, nil,
			"initial note", `["a","b"]`, true, lastSeen,
		).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(quote(selectTrackerByKeySQL)).WithArgs("k1").
		WillReturnRows(rowsFor(trackerColumns).AddRow(
			"trk_1", "k1", "backtest", "Manual", nil, nil, nil, "EUR", started, nil,
			nil, "initial note", []byte(`["a","b"]`), int64(1), nil, started, started, lastSeen,
		))

	_, err := NewTrackerRepo(db).Upsert(context.Background(), core.Tracker{
		ID: "trk_1", Key: "k1", Mode: core.ModeBacktest, Name: "Manual",
		BaseCurrency: "EUR", StartedAt: started, Notes: strPtr("initial note"),
		Tags: []string{"a", "b"}, Archived: true, LastSeenAt: lastSeen,
	})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
}

func TestTrackerGetByIDScan(t *testing.T) {
	db, mock := newMock(t)
	id := "trk_1"
	started := utc(2026, 12, 1, 14, 30, 0, 0)
	ended := utc(2026, 12, 20, 20, 0, 0, 0)
	created := utc(2026, 12, 1, 14, 30, 1, 250)
	updated := utc(2026, 12, 20, 9, 0, 0, 0)
	lastSeen := utc(2026, 12, 20, 8, 59, 59, 999)
	dirtyDate := utc(2026, 12, 18, 0, 0, 0, 0)
	rows := rowsFor(trackerColumns)
	rows.AddRow(
		"trk_1", "key-1", "backtest", "Backtest A", "mean-rev", "run-9", "DU999",
		"USD", started, ended, []byte(`{"params":{"n":20}}`), "my notes", []byte(`["tag1","tag2"]`), int64(1),
		dirtyDate, created, updated, lastSeen,
	)
	mock.ExpectQuery(quote(selectTrackerByIDSQL)).WithArgs(id).WillReturnRows(rows)

	got, err := NewTrackerRepo(db).GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.ID != "trk_1" || got.Key != "key-1" || got.Mode != core.ModeBacktest || got.Name != "Backtest A" {
		t.Errorf("basic fields = %+v", got)
	}
	if got.StrategyName == nil || *got.StrategyName != "mean-rev" {
		t.Errorf("StrategyName = %v", got.StrategyName)
	}
	if got.RunID == nil || *got.RunID != "run-9" {
		t.Errorf("RunID = %v", got.RunID)
	}
	if got.BrokerAccount == nil || *got.BrokerAccount != "DU999" {
		t.Errorf("BrokerAccount = %v", got.BrokerAccount)
	}
	if got.BaseCurrency != "USD" {
		t.Errorf("BaseCurrency = %q", got.BaseCurrency)
	}
	if !got.StartedAt.Equal(started) || !got.EndedAt.Equal(ended) {
		t.Errorf("StartedAt/EndedAt = %v/%v", got.StartedAt, got.EndedAt)
	}
	if got.StartedAt.Location() != time.UTC {
		t.Errorf("StartedAt location = %v, want UTC", got.StartedAt.Location())
	}
	if string(got.Meta) != `{"params":{"n":20}}` {
		t.Errorf("Meta = %s", got.Meta)
	}
	if got.Notes == nil || *got.Notes != "my notes" {
		t.Errorf("Notes = %v", got.Notes)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "tag1" || got.Tags[1] != "tag2" {
		t.Errorf("Tags = %v", got.Tags)
	}
	if !got.Archived {
		t.Error("Archived = false, want true")
	}
	if got.ValuationDirtyFrom == nil || *got.ValuationDirtyFrom != "2026-12-18" {
		t.Errorf("ValuationDirtyFrom = %v, want 2026-12-18", got.ValuationDirtyFrom)
	}
	if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) || !got.LastSeenAt.Equal(lastSeen) {
		t.Errorf("timestamps = %v / %v / %v", got.CreatedAt, got.UpdatedAt, got.LastSeenAt)
	}
}

func TestTrackerGetByIDNulls(t *testing.T) {
	db, mock := newMock(t)
	now := utc(2026, 12, 20, 9, 0, 0, 0)
	rows := rowsFor(trackerColumns)
	rows.AddRow(
		"trk_1", "k1", "live", "L", nil, nil, nil, "USD", now, nil,
		nil, nil, nil, int64(0), nil, now, now, now,
	)
	mock.ExpectQuery(quote(selectTrackerByIDSQL)).WithArgs("trk_1").WillReturnRows(rows)

	got, err := NewTrackerRepo(db).GetByID(context.Background(), "trk_1")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.StrategyName != nil || got.RunID != nil || got.BrokerAccount != nil {
		t.Errorf("nullable strings = %v/%v/%v, want nil", got.StrategyName, got.RunID, got.BrokerAccount)
	}
	if got.EndedAt != nil || got.ValuationDirtyFrom != nil {
		t.Errorf("nullable times/date = %v/%v, want nil", got.EndedAt, got.ValuationDirtyFrom)
	}
	if got.Meta != nil || got.Notes != nil || got.Tags != nil {
		t.Errorf("nullable JSON/text = %v/%v/%v, want nil", got.Meta, got.Notes, got.Tags)
	}
	if got.Archived {
		t.Error("Archived = true, want false")
	}
}

func TestTrackerGetByIDNotFound(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectQuery(quote(selectTrackerByIDSQL)).WithArgs("nope").WillReturnRows(rowsFor(trackerColumns))

	_, err := NewTrackerRepo(db).GetByID(context.Background(), "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID error = %v, want ErrNotFound", err)
	}
}

func TestTrackerUpdateUserFields(t *testing.T) {
	tests := []struct {
		name     string
		notes    *string
		tags     []string
		archived bool
		wantTags any
	}{
		{"values", strPtr("hello"), []string{"x", "y"}, true, `["x","y"]`},
		{"nil and empty", nil, nil, false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			mock.ExpectExec(quote(updateTrackerUserSQL)).
				WithArgs(tc.notes, tc.wantTags, tc.archived, "trk_1").
				WillReturnResult(sqlmock.NewResult(0, 1))
			err := NewTrackerRepo(db).UpdateUserFields(context.Background(), "trk_1", tc.notes, tc.tags, tc.archived)
			if err != nil {
				t.Fatalf("UpdateUserFields: %v", err)
			}
		})
	}
}

func TestTrackerListFilters(t *testing.T) {
	live := core.ModeLive
	backtest := core.ModeBacktest
	archived := true
	notArchived := false
	tests := []struct {
		name     string
		filter   TrackerFilter
		wantSQL  string
		wantArgs []driver.Value
	}{
		{
			name:    "no filter",
			filter:  TrackerFilter{},
			wantSQL: "SELECT " + trackerColumns + " FROM trackers ORDER BY created_at DESC, id DESC",
		},
		{
			name:     "mode",
			filter:   TrackerFilter{Mode: &live},
			wantSQL:  "SELECT " + trackerColumns + " FROM trackers WHERE mode = ? ORDER BY created_at DESC, id DESC",
			wantArgs: []driver.Value{"live"},
		},
		{
			name:     "archived",
			filter:   TrackerFilter{Archived: &archived},
			wantSQL:  "SELECT " + trackerColumns + " FROM trackers WHERE archived = ? ORDER BY created_at DESC, id DESC",
			wantArgs: []driver.Value{true},
		},
		{
			name:     "mode and archived",
			filter:   TrackerFilter{Mode: &backtest, Archived: &notArchived},
			wantSQL:  "SELECT " + trackerColumns + " FROM trackers WHERE mode = ? AND archived = ? ORDER BY created_at DESC, id DESC",
			wantArgs: []driver.Value{"backtest", false},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			exp := mock.ExpectQuery(quote(tc.wantSQL)).WillReturnRows(rowsFor(trackerColumns))
			if len(tc.wantArgs) > 0 {
				exp.WithArgs(tc.wantArgs...)
			} else {
				exp.WithoutArgs()
			}
			got, err := NewTrackerRepo(db).List(context.Background(), tc.filter)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("List = %#v, want non-nil empty slice", got)
			}
		})
	}
}

func TestTrackerSetDirtyFrom(t *testing.T) {
	db, mock := newMock(t)
	wantSQL := "UPDATE trackers SET valuation_dirty_from = LEAST(COALESCE(valuation_dirty_from, ?), ?) WHERE id = ?"
	mock.ExpectExec(quote(wantSQL)).
		WithArgs("2026-12-18", "2026-12-18", "trk_1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewTrackerRepo(db).SetDirtyFrom(context.Background(), "trk_1", "2026-12-18")
	if err != nil {
		t.Fatalf("SetDirtyFrom: %v", err)
	}
	if !strings.Contains(setDirtyFromSQL, "LEAST(COALESCE(valuation_dirty_from, ?), ?)") {
		t.Errorf("setDirtyFromSQL = %q, want LEAST(COALESCE(...)) semantics", setDirtyFromSQL)
	}
}

func TestTrackerSetDirtyFromRejectsInvalidDate(t *testing.T) {
	db, _ := newMock(t)
	err := NewTrackerRepo(db).SetDirtyFrom(context.Background(), "trk_1", "18-12-2026")
	if err == nil {
		t.Fatal("SetDirtyFrom accepted invalid date")
	}
}

func TestTrackerClearDirtyFrom(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectExec(quote(clearDirtyFromSQL)).
		WithArgs("trk_1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := NewTrackerRepo(db).ClearDirtyFrom(context.Background(), "trk_1"); err != nil {
		t.Fatalf("ClearDirtyFrom: %v", err)
	}
}
