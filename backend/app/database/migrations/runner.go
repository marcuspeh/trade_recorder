package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

//go:embed *.sql
var embeddedFS embed.FS

const (
	createSchemaMigrationsSQL = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version INT NOT NULL PRIMARY KEY,
    checksum CHAR(64) NOT NULL,
    applied_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`

	selectAppliedSQL = `SELECT version, checksum FROM schema_migrations ORDER BY version`

	insertAppliedSQL = `INSERT INTO schema_migrations (version, checksum) VALUES (?, ?)`
)

var migrationFilePattern = regexp.MustCompile(`^(\d+)_[a-z0-9_]+\.sql$`)

type migration struct {
	version  int
	name     string
	sql      string
	checksum string
}

// Run applies the embedded migrations that are not yet recorded in
// schema_migrations. It returns an error without applying anything if the
// database has a recorded migration whose checksum differs from the embedded
// file, or whose version is not present in the embedded migrations. Running
// it again with no new embedded files is a no-op.
func Run(ctx context.Context, db *sql.DB) error {
	migs, err := loadMigrations(embeddedFS)
	if err != nil {
		return err
	}
	return run(ctx, sqlDB{db: db}, migs)
}

// database is the persistence seam used by the runner. Tests substitute an
// in-memory implementation so ordering, checksum verification, and idempotence
// are exercised without a live MySQL.
type database interface {
	execer
	querier
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (rows, error)
}

type rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close() error
}

// sqlDB adapts *sql.DB to database: QueryContext's *sql.Rows result is
// returned as the rows interface.
type sqlDB struct {
	db *sql.DB
}

func (s sqlDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, query, args...)
}

func (s sqlDB) QueryContext(ctx context.Context, query string, args ...any) (rows, error) {
	r, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// loadMigrations parses migration files from fsys, returning them sorted by
// ascending version.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("migrations: read embedded files: %w", err)
	}

	seen := make(map[int]string, len(entries))
	migs := make([]migration, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			return nil, fmt.Errorf("migrations: unexpected directory %q", name)
		}
		match := migrationFilePattern.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("migrations: invalid migration file name %q (want NNN_name.sql)", name)
		}
		version, err := strconv.Atoi(match[1])
		if err != nil || version < 1 {
			return nil, fmt.Errorf("migrations: invalid version in file name %q", name)
		}
		if prev, ok := seen[version]; ok {
			return nil, fmt.Errorf("migrations: duplicate version %03d in %q and %q", version, prev, name)
		}
		seen[version] = name

		content, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("migrations: read %q: %w", name, err)
		}
		script := string(content)
		if len(splitStatements(script)) == 0 {
			return nil, fmt.Errorf("migrations: %q contains no SQL statements", name)
		}
		sum := sha256.Sum256(content)
		migs = append(migs, migration{
			version:  version,
			name:     name,
			sql:      script,
			checksum: hex.EncodeToString(sum[:]),
		})
	}

	sort.Slice(migs, func(i, j int) bool { return migs[i].version < migs[j].version })
	return migs, nil
}

func run(ctx context.Context, db database, migs []migration) error {
	if _, err := db.ExecContext(ctx, createSchemaMigrationsSQL); err != nil {
		return fmt.Errorf("migrations: create schema_migrations: %w", err)
	}

	applied, err := readApplied(ctx, db)
	if err != nil {
		return err
	}

	byVersion := make(map[int]migration, len(migs))
	for _, m := range migs {
		byVersion[m.version] = m
	}

	appliedVersions := make([]int, 0, len(applied))
	for v := range applied {
		appliedVersions = append(appliedVersions, v)
	}
	sort.Ints(appliedVersions)
	for _, v := range appliedVersions {
		m, ok := byVersion[v]
		if !ok {
			return fmt.Errorf("migrations: database has applied migration version %03d, which is not in the embedded migrations", v)
		}
		if applied[v] != m.checksum {
			return fmt.Errorf("migrations: checksum mismatch for applied migration %03d (%s): database has %s, embedded file has %s",
				v, m.name, applied[v], m.checksum)
		}
	}

	for _, m := range migs {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if err := apply(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func readApplied(ctx context.Context, db querier) (map[int]string, error) {
	r, err := db.QueryContext(ctx, selectAppliedSQL)
	if err != nil {
		return nil, fmt.Errorf("migrations: read schema_migrations: %w", err)
	}

	applied := make(map[int]string)
	for r.Next() {
		var version int
		var checksum string
		if err := r.Scan(&version, &checksum); err != nil {
			r.Close()
			return nil, fmt.Errorf("migrations: scan schema_migrations: %w", err)
		}
		applied[version] = checksum
	}
	if err := r.Err(); err != nil {
		r.Close()
		return nil, fmt.Errorf("migrations: iterate schema_migrations: %w", err)
	}
	if err := r.Close(); err != nil {
		return nil, fmt.Errorf("migrations: close schema_migrations rows: %w", err)
	}
	return applied, nil
}

// apply executes one migration's statements one at a time and records it as
// applied once every statement succeeds. MySQL implicitly commits DDL, so the
// statements are deliberately not wrapped in a transaction.
func apply(ctx context.Context, db execer, m migration) error {
	for i, stmt := range splitStatements(m.sql) {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrations: apply %s (statement %d): %w", m.name, i+1, err)
		}
	}
	if _, err := db.ExecContext(ctx, insertAppliedSQL, m.version, m.checksum); err != nil {
		return fmt.Errorf("migrations: record %s as applied: %w", m.name, err)
	}
	return nil
}

// splitStatements splits a SQL script into individual statements on
// semicolons outside quoted strings, quoted identifiers, and comments.
// Comments are kept with their statement; empty statements are dropped.
func splitStatements(script string) []string {
	var stmts []string
	var buf strings.Builder
	hasCode := false
	flush := func() {
		if hasCode {
			stmts = append(stmts, strings.TrimSpace(buf.String()))
		}
		buf.Reset()
		hasCode = false
	}

	for i := 0; i < len(script); i++ {
		c := script[i]
		switch c {
		case '\'', '"', '`':
			quote := c
			hasCode = true
			buf.WriteByte(c)
			for i++; i < len(script); i++ {
				q := script[i]
				buf.WriteByte(q)
				if q == '\\' && quote != '`' && i+1 < len(script) {
					i++
					buf.WriteByte(script[i])
					continue
				}
				if q == quote {
					if i+1 < len(script) && script[i+1] == quote {
						i++
						buf.WriteByte(script[i])
						continue
					}
					break
				}
			}
		case '-':
			if i+1 < len(script) && script[i+1] == '-' {
				for i < len(script) && script[i] != '\n' {
					buf.WriteByte(script[i])
					i++
				}
				if i < len(script) {
					buf.WriteByte('\n')
				}
			} else {
				hasCode = true
				buf.WriteByte(c)
			}
		case '#':
			for i < len(script) && script[i] != '\n' {
				buf.WriteByte(script[i])
				i++
			}
			if i < len(script) {
				buf.WriteByte('\n')
			}
		case '/':
			if i+1 < len(script) && script[i+1] == '*' {
				buf.WriteString("/*")
				i += 2
				for i < len(script) {
					if script[i] == '*' && i+1 < len(script) && script[i+1] == '/' {
						buf.WriteString("*/")
						i++
						break
					}
					buf.WriteByte(script[i])
					i++
				}
			} else {
				hasCode = true
				buf.WriteByte(c)
			}
		case ';':
			flush()
		default:
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				hasCode = true
			}
			buf.WriteByte(c)
		}
	}
	flush()
	return stmts
}
