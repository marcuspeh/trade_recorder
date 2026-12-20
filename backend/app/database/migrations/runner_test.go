package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

type fakeResult struct{}

func (fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (fakeResult) RowsAffected() (int64, error) { return 1, nil }

type execCall struct {
	query string
	args  []any
}

type appliedRow struct {
	version  int
	checksum string
}

type fakeDB struct {
	execs    []execCall
	queries  []string
	applied  map[int]string
	queryErr error
	rowsErr  error
	scanErr  error
	closeErr error
	execHook func(query string, args []any) error
}

func newFakeDB() *fakeDB {
	return &fakeDB{applied: make(map[int]string)}
}

func (f *fakeDB) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	f.execs = append(f.execs, execCall{query: query, args: args})
	if f.execHook != nil {
		if err := f.execHook(query, args); err != nil {
			return nil, err
		}
	}
	if query == insertAppliedSQL {
		f.applied[args[0].(int)] = args[1].(string)
	}
	return fakeResult{}, nil
}

func (f *fakeDB) QueryContext(_ context.Context, query string, _ ...any) (rows, error) {
	f.queries = append(f.queries, query)
	if f.queryErr != nil {
		return nil, f.queryErr
	}
	versions := make([]int, 0, len(f.applied))
	for v := range f.applied {
		versions = append(versions, v)
	}
	sort.Ints(versions)
	rs := make([]appliedRow, 0, len(versions))
	for _, v := range versions {
		rs = append(rs, appliedRow{version: v, checksum: f.applied[v]})
	}
	return &fakeRows{rows: rs, err: f.rowsErr, scanErr: f.scanErr, closeErr: f.closeErr}, nil
}

type fakeRows struct {
	rows     []appliedRow
	idx      int
	err      error
	scanErr  error
	closeErr error
	closed   bool
}

func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fakeRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 2 {
		return errors.New("fakeRows: want 2 scan destinations")
	}
	row := r.rows[r.idx-1]
	*dest[0].(*int) = row.version
	*dest[1].(*string) = row.checksum
	return nil
}

func (r *fakeRows) Err() error { return r.err }

func (r *fakeRows) Close() error {
	r.closed = true
	return r.closeErr
}

