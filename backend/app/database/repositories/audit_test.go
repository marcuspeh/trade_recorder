package repositories

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestAuditInsert(t *testing.T) {
	db, mock := newMock(t)
	at := utc(2026, 12, 10, 15, 30, 0, 250)
	expectedSQL := "INSERT INTO audit_log (id, tracker_id, entity_type, entity_id, action, `before`, `after`, at, actor) " +
		"VALUES (?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)), ?)"
	before := json.RawMessage(`{"id":"ent_1","price":100}`)
	after := json.RawMessage(`{"id":"ent_1","price":101}`)
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"aud_1", "trk_1", "entry", "ent_1", "UPDATE",
		string(before), string(after), at, "ui",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewAuditRepo(db).Insert(context.Background(), core.AuditLog{
		ID:         "aud_1",
		TrackerID:  "trk_1",
		EntityType: "entry",
		EntityID:   "ent_1",
		Action:     core.AuditActionUpdate,
		Before:     before,
		After:      after,
		At:         at,
		Actor:      core.ActorUI,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestAuditInsertNullSnapshotsAndZeroTime(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectExec("INSERT INTO audit_log .*").WithArgs(
		"aud_2", "trk_1", "exit", "ex_1", "CREATE",
		nil, `{"id":"ex_1"}`, nil, "framework",
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewAuditRepo(db).Insert(context.Background(), core.AuditLog{
		ID:         "aud_2",
		TrackerID:  "trk_1",
		EntityType: "exit",
		EntityID:   "ex_1",
		Action:     core.AuditActionCreate,
		Before:     nil,
		After:      json.RawMessage(`{"id":"ex_1"}`),
		Actor:      core.ActorFramework,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
}

func TestAuditListFiltersAndScan(t *testing.T) {
	at := utc(2026, 12, 10, 15, 30, 0, 250)
	base := "SELECT " + auditColumns + " FROM audit_log"
	order := " ORDER BY at ASC, id ASC"
	tests := []struct {
		name     string
		filter   AuditFilter
		wantSQL  string
		wantArgs []driver.Value
	}{
		{
			name:    "no filter",
			filter:  AuditFilter{},
			wantSQL: base + order,
		},
		{
			name:     "tracker",
			filter:   AuditFilter{TrackerID: "trk_1"},
			wantSQL:  base + " WHERE tracker_id = ?" + order,
			wantArgs: []driver.Value{"trk_1"},
		},
		{
			name:     "entity",
			filter:   AuditFilter{EntityType: "entry", EntityID: "ent_1"},
			wantSQL:  base + " WHERE entity_type = ? AND entity_id = ?" + order,
			wantArgs: []driver.Value{"entry", "ent_1"},
		},
		{
			name:     "all",
			filter:   AuditFilter{TrackerID: "trk_1", EntityType: "entry", EntityID: "ent_1"},
			wantSQL:  base + " WHERE tracker_id = ? AND entity_type = ? AND entity_id = ?" + order,
			wantArgs: []driver.Value{"trk_1", "entry", "ent_1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			rows := rowsFor(auditColumns)
			rows.AddRow(
				"aud_1", "trk_1", "entry", "ent_1", "UPDATE",
				[]byte(`{"price":100}`), []byte(`{"price":101}`), at, "ui",
			)
			rows.AddRow(
				"aud_2", "trk_1", "entry", "ent_1", "CREATE",
				nil, []byte(`{"price":101}`), at, "framework",
			)
			exp := mock.ExpectQuery(quote(tc.wantSQL)).WillReturnRows(rows)
			if len(tc.wantArgs) > 0 {
				exp.WithArgs(tc.wantArgs...)
			} else {
				exp.WithoutArgs()
			}

			got, err := NewAuditRepo(db).List(context.Background(), tc.filter)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(got) != 2 {
				t.Fatalf("len = %d, want 2", len(got))
			}
			if got[0].Action != core.AuditActionUpdate || got[0].Actor != core.ActorUI {
				t.Errorf("row 0 enums = %q/%q", got[0].Action, got[0].Actor)
			}
			if string(got[0].Before) != `{"price":100}` || string(got[0].After) != `{"price":101}` {
				t.Errorf("row 0 snapshots = %s / %s", got[0].Before, got[0].After)
			}
			if !got[0].At.Equal(at) || got[0].At.Location() != timeUTC() {
				t.Errorf("row 0 At = %v", got[0].At)
			}
			if got[1].Before != nil || string(got[1].After) != `{"price":101}` {
				t.Errorf("row 1 snapshots = %v / %s, want nil before", got[1].Before, got[1].After)
			}
		})
	}
}
