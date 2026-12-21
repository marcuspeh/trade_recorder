package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/api"
	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
	"github.com/marcuspeh/trade_recorder/backend/internal/memstore"
)

var (
	tNow       = time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	tStarted   = time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)
	tEntryTime = time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	tExit1     = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	tExit2     = time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	tExit3     = time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 1}))
}

func fmtTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func mustDec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

// --- in-memory IdempotencyStore for tests ---

type memIdemStore struct {
	mu      sync.Mutex
	records map[string]models.IdempotencyKey
}

func newMemIdemStore() *memIdemStore {
	return &memIdemStore{records: make(map[string]models.IdempotencyKey)}
}

func (s *memIdemStore) Get(_ context.Context, key string) (*models.IdempotencyKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok {
		return nil, middleware.ErrNotFound
	}
	cp := rec
	cp.ResponseBody = append(json.RawMessage(nil), rec.ResponseBody...)
	return &cp, nil
}

func (s *memIdemStore) Reserve(_ context.Context, rec models.IdempotencyKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[rec.Key]; exists {
		return middleware.ErrDuplicateKey
	}
	s.records[rec.Key] = models.IdempotencyKey{
		Key:         rec.Key,
		Method:      rec.Method,
		Path:        rec.Path,
		RequestHash: rec.RequestHash,
		CreatedAt:   rec.CreatedAt,
	}
	return nil
}

func (s *memIdemStore) Complete(_ context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok || rec.StatusCode != 0 || !rec.CreatedAt.Equal(createdAt) {
		return nil
	}
	rec.StatusCode = statusCode
	rec.ResponseBody = append(json.RawMessage(nil), responseBody...)
	s.records[key] = rec
	return nil
}

func (s *memIdemStore) Release(_ context.Context, key string, createdAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec, ok := s.records[key]; ok && rec.StatusCode == 0 && rec.CreatedAt.Equal(createdAt) {
		delete(s.records, key)
	}
	return nil
}

func (s *memIdemStore) ReleaseStale(_ context.Context, key string, cutoff time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok || rec.StatusCode != 0 || rec.CreatedAt.After(cutoff) {
		return false, nil
	}
	delete(s.records, key)
	return true, nil
}

var _ middleware.IdempotencyStore = (*memIdemStore)(nil)

// --- daily reader and DB pinger fakes ---

type fakeDaily struct {
	mu   sync.Mutex
	rows map[string][]core.DailyRow
	err  error
}

func (f *fakeDaily) List(_ context.Context, trackerID string) ([]core.DailyRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return append([]core.DailyRow(nil), f.rows[trackerID]...), nil
}

func (f *fakeDaily) Set(trackerID string, rows ...core.DailyRow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[trackerID] = append([]core.DailyRow(nil), rows...)
}

// --- analytics test fakes ---

type testCalendar struct {
	mu       sync.Mutex
	sessions map[core.Date]clients.Session
	err      error
	calls    int
}

func newTestCalendar() *testCalendar {
	return &testCalendar{sessions: make(map[core.Date]clients.Session)}
}

func (c *testCalendar) SetSession(date core.Date, sess clients.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessions[date] = sess
}

func (c *testCalendar) SetErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *testCalendar) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *testCalendar) EnsureSessions(_ context.Context, from, to core.Date) ([]clients.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	if !from.Valid() || !to.Valid() {
		return nil, fmt.Errorf("testCalendar: invalid range %q..%q", from, to)
	}
	if from > to {
		return []clients.Session{}, nil
	}
	start, err := time.Parse(core.DateLayout, string(from))
	if err != nil {
		return nil, err
	}
	end, err := time.Parse(core.DateLayout, string(to))
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.UTC
	}
	out := make([]clients.Session, 0)
	for t := start; !t.After(end); t = t.AddDate(0, 0, 1) {
		d := core.Date(t.Format(core.DateLayout))
		if sess, ok := c.sessions[d]; ok {
			out = append(out, sess)
			continue
		}
		if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
			out = append(out, clients.Session{Date: d, Status: "weekend"})
			continue
		}
		closeUTC := time.Date(t.Year(), t.Month(), t.Day(), 16, 0, 0, 0, loc).UTC()
		out = append(out, clients.Session{
			Date:            d,
			Status:          "regular",
			IsTradingDay:    true,
			SessionCloseUTC: &closeUTC,
		})
	}
	return out, nil
}

type fakeMarks struct {
	mu    sync.Mutex
	marks map[string]core.Mark
}

func newFakeMarks() *fakeMarks {
	return &fakeMarks{marks: make(map[string]core.Mark)}
}

