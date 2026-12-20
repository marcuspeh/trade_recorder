package services

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestSQLStoreTranslatesNotFoundToServiceSentinel(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	mock.ExpectQuery("SELECT .* FROM trackers WHERE id = \\?").
		WithArgs("missing").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM trackers WHERE id = \\? FOR UPDATE").
		WithArgs("missing").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectRollback()

	store := NewStore(db)
	if _, err := store.GetTrackerByID(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTrackerByID error = %v, want ErrNotFound", err)
	}

	called := false
	err = store.WithTrackerTx(context.Background(), "missing", func(tx Tx, tracker *core.Tracker) error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("WithTrackerTx error = %v, want ErrNotFound", err)
	}
	if called {
		t.Fatal("callback ran despite missing tracker")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sqlmock expectations: %v", err)
	}
}
