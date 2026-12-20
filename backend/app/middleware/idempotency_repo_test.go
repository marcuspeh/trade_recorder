package middleware

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"

	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

func newRepoMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet sqlmock expectations: %v", err)
		}
		mock.ExpectClose()
		if err := db.Close(); err != nil {
			t.Errorf("close mock db: %v", err)
		}
	})
	return db, mock
}

func TestRepoIdempotencyStoreGet(t *testing.T) {
	db, mock := newRepoMock(t)
	created := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rows := sqlmock.NewRows([]string{"key", "method", "path", "request_hash", "status_code", "response_body", "created_at"})
	rows.AddRow("idem_1", "POST", "/api/v1/x", "hash", int64(201), []byte(`{"id":"1"}`), created)
	mock.ExpectQuery("SELECT .* FROM idempotency_keys WHERE .*").WithArgs("idem_1").WillReturnRows(rows)

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	rec, err := store.Get(context.Background(), "idem_1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.Key != "idem_1" || rec.StatusCode != 201 || string(rec.ResponseBody) != `{"id":"1"}` {
		t.Errorf("record = %+v", rec)
	}
}

func TestRepoIdempotencyStoreGetNotFound(t *testing.T) {
	db, mock := newRepoMock(t)
	mock.ExpectQuery("SELECT .* FROM idempotency_keys WHERE .*").WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	_, err := store.Get(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
	if errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("error leaks repositories.ErrNotFound: %v", err)
	}
}

func TestRepoIdempotencyStoreReserve(t *testing.T) {
	db, mock := newRepoMock(t)
	created := time.Date(2026, 12, 20, 12, 0, 0, 123000000, time.UTC)
	mock.ExpectExec("INSERT INTO idempotency_keys").
		WithArgs("idem_1", "POST", "/api/v1/x", "hash", created).
		WillReturnResult(sqlmock.NewResult(0, 1))

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	err := store.Reserve(context.Background(), models.IdempotencyKey{
		Key:         "idem_1",
		Method:      "POST",
		Path:        "/api/v1/x",
		RequestHash: "hash",
		CreatedAt:   created,
	})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
}

func TestRepoIdempotencyStoreReserveDuplicateMapsToErrDuplicateKey(t *testing.T) {
	db, mock := newRepoMock(t)
	mock.ExpectExec("INSERT INTO idempotency_keys").WillReturnError(&mysql.MySQLError{
		Number:  1062,
		Message: "Duplicate entry 'idem_1' for key 'idempotency_keys.PRIMARY'",
	})

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	err := store.Reserve(context.Background(), models.IdempotencyKey{Key: "idem_1"})
	if !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("error = %v, want ErrDuplicateKey", err)
	}
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) || myErr.Number != 1062 {
		t.Errorf("duplicate error lost original MySQL error: %v", err)
	}
}

func TestRepoIdempotencyStoreReserveOtherErrorPassesThrough(t *testing.T) {
	db, mock := newRepoMock(t)
	dbErr := &mysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
	mock.ExpectExec("INSERT INTO idempotency_keys").WillReturnError(dbErr)

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	err := store.Reserve(context.Background(), models.IdempotencyKey{Key: "idem_1"})
	if err == nil {
		t.Fatal("expected error")
	}
	if errors.Is(err, ErrDuplicateKey) {
		t.Errorf("non-duplicate error mapped to ErrDuplicateKey: %v", err)
	}
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) || myErr.Number != 1205 {
		t.Errorf("error = %v, want wrapped MySQL 1205", err)
	}
}

func TestRepoIdempotencyStoreComplete(t *testing.T) {
	created := time.Date(2026, 12, 20, 12, 0, 0, 123000000, time.UTC)
	tests := []struct {
		name        string
		body        []byte
		wantBodyArg any
	}{
		{"json body", []byte(`{"id":"1"}`), `{"id":"1"}`},
		{"nil body", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newRepoMock(t)
			mock.ExpectExec("UPDATE idempotency_keys SET status_code = .* WHERE .* AND created_at = .*").
				WithArgs(201, tc.wantBodyArg, "idem_1", created).
				WillReturnResult(sqlmock.NewResult(0, 1))

			store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
			if err := store.Complete(context.Background(), "idem_1", created, 201, tc.body); err != nil {
				t.Fatalf("Complete: %v", err)
			}
		})
	}
}

func TestRepoIdempotencyStoreRelease(t *testing.T) {
	db, mock := newRepoMock(t)
	created := time.Date(2026, 12, 20, 12, 0, 0, 123000000, time.UTC)
	mock.ExpectExec("DELETE FROM idempotency_keys").
		WithArgs("idem_1", created).
		WillReturnResult(sqlmock.NewResult(0, 1))

	store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	if err := store.Release(context.Background(), "idem_1", created); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

func TestRepoIdempotencyStoreReleaseStale(t *testing.T) {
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
			db, mock := newRepoMock(t)
			cutoff := time.Date(2026, 12, 20, 12, 0, 0, 123000000, time.UTC)
			mock.ExpectExec("DELETE FROM idempotency_keys").
				WithArgs("idem_1", cutoff).
				WillReturnResult(sqlmock.NewResult(0, tc.rows))

			store := NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
			deleted, err := store.ReleaseStale(context.Background(), "idem_1", cutoff)
			if err != nil {
				t.Fatalf("ReleaseStale: %v", err)
			}
			if deleted != tc.wantDeleted {
				t.Errorf("deleted = %v, want %v", deleted, tc.wantDeleted)
			}
		})
	}
}
