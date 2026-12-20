package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

func TestIdempotencyGet(t *testing.T) {
	db, mock := newMock(t)
	created := utc(2026, 12, 20, 12, 0, 0, 123)
	rows := rowsFor(idempotencyColumns)
	rows.AddRow(
		"idem_1", "POST", "/api/v1/trackers/k1/entries",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		int64(201), []byte(`{"id":"ent_1"}`), created,
	)
	mock.ExpectQuery(quote(selectIdempotencySQL)).WithArgs("idem_1").WillReturnRows(rows)

	got, err := NewIdempotencyRepo(db).Get(context.Background(), "idem_1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Key != "idem_1" || got.Method != "POST" || got.Path != "/api/v1/trackers/k1/entries" {
		t.Errorf("fields = %+v", got)
	}
	if got.StatusCode != 201 {
		t.Errorf("StatusCode = %d, want 201", got.StatusCode)
	}
	if string(got.ResponseBody) != `{"id":"ent_1"}` {
		t.Errorf("ResponseBody = %s", got.ResponseBody)
	}
	if !json.Valid(got.ResponseBody) {
		t.Errorf("ResponseBody is not valid JSON: %s", got.ResponseBody)
	}
	if !got.CreatedAt.Equal(created) || got.CreatedAt.Location() != timeUTC() {
		t.Errorf("CreatedAt = %v", got.CreatedAt)
	}
}

func TestIdempotencyGetNullBodyAndNotFound(t *testing.T) {
	t.Run("null body", func(t *testing.T) {
		db, mock := newMock(t)
		created := utc(2026, 12, 20, 12, 0, 0, 0)
		rows := rowsFor(idempotencyColumns)
		rows.AddRow("idem_2", "POST", "/p", "h", int64(204), nil, created)
		mock.ExpectQuery(quote(selectIdempotencySQL)).WithArgs("idem_2").WillReturnRows(rows)
		got, err := NewIdempotencyRepo(db).Get(context.Background(), "idem_2")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.ResponseBody != nil {
			t.Errorf("ResponseBody = %v, want nil", got.ResponseBody)
		}
	})
	t.Run("not found", func(t *testing.T) {
		db, mock := newMock(t)
		mock.ExpectQuery(quote(selectIdempotencySQL)).WithArgs("missing").
			WillReturnRows(rowsFor(idempotencyColumns))
		_, err := NewIdempotencyRepo(db).Get(context.Background(), "missing")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})
}

func TestIdempotencyStore(t *testing.T) {
	tests := []struct {
		name        string
		body        json.RawMessage
		wantBodyArg any
	}{
		{"json body", json.RawMessage(`{"id":"ent_1"}`), `{"id":"ent_1"}`},
		{"nil body", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			expectedSQL := "INSERT INTO idempotency_keys (`key`, method, path, request_hash, status_code, response_body) " +
				"VALUES (?, ?, ?, ?, ?, ?)"
			mock.ExpectExec(quote(expectedSQL)).WithArgs(
				"idem_1", "POST", "/api/v1/entries",
				strings.Repeat("a", 64), 201, tc.wantBodyArg,
			).WillReturnResult(sqlmock.NewResult(0, 1))

			err := NewIdempotencyRepo(db).Store(context.Background(), models.IdempotencyKey{
				Key:          "idem_1",
				Method:       "POST",
				Path:         "/api/v1/entries",
				RequestHash:  strings.Repeat("a", 64),
				StatusCode:   201,
				ResponseBody: tc.body,
			})
			if err != nil {
				t.Fatalf("Store: %v", err)
			}
		})
	}
}

func TestIdempotencyReserve(t *testing.T) {
	db, mock := newMock(t)
	expectedSQL := "INSERT INTO idempotency_keys (`key`, method, path, request_hash, status_code, response_body, created_at) " +
		"VALUES (?, ?, ?, ?, 0, NULL, ?)"
	hash := strings.Repeat("a", 64)
	created := utc(2026, 12, 20, 12, 0, 0, 123)
	mock.ExpectExec(quote(expectedSQL)).WithArgs(
		"idem_1", "POST", "/api/v1/entries", hash, created,
	).WillReturnResult(sqlmock.NewResult(0, 1))

	err := NewIdempotencyRepo(db).Reserve(context.Background(), models.IdempotencyKey{
		Key:         "idem_1",
		Method:      "POST",
		Path:        "/api/v1/entries",
		RequestHash: hash,
		CreatedAt:   created,
	})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
}

func TestIdempotencyComplete(t *testing.T) {
	tests := []struct {
		name        string
		body        json.RawMessage
		wantBodyArg any
	}{
		{"json body", json.RawMessage(`{"id":"ent_1"}`), `{"id":"ent_1"}`},
		{"nil body", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			expectedSQL := "UPDATE idempotency_keys SET status_code = ?, response_body = ? " +
				"WHERE `key` = ? AND status_code = 0 AND created_at = ?"
			created := utc(2026, 12, 20, 12, 0, 0, 123)
			mock.ExpectExec(quote(expectedSQL)).WithArgs(
				201, tc.wantBodyArg, "idem_1", created,
			).WillReturnResult(sqlmock.NewResult(0, 1))

			err := NewIdempotencyRepo(db).Complete(context.Background(), "idem_1", created, 201, tc.body)
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
		})
	}
}

func TestIdempotencyRelease(t *testing.T) {
	db, mock := newMock(t)
	expectedSQL := "DELETE FROM idempotency_keys WHERE `key` = ? AND status_code = 0 AND created_at = ?"
	created := utc(2026, 12, 20, 12, 0, 0, 123)
	mock.ExpectExec(quote(expectedSQL)).WithArgs("idem_1", created).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := NewIdempotencyRepo(db).Release(context.Background(), "idem_1", created); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

func TestIdempotencyReleaseStale(t *testing.T) {
	tests := []struct {
		name        string
		rows        int64
		wantDeleted bool
	}{
		{"deleted stale row", 1, true},
		{"no matching row", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newMock(t)
			expectedSQL := "DELETE FROM idempotency_keys WHERE `key` = ? AND status_code = 0 AND created_at <= ?"
			cutoff := utc(2026, 12, 20, 12, 0, 0, 123)
			mock.ExpectExec(quote(expectedSQL)).WithArgs("idem_1", cutoff).
				WillReturnResult(sqlmock.NewResult(0, tc.rows))

			deleted, err := NewIdempotencyRepo(db).ReleaseStale(context.Background(), "idem_1", cutoff)
			if err != nil {
				t.Fatalf("ReleaseStale: %v", err)
			}
			if deleted != tc.wantDeleted {
				t.Errorf("deleted = %v, want %v", deleted, tc.wantDeleted)
			}
		})
	}
}
