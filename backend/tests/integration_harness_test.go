package tests

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/marcuspeh/trade_recorder/backend/app/api"
	"github.com/marcuspeh/trade_recorder/backend/app/config"
	"github.com/marcuspeh/trade_recorder/backend/app/database"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Integration tests run against a real MySQL 8 database. They read
// TEST_MYSQL_DSN (documented in README) or fall back to the compose test
// service defined in backend/docker-compose.test.yml on 127.0.0.1:3307. When
// no test database is reachable every integration test skips cleanly so plain
// `go test ./...` / `make test` still passes on machines without MySQL/Docker.
const (
	testMySQLDSNEnv      = "TEST_MYSQL_DSN"
	defaultTestMySQLDSN  = "trade_tracker:trade_tracker_password@tcp(127.0.0.1:3307)/trade_tracker_test?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27"
	testDBUnavailableMsg = "integration: MySQL test database not reachable; start backend/docker-compose.test.yml or set TEST_MYSQL_DSN"
	probeTimeout         = 2 * time.Second
)

// testDataTables are the ledger/cache tables truncated between tests.
// schema_migrations is deliberately kept so migrations stay applied.
var testDataTables = []string{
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

// allTables includes schema_migrations for tests that reset to an empty schema.
var allTables = append(append([]string(nil), testDataTables...), "schema_migrations")

// testID returns a deterministic 26-character id (matching CHAR(26) ids)
// for direct repository tests where the service does not generate ULIDs.
func testID(n int) string {
	return fmt.Sprintf("01INTEGRATION%013d", n)
}

func ptrTo[T any](v T) *T {
	return &v
}

// testMySQLSettings parses TEST_MYSQL_DSN (or the compose default) into
// config.Settings so the real startup path (config.Settings.DSN →
// database.Open → embedded migrations) is exercised. The canonical DSN built
// by Settings.DSN always pins parseTime=true, loc=UTC, charset=utf8mb4 and
// time_zone='+00:00', matching production.
func testMySQLSettings(t *testing.T) config.Settings {
	t.Helper()
	dsn := os.Getenv(testMySQLDSNEnv)
	if dsn == "" {
		dsn = defaultTestMySQLDSN
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("%s: parse DSN: %v", testMySQLDSNEnv, err)
	}
	if cfg.DBName == "" {
		t.Fatalf("%s: DSN must include a test database name", testMySQLDSNEnv)
	}
	if cfg.Net != "tcp" {
		t.Fatalf("%s: only tcp DSNs are supported (got net %q)", testMySQLDSNEnv, cfg.Net)
	}
	host, portStr, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		t.Fatalf("%s: parse address %q: %v", testMySQLDSNEnv, cfg.Addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("%s: invalid port in address %q", testMySQLDSNEnv, cfg.Addr)
	}
	return config.Settings{
		MySQLHost:     host,
		MySQLPort:     port,
		MySQLUser:     cfg.User,
		MySQLPassword: cfg.Passwd,
		MySQLDatabase: cfg.DBName,
	}
}

// probeOrSkip pings the test database with a short timeout and skips the test
// when it is unreachable (no Docker/MySQL locally, CI without a service, ...).
func probeOrSkip(t *testing.T, settings config.Settings) {
	t.Helper()
	db, err := sql.Open("mysql", settings.DSN())
	if err != nil {
		t.Skipf("%s (%v)", testDBUnavailableMsg, err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("%s (%s:%d/%s: %v)", testDBUnavailableMsg,
			settings.MySQLHost, settings.MySQLPort, settings.MySQLDatabase, err)
	}
}

// openMySQLTestDB connects through database.Open (running embedded migrations)
// and truncates the data tables so each test starts isolated.
func openMySQLTestDB(t *testing.T) (config.Settings, *sql.DB) {
	t.Helper()
	settings := testMySQLSettings(t)
	probeOrSkip(t, settings)
	ctx := context.Background()
	db, err := database.Open(ctx, settings)
	if err != nil {
		t.Fatalf("open migrated test database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	if err := truncateAllTables(ctx, db); err != nil {
		t.Fatalf("reset test database: %v", err)
	}
	return settings, db
}

func truncateAllTables(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0"); err != nil {
		return fmt.Errorf("disable foreign key checks: %w", err)
	}
	for _, table := range testDataTables {
		if _, err := conn.ExecContext(ctx, "TRUNCATE TABLE `"+table+"`"); err != nil {
			_, _ = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1")
			return fmt.Errorf("truncate %s: %w", table, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1"); err != nil {
		return fmt.Errorf("re-enable foreign key checks: %w", err)
	}
	return nil
}

func dropAllTables(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0"); err != nil {
		return fmt.Errorf("disable foreign key checks: %w", err)
	}
	for _, table := range allTables {
		if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS `"+table+"`"); err != nil {
			_, _ = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1")
			return fmt.Errorf("drop %s: %w", table, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1"); err != nil {
		return fmt.Errorf("re-enable foreign key checks: %w", err)
	}
	return nil
}

func isMySQLDuplicate(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1062
}

// --- full-stack HTTP environment over MySQL ---

type mysqlEnvConfig struct {
	now         func() time.Time
	trigger     services.ValuationTrigger
	lastSession api.LastSessionProvider
}

type mysqlEnvOption func(*mysqlEnvConfig)

func withMySQLTrigger(tr services.ValuationTrigger) mysqlEnvOption {
	return func(c *mysqlEnvConfig) { c.trigger = tr }
}

func withMySQLNow(now time.Time) mysqlEnvOption {
	return func(c *mysqlEnvConfig) { c.now = func() time.Time { return now } }
}

func withMySQLLastSession(p api.LastSessionProvider) mysqlEnvOption {
	return func(c *mysqlEnvConfig) { c.lastSession = p }
}

type mysqlEnv struct {
	t        *testing.T
	settings config.Settings
	db       *sql.DB
	store    services.Store
	ledger   *services.LedgerService
	server   *httptest.Server
	client   *http.Client
}

// newMySQLEnv builds the production stack (config.Settings → database.Open →
// repositories → services.NewStore/NewLedgerService → RepoIdempotencyStore →
// api.NewRouter → httptest.Server) against the migrated test database.
func newMySQLEnv(t *testing.T, opts ...mysqlEnvOption) *mysqlEnv {
	t.Helper()
	cfg := mysqlEnvConfig{now: func() time.Time { return tNow }}
	for _, opt := range opts {
		opt(&cfg)
	}
	settings, db := openMySQLTestDB(t)
	store := services.NewStore(db)
	ledger := services.NewLedgerService(store, services.Config{
		Now:     cfg.now,
		Trigger: cfg.trigger,
		Logger:  discardLogger(),
	})
	idem := middleware.NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))
	analytics := services.NewAnalyticsService(services.NewSQLAnalyticsStore(db), services.AnalyticsServiceConfig{
		Calendar: newTestCalendar(),
		Logger:   discardLogger(),
	})
	router := api.NewRouter(api.Deps{
		Service:     ledger,
		Analytics:   analytics,
		LastSession: cfg.lastSession,
		DB:          db,
		Logger:      discardLogger(),
		Idempotency: idem,
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &mysqlEnv{
		t:        t,
		settings: settings,
		db:       db,
		store:    store,
		ledger:   ledger,
		server:   server,
		client:   server.Client(),
	}
}

func (e *mysqlEnv) request(method, path string, body any, opts ...reqOption) (*http.Response, error) {
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(b)
	case []byte:
		rdr = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.server.URL+path, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, opt := range opts {
		opt(req)
	}
	return e.client.Do(req)
}

// doNoFatal performs a real HTTP request and copies the response into a
// ResponseRecorder so the shared assertion helpers can be reused. It never
// calls t.Fatal, making it safe from concurrent goroutines.
func (e *mysqlEnv) doNoFatal(method, path string, body any, opts ...reqOption) (*httptest.ResponseRecorder, error) {
	resp, err := e.request(method, path, body, opts...)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	rec.Code = resp.StatusCode
	for k, vals := range resp.Header {
		for _, v := range vals {
			rec.Header().Add(k, v)
		}
	}
	rec.Body.Write(raw)
	return rec, nil
}

func (e *mysqlEnv) do(method, path string, body any, opts ...reqOption) *httptest.ResponseRecorder {
	e.t.Helper()
	rec, err := e.doNoFatal(method, path, body, opts...)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return rec
}

func (e *mysqlEnv) createTracker(key string) string {
	e.t.Helper()
	rec := e.do(http.MethodPut, "/api/v1/trackers/"+key, trackerUpsertBody("live", "Test Tracker"), withActor("framework"))
	assertStatus(e.t, rec, http.StatusCreated)
	return assertStringField(e.t, decodeObject(e.t, rec), "id")
}

// --- direct database assertion helpers ---

func queryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func queryString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var s sql.NullString
	if err := db.QueryRow(query, args...).Scan(&s); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	if !s.Valid {
		t.Fatalf("query %q returned NULL, want string", query)
	}
	return s.String
}

func queryDirtyFrom(t *testing.T, db *sql.DB, trackerID string) *string {
	t.Helper()
	var dirty sql.NullString
	if err := db.QueryRow(
		"SELECT DATE_FORMAT(valuation_dirty_from, '%Y-%m-%d') FROM trackers WHERE id = ?",
		trackerID,
	).Scan(&dirty); err != nil {
		t.Fatalf("query valuation_dirty_from: %v", err)
	}
	if !dirty.Valid {
		return nil
	}
	v := dirty.String
	return &v
}

func assertDirtyFrom(t *testing.T, db *sql.DB, trackerID, want string) {
	t.Helper()
	got := queryDirtyFrom(t, db, trackerID)
	if got == nil {
		t.Fatalf("valuation_dirty_from = NULL, want %s", want)
	}
	if *got != want {
		t.Fatalf("valuation_dirty_from = %s, want %s", *got, want)
	}
}

func assertDirtyFromNull(t *testing.T, db *sql.DB, trackerID string) {
	t.Helper()
	if got := queryDirtyFrom(t, db, trackerID); got != nil {
		t.Fatalf("valuation_dirty_from = %s, want NULL", *got)
	}
}

func clearDirtyFrom(t *testing.T, db *sql.DB, trackerID string) {
	t.Helper()
	if _, err := db.Exec("UPDATE trackers SET valuation_dirty_from = NULL WHERE id = ?", trackerID); err != nil {
		t.Fatalf("clear valuation_dirty_from: %v", err)
	}
}

// decodeRawJSONObject decodes a JSON column value using json.Number so numeric
// values can be compared without float rounding.
func decodeRawJSONObject(t *testing.T, raw []byte, name string) map[string]any {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("%s: empty JSON", name)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: invalid JSON %q: %v", name, raw, err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: JSON %q is not an object", name, raw)
	}
	return m
}