func mustLoad(t *testing.T, files map[string]string) []migration {
	t.Helper()
	fsys := make(fstest.MapFS, len(files))
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	migs, err := loadMigrations(fsys)
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	return migs
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestLoadMigrationsOrdersByVersionAndComputesChecksums(t *testing.T) {
	files := map[string]string{
		"10_tenth.sql":  "SELECT 10;\n",
		"9_ninth.sql":   "SELECT 9;\n",
		"001_first.sql": "-- lead\nSELECT 1;\n",
	}
	migs := mustLoad(t, files)

	wantVersions := []int{1, 9, 10}
	wantNames := []string{"001_first.sql", "9_ninth.sql", "10_tenth.sql"}
	if len(migs) != len(wantVersions) {
		t.Fatalf("got %d migrations, want %d", len(migs), len(wantVersions))
	}
	for i := range wantVersions {
		if migs[i].version != wantVersions[i] {
			t.Errorf("migs[%d].version = %d, want %d", i, migs[i].version, wantVersions[i])
		}
		if migs[i].name != wantNames[i] {
			t.Errorf("migs[%d].name = %q, want %q", i, migs[i].name, wantNames[i])
		}
		if migs[i].sql != files[wantNames[i]] {
			t.Errorf("migs[%d].sql = %q, want %q", i, migs[i].sql, files[wantNames[i]])
		}
		if want := sha256Hex(files[wantNames[i]]); migs[i].checksum != want {
			t.Errorf("migs[%d].checksum = %q, want %q", i, migs[i].checksum, want)
		}
	}
}

func TestLoadMigrationsRejectsInvalidFiles(t *testing.T) {
	cases := []struct {
		name  string
		files fstest.MapFS
	}{
		{
			name:  "missing version prefix",
			files: fstest.MapFS{"create_trackers.sql": {Data: []byte("SELECT 1;")}},
		},
		{
			name:  "hyphen in name",
			files: fstest.MapFS{"001_create-trackers.sql": {Data: []byte("SELECT 1;")}},
		},
		{
			name:  "uppercase name",
			files: fstest.MapFS{"001_Create.sql": {Data: []byte("SELECT 1;")}},
		},
		{
			name:  "zero version",
			files: fstest.MapFS{"000_zero.sql": {Data: []byte("SELECT 1;")}},
		},
		{
			name:  "whitespace only",
			files: fstest.MapFS{"001_empty.sql": {Data: []byte(" \n\t")}},
		},
		{
			name:  "comment only",
			files: fstest.MapFS{"001_comment.sql": {Data: []byte("-- nothing here\n")}},
		},
		{
			name: "duplicate version",
			files: fstest.MapFS{
				"001_a.sql": {Data: []byte("SELECT 1;")},
				"1_b.sql":   {Data: []byte("SELECT 2;")},
			},
		},
		{
			name:  "directory entry",
			files: fstest.MapFS{"001_dir": {Mode: fs.ModeDir | 0o755}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadMigrations(tc.files); err == nil {
				t.Fatal("loadMigrations succeeded, want error")
			}
		})
	}
}

func TestRunAppliesPendingMigrationsInOrder(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql":  "CREATE TABLE a (id INT);\nCREATE TABLE b (id INT);\n",
		"002_second.sql": "CREATE TABLE c (id INT);\n",
	})
	db := newFakeDB()

	if err := run(context.Background(), db, migs); err != nil {
		t.Fatalf("run: %v", err)
	}

	wantQueries := []string{
		createSchemaMigrationsSQL,
		"CREATE TABLE a (id INT)",
		"CREATE TABLE b (id INT)",
		insertAppliedSQL,
		"CREATE TABLE c (id INT)",
		insertAppliedSQL,
	}
	if len(db.execs) != len(wantQueries) {
		t.Fatalf("got %d execs, want %d: %#v", len(db.execs), len(wantQueries), db.execs)
	}
	for i, want := range wantQueries {
		if db.execs[i].query != want {
			t.Errorf("exec[%d].query = %q, want %q", i, db.execs[i].query, want)
		}
	}
	if len(db.queries) != 1 || db.queries[0] != selectAppliedSQL {
		t.Errorf("queries = %v, want [%s]", db.queries, selectAppliedSQL)
	}
	if len(db.applied) != 2 {
		t.Fatalf("applied = %v, want 2 rows", db.applied)
	}
	if db.applied[1] != migs[0].checksum || db.applied[2] != migs[1].checksum {
		t.Errorf("applied = %v, want checksums %s, %s", db.applied, migs[0].checksum, migs[1].checksum)
	}
	insertArgs := db.execs[3].args
	if len(insertArgs) != 2 || insertArgs[0] != 1 || insertArgs[1] != migs[0].checksum {
		t.Errorf("insert args = %v, want [1 %s]", insertArgs, migs[0].checksum)
	}
}

func TestRunIsNoOpWhenAllApplied(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql":  "CREATE TABLE a (id INT);",
		"002_second.sql": "CREATE TABLE b (id INT);",
	})
	db := newFakeDB()
	if err := run(context.Background(), db, migs); err != nil {
		t.Fatalf("first run: %v", err)
	}

	execsBefore := len(db.execs)
	queriesBefore := len(db.queries)
	if err := run(context.Background(), db, migs); err != nil {
		t.Fatalf("second run: %v", err)
	}

	rerunExecs := db.execs[execsBefore:]
	if len(rerunExecs) != 1 || rerunExecs[0].query != createSchemaMigrationsSQL {
		t.Errorf("rerun execs = %#v, want only CREATE TABLE IF NOT EXISTS schema_migrations", rerunExecs)
	}
	if len(db.queries) != queriesBefore+1 {
		t.Errorf("rerun queries = %v, want one applied-version read", db.queries[queriesBefore:])
	}
	if len(db.applied) != 2 {
		t.Errorf("applied rows = %v, want 2", db.applied)
	}
}