func (f *fakeMarks) Set(symbol string, mark core.Mark) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marks[strings.ToUpper(strings.TrimSpace(symbol))] = mark
}

func (f *fakeMarks) latest(symbols []string) map[string]core.Mark {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]core.Mark, len(symbols))
	for _, sym := range symbols {
		key := strings.ToUpper(strings.TrimSpace(sym))
		if mark, ok := f.marks[key]; ok {
			out[key] = mark
		}
	}
	return out
}

type testAnalyticsStore struct {
	store *memstore.Store
	daily *fakeDaily
	marks *fakeMarks
}

func (s *testAnalyticsStore) GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error) {
	return s.store.GetTrackerByID(ctx, id)
}

func (s *testAnalyticsStore) ListTrackers(ctx context.Context, filter services.TrackerFilter) ([]core.Tracker, error) {
	return s.store.ListTrackers(ctx, filter)
}

func (s *testAnalyticsStore) ListEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	return s.store.ListEntriesByTracker(ctx, trackerID, services.EntryFilter{})
}

func (s *testAnalyticsStore) ListExitsByTracker(ctx context.Context, trackerID string) ([]core.Exit, error) {
	entries, err := s.store.ListEntriesByTracker(ctx, trackerID, services.EntryFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]core.Exit, 0)
	for _, e := range entries {
		exits, err := s.store.ListActiveExitsByEntry(ctx, e.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, exits...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].ExitTime.Equal(out[j].ExitTime) {
			return out[i].ExitTime.Before(out[j].ExitTime)
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *testAnalyticsStore) ListDailyRows(ctx context.Context, trackerID string) ([]core.DailyRow, error) {
	return s.daily.List(ctx, trackerID)
}

func (s *testAnalyticsStore) ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	out := make([]core.EntrySLTPHistory, 0)
	for _, id := range entryIDs {
		hs, err := s.store.ListHistoryByEntry(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, hs...)
	}
	return out, nil
}

func (s *testAnalyticsStore) LatestMarks(_ context.Context, symbols []string) (map[string]core.Mark, error) {
	return s.marks.latest(symbols), nil
}

type fakePinger struct {
	mu    sync.Mutex
	err   error
	calls int
}

func (p *fakePinger) PingContext(_ context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.err
}

func (p *fakePinger) SetErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

func (p *fakePinger) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// --- test environment ---

type testEnv struct {
	t         *testing.T
	now       time.Time
	store     *memstore.Store
	svc       *services.LedgerService
	daily     *fakeDaily
	marks     *fakeMarks
	calendar  *testCalendar
	analytics *services.AnalyticsService
	pinger    *fakePinger
	idem      *memIdemStore
	router    http.Handler
}

type testEnvOption func(*api.Deps)

func withLastSession(p api.LastSessionProvider) testEnvOption {
	return func(d *api.Deps) { d.LastSession = p }
}

func newTestEnv(t *testing.T, opts ...testEnvOption) *testEnv {
	t.Helper()
	return newTestEnvWithLedger(t, nil, opts...)
}

// newTestEnvWithLedger builds a testEnv, allowing the caller to customize the
// LedgerService Config (for example to inject a ValuationTrigger) after the
// defaults are applied.
func newTestEnvWithLedger(t *testing.T, configure func(*services.Config), opts ...testEnvOption) *testEnv {
	t.Helper()
	env := &testEnv{
		t:      t,
		now:    tNow,
		daily:  &fakeDaily{rows: make(map[string][]core.DailyRow)},
		pinger: &fakePinger{},
		idem:   newMemIdemStore(),
	}
	env.store = memstore.New(func() time.Time { return env.now })
	ledgerCfg := services.Config{
		Now:    func() time.Time { return env.now },
		Logger: discardLogger(),
	}
	if configure != nil {
		configure(&ledgerCfg)
	}
	env.svc = services.NewLedgerService(env.store, ledgerCfg)
	env.marks = newFakeMarks()
	env.calendar = newTestCalendar()
	env.analytics = services.NewAnalyticsService(&testAnalyticsStore{
		store: env.store,
		daily: env.daily,
		marks: env.marks,
	}, services.AnalyticsServiceConfig{
		Calendar: env.calendar,
		Logger:   discardLogger(),
	})
	deps := api.Deps{
		Service:     env.svc,
		Analytics:   env.analytics,
		DB:          env.pinger,
		Logger:      discardLogger(),
		Idempotency: env.idem,
	}
	for _, opt := range opts {
		opt(&deps)
	}
	env.router = api.NewRouter(deps)
	return env
}

