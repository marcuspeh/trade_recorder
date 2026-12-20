package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/config"
)

const stubDriverName = "database_test_stub"

func init() {
	sql.Register(stubDriverName, stubDriver{})
}

// stubDriver lets the migration-failure and success paths run against a real
// *sql.DB without a live MySQL server.
type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) { return stubConn{}, nil }

type stubConn struct{}

func (stubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("stubConn: Prepare not implemented")
}
func (stubConn) Close() error              { return nil }
func (stubConn) Begin() (driver.Tx, error) { return nil, errors.New("stubConn: Begin not implemented") }
func (stubConn) Ping(context.Context) error {
	return nil
}

func testSettings() config.Settings {
	return config.Settings{
		MySQLHost:     "127.0.0.1",
		MySQLPort:     3306,
		MySQLUser:     "trade_tracker",
		MySQLPassword: "secret",
		MySQLDatabase: "trade_tracker",
	}
}

func TestOpenRejectsBadDSN(t *testing.T) {
	settings := testSettings()
	settings.MySQLDatabase = "bad%zz"

	db, err := Open(context.Background(), settings)
	if err == nil {
		db.Close()
		t.Fatal("Open succeeded with malformed DSN, want error")
	}
	if db != nil {
		t.Error("Open returned non-nil db on bad DSN")
	}
	if !strings.Contains(err.Error(), "database: open") {
		t.Errorf("error %q does not mention open phase", err)
	}
}

func TestOpenFailsWhenPingFails(t *testing.T) {
	settings := testSettings()
	settings.MySQLHost = "127.0.0.1"
	settings.MySQLPort = 1 // nothing listens here; connection refused

	start := time.Now()
	db, err := Open(context.Background(), settings)
	elapsed := time.Since(start)
	if err == nil {
		db.Close()
		t.Fatal("Open succeeded with unreachable server, want error")
	}
	if db != nil {
		t.Error("Open returned non-nil db on ping failure")
	}
	if !strings.Contains(err.Error(), "database: ping") {
		t.Errorf("error %q does not mention ping phase", err)
	}
	if elapsed > pingTimeout {
		t.Errorf("ping took %v, want bounded by %v", elapsed, pingTimeout)
	}
}

func TestOpenPingHonoursContextDeadline(t *testing.T) {
	settings := testSettings()
	settings.MySQLPort = 1

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	db, err := Open(ctx, settings)
	if err == nil {
		db.Close()
		t.Fatal("Open succeeded with cancelled context, want error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Open took %v with 100ms context deadline", elapsed)
	}
}

func TestOpenPropagatesMigrationFailureAndClosesDB(t *testing.T) {
	var db *sql.DB
	openDB := func(name, dsn string) (*sql.DB, error) {
		if name != "mysql" {
			t.Errorf("driver name = %q, want mysql", name)
		}
		var err error
		db, err = sql.Open(stubDriverName, dsn)
		return db, err
	}
	boom := errors.New("checksum mismatch")
	migrate := func(context.Context, *sql.DB) error { return boom }

	got, err := open(context.Background(), testSettings(), openDB, migrate)
	if err == nil {
		got.Close()
		t.Fatal("open succeeded despite migration failure")
	}
	if got != nil {
		t.Error("open returned non-nil db on migration failure")
	}
	if !errors.Is(err, boom) {
		t.Errorf("error = %v, want wrapped boom", err)
	}
	if !strings.Contains(err.Error(), "database: migrate") {
		t.Errorf("error %q does not mention migrate phase", err)
	}
	if db == nil {
		t.Fatal("openDB was not called")
	}
	if err := db.PingContext(context.Background()); err == nil {
		t.Error("db was not closed after migration failure")
	}
}

func TestOpenAppliesMigrationsAndReturnsDB(t *testing.T) {
	settings := testSettings()
	var gotDSN string
	openDB := func(_, dsn string) (*sql.DB, error) {
		gotDSN = dsn
		return sql.Open(stubDriverName, dsn)
	}
	var migrated *sql.DB
	migrate := func(_ context.Context, db *sql.DB) error {
		migrated = db
		return nil
	}

	db, err := open(context.Background(), settings, openDB, migrate)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if gotDSN != settings.DSN() {
		t.Errorf("DSN passed to driver = %q, want %q", gotDSN, settings.DSN())
	}
	if migrated != db {
		t.Error("migrations ran against a different *sql.DB")
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Errorf("returned db is not usable: %v", err)
	}
	stats := db.Stats()
	if stats.MaxOpenConnections != maxOpenConns {
		t.Errorf("MaxOpenConnections = %d, want %d", stats.MaxOpenConnections, maxOpenConns)
	}
}