func TestRunRefusesChecksumMismatch(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql":  "CREATE TABLE a (id INT);",
		"002_second.sql": "CREATE TABLE b (id INT);",
	})
	db := newFakeDB()
	db.applied[1] = strings.Repeat("0", 64)

	err := run(context.Background(), db, migs)
	if err == nil {
		t.Fatal("run succeeded, want checksum mismatch error")
	}
	for _, want := range []string{"checksum mismatch", "001", "001_first.sql"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if len(db.execs) != 1 || db.execs[0].query != createSchemaMigrationsSQL {
		t.Errorf("execs = %#v, want no migration executed", db.execs)
	}
}

func TestRunRefusesUnknownAppliedVersion(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql":  "CREATE TABLE a (id INT);",
		"002_second.sql": "CREATE TABLE b (id INT);",
	})
	db := newFakeDB()
	db.applied[1] = migs[0].checksum
	db.applied[7] = strings.Repeat("a", 64)

	err := run(context.Background(), db, migs)
	if err == nil {
		t.Fatal("run succeeded, want unknown applied version error")
	}
	for _, want := range []string{"applied migration version 007", "not in the embedded migrations"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if len(db.execs) != 1 || db.execs[0].query != createSchemaMigrationsSQL {
		t.Errorf("execs = %#v, want no migration executed", db.execs)
	}
}

func TestRunStatementFailureLeavesMigrationUnrecorded(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql":  "CREATE TABLE a (id INT);",
		"002_second.sql": "CREATE TABLE b (id INT);\nCREATE TABLE c (id INT);",
	})
	db := newFakeDB()
	boom := errors.New("boom")
	db.execHook = func(query string, _ []any) error {
		if query == "CREATE TABLE c (id INT)" {
			return boom
		}
		return nil
	}

	err := run(context.Background(), db, migs)
	if !errors.Is(err, boom) {
		t.Fatalf("run error = %v, want wrapped boom", err)
	}
	for _, want := range []string{"002_second.sql", "statement 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if _, ok := db.applied[1]; !ok {
		t.Error("migration 001 was not recorded")
	}
	if _, ok := db.applied[2]; ok {
		t.Error("migration 002 was recorded despite failure")
	}

	db.execHook = nil
	if err := run(context.Background(), db, migs); err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if db.applied[2] != migs[1].checksum {
		t.Errorf("applied[2] = %q, want %q", db.applied[2], migs[1].checksum)
	}
}

func TestRunRecordFailureReturnsError(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql": "CREATE TABLE a (id INT);",
	})
	db := newFakeDB()
	boom := errors.New("insert failed")
	db.execHook = func(query string, _ []any) error {
		if query == insertAppliedSQL {
			return boom
		}
		return nil
	}

	err := run(context.Background(), db, migs)
	if !errors.Is(err, boom) {
		t.Fatalf("run error = %v, want wrapped boom", err)
	}
	for _, want := range []string{"record", "001_first.sql"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if _, ok := db.applied[1]; ok {
		t.Error("migration 001 was recorded despite insert failure")
	}
}

func TestRunPropagatesReadErrors(t *testing.T) {
	migs := mustLoad(t, map[string]string{
		"001_first.sql": "CREATE TABLE a (id INT);",
	})

	t.Run("query error", func(t *testing.T) {
		db := newFakeDB()
		boom := errors.New("db down")
		db.queryErr = boom
		if err := run(context.Background(), db, migs); !errors.Is(err, boom) {
			t.Fatalf("run error = %v, want wrapped boom", err)
		}
	})

	t.Run("scan error", func(t *testing.T) {
		db := newFakeDB()
		db.applied[1] = migs[0].checksum
		boom := errors.New("bad row")
		db.scanErr = boom
		if err := run(context.Background(), db, migs); !errors.Is(err, boom) {
			t.Fatalf("run error = %v, want wrapped boom", err)
		}
	})

	t.Run("rows error", func(t *testing.T) {
		db := newFakeDB()
		db.applied[1] = migs[0].checksum
		boom := errors.New("stream broken")
		db.rowsErr = boom
		if err := run(context.Background(), db, migs); !errors.Is(err, boom) {
			t.Fatalf("run error = %v, want wrapped boom", err)
		}
	})
}