// fakeLastSession is a configurable LastSessionProvider for API tests.
type fakeLastSession struct {
	mu    sync.Mutex
	date  core.Date
	err   error
	calls int
}

func (f *fakeLastSession) LastCompletedSession(_ context.Context) (core.Date, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.date, f.err
}

func (f *fakeLastSession) Set(date core.Date, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.date, f.err = date, err
}

func (f *fakeLastSession) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeLastSession) ResetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = 0
}

type reqOption func(*http.Request)

func withActor(a string) reqOption {
	return func(r *http.Request) { r.Header.Set("X-Actor", a) }
}

func withIdemKey(k string) reqOption {
	return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) }
}

func withRequestID(id string) reqOption {
	return func(r *http.Request) { r.Header.Set("X-Request-ID", id) }
}

func (e *testEnv) do(method, path string, body any, opts ...reqOption) *httptest.ResponseRecorder {
	e.t.Helper()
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
			e.t.Fatalf("marshal request body: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

// --- response assertion helpers ---

func decodeBodyAny(t *testing.T, rec *httptest.ResponseRecorder) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode response body %q: %v", rec.Body.String(), err)
	}
	return v
}

func decodeObject(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	v := decodeBodyAny(t, rec)
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("response body is not a JSON object: %s", rec.Body.String())
	}
	return m
}

func asMap(t *testing.T, v any, name string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: expected object, got %T (%v)", name, v, v)
	}
	return m
}

func asSlice(t *testing.T, v any, name string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: expected array, got %T (%v)", name, v, v)
	}
	return s
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, want, rec.Body.String())
	}
}

func assertContentTypeJSON(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

func assertString(t *testing.T, m map[string]any, key, want string) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("field %q = %#v, want string %q", key, v, want)
	}
	if s != want {
		t.Fatalf("field %q = %q, want %q", key, s, want)
	}
}

func assertNum(t *testing.T, m map[string]any, key, want string) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("field %q = %#v, want JSON number %q", key, v, want)
	}
	if string(n) != want {
		t.Fatalf("field %q = %s, want %s", key, n, want)
	}
}

func assertBool(t *testing.T, m map[string]any, key string, want bool) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("field %q = %#v, want bool %v", key, v, want)
	}
	if b != want {
		t.Fatalf("field %q = %v, want %v", key, b, want)
	}
}

func assertNull(t *testing.T, m map[string]any, key string) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	if v != nil {
		t.Fatalf("field %q = %#v, want null", key, v)
	}
}

func assertNotNilString(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	s, ok := v.(string)
	if !ok || s == "" {
		t.Fatalf("field %q = %#v, want non-empty string", key, v)
	}
	return s
}

func assertStringField(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, m)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("field %q = %#v, want string", key, v)
	}
	return s
}

func requireErrorEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) map[string]any {
	t.Helper()
	assertStatus(t, rec, status)
	assertContentTypeJSON(t, rec)
	m := decodeObject(t, rec)
	assertString(t, m, "error", code)
	if msg, ok := m["message"].(string); !ok || msg == "" {
		t.Fatalf("error envelope message = %#v, want non-empty string", m["message"])
	}
	return m
}

func requireDetails(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	v, ok := env["details"]
	if !ok || v == nil {
		t.Fatalf("error envelope has no details: %v", env)
	}
	return asMap(t, v, "details")
}

func requireValidationError(t *testing.T, rec *httptest.ResponseRecorder, field string) map[string]any {
	t.Helper()
	env := requireErrorEnvelope(t, rec, http.StatusBadRequest, "validation_error")
	details := requireDetails(t, env)
	assertString(t, details, "field", field)
	return env
}

// --- common request builders ---

func trackerUpsertBody(mode, name string) map[string]any {
	return map[string]any{
		"mode":       mode,
		"name":       name,
		"started_at": fmtTime(tStarted),
	}
}

func (e *testEnv) createTracker(key string) string {
	e.t.Helper()
	rec := e.do(http.MethodPut, "/api/v1/trackers/"+key, trackerUpsertBody("live", "Test Tracker"), withActor("framework"))
	assertStatus(e.t, rec, http.StatusCreated)
	body := decodeObject(e.t, rec)
	return assertStringField(e.t, body, "id")
}

func entryRequestBody(symbol, side string, quantity, price any, at time.Time) map[string]any {
	return map[string]any{
		"symbol":      symbol,
		"side":        side,
		"quantity":    quantity,
		"price":       price,
		"executed_at": fmtTime(at),
	}
}
