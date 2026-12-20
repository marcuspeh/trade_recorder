package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/marcuspeh/trade_recorder/backend/app/config"
	"github.com/marcuspeh/trade_recorder/backend/app/database/migrations"
)

const (
	// Pool limits sized for a single-user service: a handful of concurrent
	// HTTP requests plus the scheduler job. Connections are recycled every
	// 5 minutes so server-side idle timeouts cannot leave stale handles.
	maxOpenConns    = 10
	maxIdleConns    = 5
	connMaxLifetime = 5 * time.Minute

	// pingTimeout bounds startup connectivity checks.
	pingTimeout = 5 * time.Second
)

type openFunc func(driverName, dsn string) (*sql.DB, error)

type migrateFunc func(ctx context.Context, db *sql.DB) error

// Open opens a MySQL connection pool, verifies connectivity with a bounded
// ping, and applies the embedded migrations before returning.
//
// It returns an error if the DSN is invalid, the server is unreachable, or
// migration fails (for example because an applied migration's checksum
// changed). On any error the pool is closed. On success the caller owns the
// returned *sql.DB and must Close it during graceful shutdown. Open must run
// before the HTTP listener starts so no request sees an unmigrated schema.
func Open(ctx context.Context, settings config.Settings) (*sql.DB, error) {
	return open(ctx, settings, sql.Open, migrations.Run)
}

func open(ctx context.Context, settings config.Settings, openDB openFunc, migrate migrateFunc) (*sql.DB, error) {
	db, err := openDB("mysql", settings.DSN())
	if err != nil {
		return nil, fmt.Errorf("database: open %s:%d/%s: %w",
			settings.MySQLHost, settings.MySQLPort, settings.MySQLDatabase, err)
	}

	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	db.SetConnMaxLifetime(connMaxLifetime)

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("database: ping %s:%d/%s: %w",
			settings.MySQLHost, settings.MySQLPort, settings.MySQLDatabase, err)
	}

	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("database: migrate: %w", err)
	}

	return db, nil
}
