package repositories

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestWithTxCommits(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectCommit()

	ran := false
	err := WithTx(context.Background(), db, func(tx *sql.Tx) error {
		if tx == nil {
			t.Fatal("fn received nil tx")
		}
		ran = true
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if !ran {
		t.Error("fn did not run")
	}
}

func TestWithTxRollsBackOnError(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()

	boom := errors.New("boom")
	err := WithTx(context.Background(), db, func(tx *sql.Tx) error {
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx error = %v, want %v", err, boom)
	}
}

func TestWithTxRollsBackOnPanicAndReraises(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()

	boom := errors.New("panic sentinel")
	func() {
		defer func() {
			p := recover()
			if p != boom {
				t.Errorf("recovered %v, want %v", p, boom)
			}
		}()
		_ = WithTx(context.Background(), db, func(tx *sql.Tx) error {
			panic(boom)
		})
		t.Error("panic was not re-raised")
	}()
}

func TestWithTxBeginErrorSkipsFn(t *testing.T) {
	db, mock := newMock(t)
	beginErr := errors.New("begin failed")
	mock.ExpectBegin().WillReturnError(beginErr)

	called := false
	err := WithTx(context.Background(), db, func(tx *sql.Tx) error {
		called = true
		return nil
	})
	if !errors.Is(err, beginErr) {
		t.Fatalf("WithTx error = %v, want wrapped %v", err, beginErr)
	}
	if called {
		t.Error("fn ran despite BeginTx failure")
	}
}

func TestWithTxCommitError(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	commitErr := errors.New("commit failed")
	mock.ExpectCommit().WillReturnError(commitErr)

	err := WithTx(context.Background(), db, func(tx *sql.Tx) error { return nil })
	if !errors.Is(err, commitErr) {
		t.Fatalf("WithTx error = %v, want wrapped %v", err, commitErr)
	}
}

func TestWithTrackerTxLocksRowAndRunsFn(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	started := utc(2026, 12, 1, 14, 30, 0, 0)
	lastSeen := utc(2026, 12, 20, 9, 0, 0, 0)
	created := utc(2026, 12, 1, 14, 30, 0, 123)
	rows := rowsFor(trackerColumns)
	rows.AddRow(
		"trk_1", "key_1", "live", "My Tracker", nil, "run-1", nil,
		"USD", started, nil, nil, nil, nil, int64(0), nil,
		created, created, lastSeen,
	)
	mock.ExpectQuery(quote(lockTrackerForUpdateSQL)).
		WithArgs("trk_1").
		WillReturnRows(rows)
	mock.ExpectCommit()

	var got *core.Tracker
	err := WithTrackerTx(context.Background(), db, "trk_1", func(tx *sql.Tx, tracker *core.Tracker) error {
		if tx == nil {
			t.Error("tx is nil")
		}
		got = tracker
		return nil
	})
	if err != nil {
		t.Fatalf("WithTrackerTx: %v", err)
	}
	if got == nil || got.ID != "trk_1" || got.Key != "key_1" || got.Mode != core.ModeLive {
		t.Fatalf("tracker passed to fn = %+v", got)
	}
	if !strings.Contains(lockTrackerForUpdateSQL, "FOR UPDATE") {
		t.Errorf("lock query %q does not end with FOR UPDATE", lockTrackerForUpdateSQL)
	}
}

func TestWithTrackerTxMissingTrackerReturnsNotFound(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(quote(lockTrackerForUpdateSQL)).
		WithArgs("missing").
		WillReturnRows(rowsFor(trackerColumns))
	mock.ExpectRollback()

	called := false
	err := WithTrackerTx(context.Background(), db, "missing", func(tx *sql.Tx, tracker *core.Tracker) error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("WithTrackerTx error = %v, want ErrNotFound", err)
	}
	if called {
		t.Error("fn ran despite missing tracker")
	}
}

func TestWithTrackerTxRollsBackOnFnError(t *testing.T) {
	db, mock := newMock(t)
	mock.ExpectBegin()
	now := utc(2026, 12, 20, 9, 0, 0, 0)
	rows := rowsFor(trackerColumns)
	rows.AddRow(
		"trk_1", "key_1", "backtest", "BT", nil, nil, nil, "USD", now, nil,
		nil, nil, nil, int64(0), nil, now, now, now,
	)
	mock.ExpectQuery(quote(lockTrackerForUpdateSQL)).WithArgs("trk_1").WillReturnRows(rows)
	mock.ExpectRollback()

	boom := errors.New("validation failed")
	err := WithTrackerTx(context.Background(), db, "trk_1", func(tx *sql.Tx, tracker *core.Tracker) error {
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTrackerTx error = %v, want %v", err, boom)
	}
}