func TestSplitStatements(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "multiple statements",
			in:   "CREATE TABLE a (id INT);\nINSERT INTO a VALUES (1);\n",
			want: []string{"CREATE TABLE a (id INT)", "INSERT INTO a VALUES (1)"},
		},
		{
			name: "semicolon inside single quoted string",
			in:   "INSERT INTO a VALUES ('x;y');",
			want: []string{"INSERT INTO a VALUES ('x;y')"},
		},
		{
			name: "doubled quote inside string",
			in:   "INSERT INTO a VALUES ('it''s;ok');SELECT 2;",
			want: []string{"INSERT INTO a VALUES ('it''s;ok')", "SELECT 2"},
		},
		{
			name: "backslash escaped quote",
			in:   `INSERT INTO a VALUES ('a\';b');SELECT 2;`,
			want: []string{`INSERT INTO a VALUES ('a\';b')`, "SELECT 2"},
		},
		{
			name: "semicolon inside double quoted string",
			in:   `INSERT INTO a VALUES ("x;y");`,
			want: []string{`INSERT INTO a VALUES ("x;y")`},
		},
		{
			name: "semicolon inside backtick identifier",
			in:   "SELECT `weird;col` FROM t;",
			want: []string{"SELECT `weird;col` FROM t"},
		},
		{
			name: "line comment semicolon ignored",
			in:   "-- comment; with semicolon\nSELECT 1;",
			want: []string{"-- comment; with semicolon\nSELECT 1"},
		},
		{
			name: "hash comment semicolon ignored",
			in:   "# comment; with semicolon\nSELECT 1;",
			want: []string{"# comment; with semicolon\nSELECT 1"},
		},
		{
			name: "block comment semicolon ignored",
			in:   "/* block; comment */\nSELECT 1;",
			want: []string{"/* block; comment */\nSELECT 1"},
		},
		{
			name: "empty segments dropped",
			in:   ";;\nSELECT 1;;",
			want: []string{"SELECT 1"},
		},
		{
			name: "comment only yields no statements",
			in:   "-- just a comment; really\n/* and another */\n",
			want: nil,
		},
		{
			name: "dash operator is not a comment",
			in:   "SELECT 5-1;",
			want: []string{"SELECT 5-1"},
		},
		{
			name: "trailing statement without semicolon",
			in:   "SELECT 1",
			want: []string{"SELECT 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := splitStatements(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("splitStatements(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("statement[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestEmbeddedMigrationsSanity(t *testing.T) {
	migs, err := loadMigrations(embeddedFS)
	if err != nil {
		t.Fatalf("embedded migrations do not load: %v", err)
	}
	if len(migs) == 0 {
		t.Fatal("no embedded migrations")
	}

	wantTables := []string{
		"trackers",
		"entries",
		"entry_sl_tp_history",
		"exits",
		"cash_flows",
		"audit_log",
		"daily_closes",
		"tracker_daily",
		"market_days",
		"idempotency_keys",
	}
	createTable := regexp.MustCompile(`(?i)CREATE TABLE IF NOT EXISTS\s+` + "`?([a-z_]+)`?")
	found := make(map[string]bool)
	for i, m := range migs {
		if i > 0 && migs[i-1].version >= m.version {
			t.Errorf("migrations not strictly ordered: %d then %d", migs[i-1].version, m.version)
		}
		if len(m.checksum) != 64 {
			t.Errorf("%s: checksum %q is not a SHA-256 hex digest", m.name, m.checksum)
		}
		if stmts := splitStatements(m.sql); len(stmts) == 0 {
			t.Errorf("%s: contains no SQL statements", m.name)
		}
		for _, match := range createTable.FindAllStringSubmatch(m.sql, -1) {
			found[strings.ToLower(match[1])] = true
		}
	}
	for _, table := range wantTables {
		if !found[table] {
			t.Errorf("no embedded migration creates table %q", table)
		}
	}

	for _, want := range []string{"schema_migrations", "version", "checksum", "applied_at"} {
		if !strings.Contains(createSchemaMigrationsSQL, want) {
			t.Errorf("schema_migrations DDL does not mention %q", want)
		}
	}
}
