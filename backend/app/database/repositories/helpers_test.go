package repositories

import (
	"database/sql"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shopspring/decimal"
)

func newMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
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
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("sqlmock expectations after close: %v", err)
		}
	})
	return db, mock
}

// quote escapes a literal SQL string for sqlmock's default regex matcher.
// sqlmock collapses runs of whitespace before matching.
func quote(sql string) string {
	return regexp.QuoteMeta(sql)
}

// rowsFor returns an empty sqlmock result set with the columns named in a
// column-list constant.
func rowsFor(columnList string) *sqlmock.Rows {
	return sqlmock.NewRows(strings.Split(columnList, ", "))
}

func dec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func decPtr(t *testing.T, s string) *decimal.Decimal {
	t.Helper()
	d := dec(t, s)
	return &d
}

func strPtr(s string) *string {
	return &s
}

func utc(y int, mo time.Month, d, h, mi, se, ms int) time.Time {
	return time.Date(y, mo, d, h, mi, se, ms*int(time.Millisecond), time.UTC)
}

func timeUTC() *time.Location {
	return time.UTC
}
