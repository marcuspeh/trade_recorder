package clients

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// --- calendar fixture ---

var cacheTestHolidays = map[core.Date]bool{
	"2025-01-20": true, // MLK Day
	"2025-11-27": true, // Thanksgiving
}

var cacheTestEarlyCloses = map[core.Date]time.Time{
	"2025-07-03": time.Date(2025, 7, 3, 13, 0, 0, 0, newYork()),
	"2025-11-28": time.Date(2025, 11, 28, 13, 0, 0, 0, newYork()),
}

func fixtureSession(date core.Date) Session {
	t, err := time.ParseInLocation(core.DateLayout, string(date), newYork())
	if err != nil {
		return Session{Date: date, Status: "holiday"}
	}
	switch t.Weekday() {
	case time.Saturday, time.Sunday:
		return Session{Date: date, Status: "weekend"}
	}
	if cacheTestHolidays[date] {
		return Session{Date: date, Status: "holiday"}
	}
	closeT := time.Date(t.Year(), t.Month(), t.Day(), 16, 0, 0, 0, newYork())
	status := "regular"
	early := false
	if ec, ok := cacheTestEarlyCloses[date]; ok {
		closeT = ec
		status = "early_close"
		early = true
	}
	closeUTC := closeT.UTC()
	return Session{
		Date:            date,
		Status:          status,
		IsTradingDay:    true,
		IsEarlyClose:    early,
		SessionCloseUTC: &closeUTC,
	}
}

func fixtureClose(date core.Date) decimal.Decimal {
	t, _ := time.Parse(core.DateLayout, string(date))
	return decimal.NewFromInt(int64(100 + t.Day()))
}

func fixtureBars(_ string, from, to core.Date) []Bar {
	dates, err := dateRange(from, to)
	if err != nil {
		return nil
	}
	out := make([]Bar, 0, len(dates))
	for _, date := range dates {
		if !fixtureSession(date).IsTradingDay {
			continue
		}
		out = append(out, Bar{TradeDate: date, Close: fixtureClose(date), Source: "polygon"})
	}
	return out
}

// --- fake PriceSource ---

type dailyCall struct {
	symbols []string
	from    core.Date
	to      core.Date
}

type fakeSource struct {
	mu           sync.Mutex
	sessionCalls map[core.Date]int
	dailyCalls   []dailyCall
	sessionFn    func(date core.Date) (Session, error)
	dailyFn      func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error)
}

func newFakeSource() *fakeSource {
	return &fakeSource{sessionCalls: make(map[core.Date]int)}
}

func (f *fakeSource) Session(_ context.Context, date time.Time) (Session, error) {
	d := dateFromMarker(date)
	f.mu.Lock()
	f.sessionCalls[d]++
	fn := f.sessionFn
	f.mu.Unlock()
	if fn != nil {
		return fn(d)
	}
	return fixtureSession(d), nil
}

func (f *fakeSource) DailyBars(_ context.Context, symbols []string, from, to time.Time) (map[string][]Bar, map[string]error, error) {
	call := dailyCall{
		symbols: append([]string(nil), symbols...),
		from:    dateFromMarker(from),
		to:      dateFromMarker(to),
	}
	f.mu.Lock()
	f.dailyCalls = append(f.dailyCalls, call)
	fn := f.dailyFn
	f.mu.Unlock()
	if fn != nil {
		return fn(call.symbols, call.from, call.to)
	}
	return map[string][]Bar{}, map[string]error{}, nil
}

func (f *fakeSource) sessionCount(date core.Date) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionCalls[date]
}

func (f *fakeSource) totalSessionCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, n := range f.sessionCalls {
		total += n
	}
	return total
}

func (f *fakeSource) dailyCallSnapshot() []dailyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]dailyCall(nil), f.dailyCalls...)
}

func (f *fakeSource) setDailyFn(fn func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error)) {
	f.mu.Lock()
	f.dailyFn = fn
	f.mu.Unlock()
}

func (f *fakeSource) resetDailyCalls() {
	f.mu.Lock()
	f.dailyCalls = nil
	f.mu.Unlock()
}

// --- fake stores ---

type fakeDailyStore struct {
	mu            sync.Mutex
	rows          map[string]models.DailyClose
	upserts       [][]models.DailyClose
	getRangeCalls int
	getErr        error
	upsertErr     error
}

func newFakeDailyStore() *fakeDailyStore {
	return &fakeDailyStore{rows: make(map[string]models.DailyClose)}
}

func rowKey(symbol string, date core.Date) string {
	return symbol + "|" + string(date)
}

func (s *fakeDailyStore) seed(symbol string, date core.Date, close string) {
	d, err := decimal.NewFromString(close)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[rowKey(symbol, date)] = models.DailyClose{Symbol: symbol, TradeDate: date, Close: d}
}

func (s *fakeDailyStore) GetRange(_ context.Context, symbols []string, from, to core.Date) ([]models.DailyClose, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getRangeCalls++
	if s.getErr != nil {
		return nil, s.getErr
	}
	wanted := make(map[string]struct{}, len(symbols))
	for _, sym := range symbols {
		wanted[sym] = struct{}{}
	}
	out := make([]models.DailyClose, 0)
	for _, row := range s.rows {
		if _, ok := wanted[row.Symbol]; !ok {
			continue
		}
		if row.TradeDate < from || row.TradeDate > to {
			continue
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Symbol != out[j].Symbol {
			return out[i].Symbol < out[j].Symbol
		}
		return out[i].TradeDate < out[j].TradeDate
	})
	return out, nil
}

func (s *fakeDailyStore) UpsertBatch(_ context.Context, rows []models.DailyClose) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upsertErr != nil {
		return s.upsertErr
	}
	cp := append([]models.DailyClose(nil), rows...)
	s.upserts = append(s.upserts, cp)
	for _, row := range rows {
		s.rows[rowKey(row.Symbol, row.TradeDate)] = row
	}
	return nil
}

func (s *fakeDailyStore) allUpserts() []models.DailyClose {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []models.DailyClose
	for _, batch := range s.upserts {
		out = append(out, batch...)
	}
	return out
}

func (s *fakeDailyStore) storedRows() []models.DailyClose {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]models.DailyClose, 0, len(s.rows))
	for _, row := range s.rows {
		out = append(out, row)
	}
	return out
}

func (s *fakeDailyStore) has(symbol string, date core.Date) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.rows[rowKey(symbol, date)]
	return ok
}

type fakeMarketDayStore struct {
	mu        sync.Mutex
	rows      map[core.Date]models.MarketDay
	upserts   [][]models.MarketDay
	getErr    error
	upsertErr error
}

func newFakeMarketDayStore() *fakeMarketDayStore {
	return &fakeMarketDayStore{rows: make(map[core.Date]models.MarketDay)}
}

func (s *fakeMarketDayStore) Get(_ context.Context, date core.Date) (*models.MarketDay, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, s.getErr
	}
	row, ok := s.rows[date]
	if !ok {
		return nil, fmt.Errorf("market_days: %w", repositories.ErrNotFound)
	}
	cp := row
	return &cp, nil
}

func (s *fakeMarketDayStore) UpsertBatch(_ context.Context, rows []models.MarketDay) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upsertErr != nil {
		return s.upsertErr
	}
	s.upserts = append(s.upserts, append([]models.MarketDay(nil), rows...))
	for _, row := range rows {
		s.rows[row.TradeDate] = row
	}
	return nil
}

func (s *fakeMarketDayStore) allUpserts() []models.MarketDay {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []models.MarketDay
	for _, batch := range s.upserts {
		out = append(out, batch...)
	}
	return out
}

func (s *fakeMarketDayStore) has(date core.Date) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.rows[date]
	return ok
}

// --- test helpers ---

func utcMarker(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func nyTime(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, newYork())
}

func newTestCachedSource(clock time.Time, opts ...CacheOption) (*CachedSource, *fakeSource, *fakeDailyStore, *fakeMarketDayStore) {
	src := newFakeSource()
	daily := newFakeDailyStore()
	calendar := newFakeMarketDayStore()
	allOpts := []CacheOption{WithClock(func() time.Time { return clock })}
	allOpts = append(allOpts, opts...)
	return newCachedSource(src, daily, calendar, allOpts...), src, daily, calendar
}

func barDates(bars []Bar) []core.Date {
	out := make([]core.Date, len(bars))
	for i, b := range bars {
		out[i] = b.TradeDate
	}
	return out
}

func assertBars(t *testing.T, got []Bar, wantDates []core.Date) {
	t.Helper()
	gotDates := barDates(got)
	if !reflect.DeepEqual(gotDates, wantDates) {
		t.Errorf("bar dates = %v, want %v", gotDates, wantDates)
	}
	for i, b := range got {
		if !b.Close.Equal(fixtureClose(b.TradeDate)) {
			t.Errorf("bar[%d] close = %s, want %s", i, b.Close, fixtureClose(b.TradeDate))
		}
	}
}

// --- tests ---

func TestCachedSourceDailyBarsDoesNotRefetchCachedFinalBars(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0) // Friday after close
	c, src, daily, _ := newTestCachedSource(clock)
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		out := make(map[string][]Bar, len(symbols))
		for _, sym := range symbols {
			out[sym] = fixtureBars(sym, from, to)
		}
		return out, map[string]error{}, nil
	})

	ctx := context.Background()
	from := utcMarker(2025, 1, 6)
	to := utcMarker(2025, 1, 10)
	wantDates := []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"}

	bars, errs, err := c.DailyBars(ctx, []string{" aapl "}, from, to)
	if err != nil {
		t.Fatalf("DailyBars: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("per-symbol errors = %v, want none", errs)
	}
	assertBars(t, bars["AAPL"], wantDates)

	calls := src.dailyCallSnapshot()
	if len(calls) != 1 {
		t.Fatalf("daily calls = %d, want 1", len(calls))
	}
	if !reflect.DeepEqual(calls[0].symbols, []string{"AAPL"}) ||
		calls[0].from != "2025-01-06" || calls[0].to != "2025-01-10" {
		t.Errorf("daily call = %+v, want AAPL 2025-01-06..2025-01-10", calls[0])
	}

	upserts := daily.allUpserts()
	if len(upserts) != len(wantDates) {
		t.Fatalf("upserted rows = %d, want %d", len(upserts), len(wantDates))
	}
	for i, row := range upserts {
		if row.Symbol != "AAPL" || row.TradeDate != wantDates[i] {
			t.Errorf("upsert[%d] symbol/date = %s/%s, want AAPL/%s", i, row.Symbol, row.TradeDate, wantDates[i])
		}
		if !row.Close.Equal(fixtureClose(row.TradeDate)) {
			t.Errorf("upsert[%d] close = %s, want %s", i, row.Close, fixtureClose(row.TradeDate))
		}
		if !row.FetchedAt.Equal(clock.UTC()) || row.FetchedAt.Location() != time.UTC {
			t.Errorf("upsert[%d] fetched_at = %v, want %v", i, row.FetchedAt, clock.UTC())
		}
	}
	for _, date := range wantDates {
		if got := src.sessionCount(date); got != 1 {
			t.Errorf("session calls for %s = %d, want 1", date, got)
		}
	}
	sessionCallsAfterFirst := src.totalSessionCalls()

	// Second call: every bar up to the horizon is final and cached, so the
	// underlying source must not be called at all.
	src.resetDailyCalls()
	bars2, errs2, err := c.DailyBars(ctx, []string{"AAPL"}, from, to)
	if err != nil {
		t.Fatalf("second DailyBars: %v", err)
	}
	if len(errs2) != 0 {
		t.Fatalf("second per-symbol errors = %v", errs2)
	}
	if got := len(src.dailyCallSnapshot()); got != 0 {
		t.Errorf("daily calls on second run = %d, want 0", got)
	}
	if got := src.totalSessionCalls(); got != sessionCallsAfterFirst {
		t.Errorf("session calls after second run = %d, want %d (all calendar dates cached)", got, sessionCallsAfterFirst)
	}
	assertBars(t, bars2["AAPL"], wantDates)
	if got := len(daily.allUpserts()); got != len(wantDates) {
		t.Errorf("upserted rows after second run = %d, want %d", got, len(wantDates))
	}
}

func TestCachedSourceDailyBarsFetchesOnlyMissingMiddleDate(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	c, src, daily, _ := newTestCachedSource(clock)
	for _, date := range []core.Date{"2025-01-06", "2025-01-07", "2025-01-09", "2025-01-10"} {
		daily.seed("AAPL", date, fixtureClose(date).String())
	}
	fetched := decimal.RequireFromString("888.5")
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		return map[string][]Bar{
			"AAPL": {{TradeDate: "2025-01-08", Close: fetched, Source: "polygon"}},
		}, map[string]error{}, nil
	})

	bars, errs, err := c.DailyBars(context.Background(), []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if err != nil {
		t.Fatalf("DailyBars: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	calls := src.dailyCallSnapshot()
	if len(calls) != 1 {
		t.Fatalf("daily calls = %d, want 1", len(calls))
	}
	if calls[0].from != "2025-01-08" || calls[0].to != "2025-01-08" || !reflect.DeepEqual(calls[0].symbols, []string{"AAPL"}) {
		t.Errorf("daily call = %+v, want AAPL 2025-01-08..2025-01-08", calls[0])
	}
	upserts := daily.allUpserts()
	if len(upserts) != 1 {
		t.Fatalf("upserted rows = %+v, want exactly the missing date", upserts)
	}
	if upserts[0].Symbol != "AAPL" || upserts[0].TradeDate != "2025-01-08" ||
		!upserts[0].Close.Equal(fetched) || !upserts[0].FetchedAt.Equal(clock.UTC()) {
		t.Errorf("upsert row = %+v", upserts[0])
	}
	wantDates := []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"}
	if gotDates := barDates(bars["AAPL"]); !reflect.DeepEqual(gotDates, wantDates) {
		t.Fatalf("merged bar dates = %v, want %v", gotDates, wantDates)
	}
	for _, b := range bars["AAPL"] {
		if b.TradeDate == "2025-01-08" {
			if !b.Close.Equal(fetched) || b.Source != "polygon" {
				t.Errorf("merged 2025-01-08 bar = %+v", b)
			}
			continue
		}
		if !b.Close.Equal(fixtureClose(b.TradeDate)) {
			t.Errorf("cached %s close = %s, want %s", b.TradeDate, b.Close, fixtureClose(b.TradeDate))
		}
	}
}

func TestCachedSourceDailyBarsFetchesOnlyMissingSymbol(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	c, src, daily, _ := newTestCachedSource(clock)
	wantDates := []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"}
	for _, date := range wantDates {
		daily.seed("AAPL", date, fixtureClose(date).String())
	}
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		out := make(map[string][]Bar, len(symbols))
		for _, sym := range symbols {
			out[sym] = fixtureBars(sym, from, to)
		}
		return out, map[string]error{}, nil
	})

	bars, errs, err := c.DailyBars(context.Background(), []string{"aapl", " msft ", "AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if err != nil {
		t.Fatalf("DailyBars: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	calls := src.dailyCallSnapshot()
	if len(calls) != 1 {
		t.Fatalf("daily calls = %d, want 1", len(calls))
	}
	if !reflect.DeepEqual(calls[0].symbols, []string{"MSFT"}) || calls[0].from != "2025-01-06" || calls[0].to != "2025-01-10" {
		t.Errorf("daily call = %+v, want only MSFT", calls[0])
	}
	upserts := daily.allUpserts()
	if len(upserts) != len(wantDates) {
		t.Fatalf("upserts = %d, want %d", len(upserts), len(wantDates))
	}
	for _, row := range upserts {
		if row.Symbol != "MSFT" {
			t.Errorf("upsert symbol = %s, want MSFT only", row.Symbol)
		}
	}
	assertBars(t, bars["AAPL"], wantDates)
	assertBars(t, bars["MSFT"], wantDates)
}

func TestCachedSourceLastCompletedSession(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		want core.Date
	}{
		{"trading day before close", nyTime(2025, 1, 15, 15, 0), "2025-01-14"},
		{"trading day exactly at close", nyTime(2025, 1, 15, 16, 0), "2025-01-15"},
		{"trading day after close", nyTime(2025, 1, 15, 20, 0), "2025-01-15"},
		{"early close day after early close", nyTime(2025, 11, 28, 13, 1), "2025-11-28"},
		{"early close day before early close", nyTime(2025, 11, 28, 12, 59), "2025-11-26"},
		{"early close EDT before close", nyTime(2025, 7, 3, 12, 59), "2025-07-02"},
		{"early close EDT at close", nyTime(2025, 7, 3, 13, 0), "2025-07-03"},
		{"early close EDT after close", nyTime(2025, 7, 3, 13, 1), "2025-07-03"},
		{"early close EDT from UTC instant", time.Date(2025, 7, 3, 17, 0, 0, 0, time.UTC), "2025-07-03"},
		{"DST week friday before EST close", nyTime(2025, 3, 7, 15, 59), "2025-03-06"},
		{"DST week friday at EST close", nyTime(2025, 3, 7, 16, 0), "2025-03-07"},
		{"DST week monday before EDT close", nyTime(2025, 3, 10, 15, 59), "2025-03-07"},
		{"DST week monday at EDT close", nyTime(2025, 3, 10, 16, 0), "2025-03-10"},
		{"DST week monday at EDT close UTC", time.Date(2025, 3, 10, 20, 0, 0, 0, time.UTC), "2025-03-10"},
		{"weekend saturday", nyTime(2025, 1, 18, 12, 0), "2025-01-17"},
		{"weekend sunday", nyTime(2025, 1, 19, 12, 0), "2025-01-17"},
		{"holiday", nyTime(2025, 1, 20, 12, 0), "2025-01-17"},
		{"holiday after close time", nyTime(2025, 1, 20, 17, 0), "2025-01-17"},
		{"monday before close goes to friday", nyTime(2025, 1, 13, 9, 0), "2025-01-10"},
		{"UTC evening is still NY trading day after close", time.Date(2025, 1, 16, 1, 0, 0, 0, time.UTC), "2025-01-15"},
		{"UTC early morning is NY evening before close", time.Date(2025, 1, 16, 5, 30, 0, 0, time.UTC), "2025-01-15"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, src, _, _ := newTestCachedSource(tc.now)
			got, err := c.LastCompletedSession(context.Background(), tc.now)
			if err != nil {
				t.Fatalf("LastCompletedSession: %v", err)
			}
			if got != tc.want {
				t.Errorf("LastCompletedSession(%v) = %s, want %s", tc.now, got, tc.want)
			}
			// Each calendar date consulted must be fetched at most once.
			src.mu.Lock()
			counts := make(map[core.Date]int, len(src.sessionCalls))
			for d, n := range src.sessionCalls {
				counts[d] = n
			}
			src.mu.Unlock()
			for d, n := range counts {
				if n != 1 {
					t.Errorf("session source calls for %s = %d, want 1", d, n)
				}
			}

			// Zero now falls back to the injected clock.
			got2, err := c.LastCompletedSession(context.Background(), time.Time{})
			if err != nil {
				t.Fatalf("LastCompletedSession(zero): %v", err)
			}
			if got2 != tc.want {
				t.Errorf("LastCompletedSession(zero) = %s, want %s", got2, tc.want)
			}
			if total := src.totalSessionCalls(); total != len(counts) {
				t.Errorf("session source calls after repeat = %d, want %d (cached)", total, len(counts))
			}
		})
	}
}

func TestCachedSourceDailyBarsClampsHorizonAndDropsFormingBar(t *testing.T) {
	ctx := context.Background()

	t.Run("before close excludes today's forming bar", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 15, 0) // trading day before 16:00 close
		c, src, daily, _ := newTestCachedSource(clock)
		src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
			out := make(map[string][]Bar, len(symbols))
			for _, sym := range symbols {
				bars := fixtureBars(sym, from, to)
				// A forming bar for today must be filtered even if upstream
				// returns it anyway.
				bars = append(bars, Bar{
					TradeDate: "2025-01-15",
					Close:     decimal.RequireFromString("999"),
					Source:    "longbridge",
				})
				out[sym] = bars
			}
			return out, map[string]error{}, nil
		})

		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 13), utcMarker(2025, 1, 15))
		if err != nil {
			t.Fatalf("DailyBars: %v", err)
		}
		if len(errs) != 0 {
			t.Fatalf("errs = %v", errs)
		}
		calls := src.dailyCallSnapshot()
		if len(calls) != 1 || calls[0].from != "2025-01-13" || calls[0].to != "2025-01-14" {
			t.Errorf("daily calls = %+v, want clamped to 2025-01-13..2025-01-14", calls)
		}
		assertBars(t, bars["AAPL"], []core.Date{"2025-01-13", "2025-01-14"})
		if daily.has("AAPL", "2025-01-15") {
			t.Error("forming 2025-01-15 bar was stored in daily_closes")
		}
		for _, row := range daily.storedRows() {
			if row.TradeDate > "2025-01-14" {
				t.Errorf("stored row beyond horizon: %+v", row)
			}
		}
	})

	t.Run("after close includes today", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 16, 0)
		c, src, daily, _ := newTestCachedSource(clock)
		src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
			out := make(map[string][]Bar, len(symbols))
			for _, sym := range symbols {
				out[sym] = fixtureBars(sym, from, to)
			}
			return out, map[string]error{}, nil
		})

		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 13), utcMarker(2025, 1, 15))
		if err != nil {
			t.Fatalf("DailyBars: %v", err)
		}
		if len(errs) != 0 {
			t.Fatalf("errs = %v", errs)
		}
		calls := src.dailyCallSnapshot()
		if len(calls) != 1 || calls[0].to != "2025-01-15" {
			t.Errorf("daily calls = %+v, want to=2025-01-15", calls)
		}
		assertBars(t, bars["AAPL"], []core.Date{"2025-01-13", "2025-01-14", "2025-01-15"})
		if !daily.has("AAPL", "2025-01-15") {
			t.Error("completed 2025-01-15 bar was not stored")
		}
	})

	t.Run("from after horizon is empty without fetch", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 15, 0) // horizon 2025-01-14
		c, src, daily, _ := newTestCachedSource(clock)
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL", "msft"}, utcMarker(2025, 1, 15), utcMarker(2025, 1, 15))
		if err != nil {
			t.Fatalf("DailyBars: %v", err)
		}
		if errs == nil || len(errs) != 0 {
			t.Errorf("errs = %v, want empty non-nil map", errs)
		}
		if len(bars) != 2 || len(bars["AAPL"]) != 0 || len(bars["MSFT"]) != 0 {
			t.Errorf("bars = %v, want empty series for each symbol", bars)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily calls = %d, want 0", got)
		}
		if got := len(daily.allUpserts()); got != 0 {
			t.Errorf("upserts = %d, want 0", got)
		}
	})
}

func TestCachedSourceDailyBarsSkipsWeekendsAndHolidays(t *testing.T) {
	clock := nyTime(2025, 1, 21, 17, 0) // Tuesday after MLK Monday 2025-01-20
	c, src, daily, _ := newTestCachedSource(clock)
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		out := make(map[string][]Bar, len(symbols))
		for _, sym := range symbols {
			bars := fixtureBars(sym, from, to)
			// Spurious weekend/holiday bars must be ignored.
			for _, date := range []core.Date{"2025-01-18", "2025-01-19", "2025-01-20"} {
				bars = append(bars, Bar{TradeDate: date, Close: decimal.RequireFromString("1"), Source: "polygon"})
			}
			out[sym] = bars
		}
		return out, map[string]error{}, nil
	})

	from := utcMarker(2025, 1, 17)
	to := utcMarker(2025, 1, 21)
	bars, errs, err := c.DailyBars(context.Background(), []string{"AAPL"}, from, to)
	if err != nil {
		t.Fatalf("DailyBars: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	calls := src.dailyCallSnapshot()
	if len(calls) != 1 || calls[0].from != "2025-01-17" || calls[0].to != "2025-01-21" {
		t.Fatalf("daily calls = %+v, want one 2025-01-17..2025-01-21 call (Fri+Tue contiguous trading days)", calls)
	}
	assertBars(t, bars["AAPL"], []core.Date{"2025-01-17", "2025-01-21"})
	for _, row := range daily.storedRows() {
		if row.TradeDate == "2025-01-18" || row.TradeDate == "2025-01-19" || row.TradeDate == "2025-01-20" {
			t.Errorf("non-trading day row stored: %+v", row)
		}
	}

	// Repeat: no refetch, and no calendar date was ever fetched twice.
	src.resetDailyCalls()
	if _, _, err := c.DailyBars(context.Background(), []string{"AAPL"}, from, to); err != nil {
		t.Fatalf("second DailyBars: %v", err)
	}
	if got := len(src.dailyCallSnapshot()); got != 0 {
		t.Errorf("daily calls on second run = %d, want 0", got)
	}
	if got := src.totalSessionCalls(); got != 5 {
		t.Errorf("session source calls = %d, want 5 (Jan 17-21, each once)", got)
	}
	for _, date := range []core.Date{"2025-01-17", "2025-01-18", "2025-01-19", "2025-01-20", "2025-01-21"} {
		if got := src.sessionCount(date); got != 1 {
			t.Errorf("session calls for %s = %d, want 1", date, got)
		}
	}
}

func TestCachedSourceCalendarCachedAndUpserted(t *testing.T) {
	clock := nyTime(2025, 1, 15, 17, 0)
	c, src, _, calendar := newTestCachedSource(clock)
	ctx := context.Background()

	date := utcMarker(2025, 1, 15)
	for i := 0; i < 2; i++ {
		sess, err := c.Session(ctx, date)
		if err != nil {
			t.Fatalf("Session: %v", err)
		}
		if sess.Date != "2025-01-15" || !sess.IsTradingDay || sess.Status != "regular" {
			t.Errorf("Session = %+v", sess)
		}
		wantClose := time.Date(2025, 1, 15, 21, 0, 0, 0, time.UTC)
		if sess.SessionCloseUTC == nil || !sess.SessionCloseUTC.Equal(wantClose) {
			t.Errorf("SessionCloseUTC = %v, want %v", sess.SessionCloseUTC, wantClose)
		}
	}
	if got := src.sessionCount("2025-01-15"); got != 1 {
		t.Errorf("source Session calls for 2025-01-15 = %d, want 1", got)
	}

	for i := 0; i < 2; i++ {
		sessions, err := c.EnsureSessions(ctx, "2025-01-13", "2025-01-17")
		if err != nil {
			t.Fatalf("EnsureSessions: %v", err)
		}
		wantDates := []core.Date{"2025-01-13", "2025-01-14", "2025-01-15", "2025-01-16", "2025-01-17"}
		if len(sessions) != len(wantDates) {
			t.Fatalf("EnsureSessions len = %d, want %d", len(sessions), len(wantDates))
		}
		for j, sess := range sessions {
			if sess.Date != wantDates[j] || !sess.IsTradingDay {
				t.Errorf("session[%d] = %+v, want trading %s", j, sess, wantDates[j])
			}
		}
	}
	for _, d := range []core.Date{"2025-01-13", "2025-01-14", "2025-01-15", "2025-01-16", "2025-01-17"} {
		if got := src.sessionCount(d); got != 1 {
			t.Errorf("source Session calls for %s = %d, want 1", d, got)
		}
	}
	if got := src.totalSessionCalls(); got != 5 {
		t.Errorf("total source Session calls = %d, want 5", got)
	}

	// Weekend/holiday rows are cached too, and early-close is reconstructed
	// from the cached status on a cache hit.
	sessions, err := c.EnsureSessions(ctx, "2025-01-18", "2025-01-20")
	if err != nil {
		t.Fatalf("EnsureSessions weekend/holiday: %v", err)
	}
	if len(sessions) != 3 || sessions[0].Status != "weekend" || sessions[1].Status != "weekend" ||
		sessions[2].Status != "holiday" || sessions[2].IsTradingDay {
		t.Errorf("weekend/holiday sessions = %+v", sessions)
	}
	if src.sessionCount("2025-01-18") != 1 || src.sessionCount("2025-01-20") != 1 {
		t.Error("weekend/holiday sessions were not fetched once each")
	}

	early, err := c.Session(ctx, utcMarker(2025, 11, 28))
	if err != nil {
		t.Fatalf("Session early close: %v", err)
	}
	if !early.IsEarlyClose || early.Status != "early_close" || !early.IsTradingDay {
		t.Errorf("early close session = %+v", early)
	}
	earlyCached, err := c.Session(ctx, utcMarker(2025, 11, 28))
	if err != nil {
		t.Fatalf("cached Session early close: %v", err)
	}
	if !earlyCached.IsEarlyClose || earlyCached.SessionCloseUTC == nil ||
		!earlyCached.SessionCloseUTC.Equal(time.Date(2025, 11, 28, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("cached early close session = %+v", earlyCached)
	}
	if got := src.sessionCount("2025-11-28"); got != 1 {
		t.Errorf("source Session calls for early close = %d, want 1", got)
	}

	upserts := calendar.allUpserts()
	byDate := make(map[core.Date]models.MarketDay, len(upserts))
	for _, row := range upserts {
		byDate[row.TradeDate] = row
	}
	regular, ok := byDate["2025-01-15"]
	if !ok {
		t.Fatalf("market_days missing 2025-01-15 upsert; rows = %+v", upserts)
	}
	if regular.Status != "regular" || !regular.IsTradingDay ||
		regular.SessionCloseUTC == nil || !regular.SessionCloseUTC.Equal(time.Date(2025, 1, 15, 21, 0, 0, 0, time.UTC)) ||
		!regular.FetchedAt.Equal(clock.UTC()) {
		t.Errorf("market_days regular row = %+v", regular)
	}
	weekend, ok := byDate["2025-01-18"]
	if !ok || weekend.Status != "weekend" || weekend.IsTradingDay || weekend.SessionCloseUTC != nil {
		t.Errorf("market_days weekend row = %+v (ok=%v)", weekend, ok)
	}
	earlyRow, ok := byDate["2025-11-28"]
	if !ok || earlyRow.Status != "early_close" || !earlyRow.IsTradingDay || earlyRow.SessionCloseUTC == nil {
		t.Errorf("market_days early close row = %+v (ok=%v)", earlyRow, ok)
	}
}

func TestCachedSourceCalendarErrorsPropagate(t *testing.T) {
	errCalendar := errors.New("mds calendar down")
	ctx := context.Background()

	t.Run("Session returns calendar error and does not cache it", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 17, 0)
		c, src, _, calendar := newTestCachedSource(clock)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-15" {
				return Session{}, errCalendar
			}
			return fixtureSession(date), nil
		}
		if _, err := c.Session(ctx, utcMarker(2025, 1, 15)); !errors.Is(err, errCalendar) {
			t.Fatalf("Session error = %v, want errCalendar wrapped", err)
		}
		if calendar.has("2025-01-15") {
			t.Error("failed calendar fetch was cached")
		}
		if _, err := c.Session(ctx, utcMarker(2025, 1, 15)); !errors.Is(err, errCalendar) {
			t.Fatalf("second Session error = %v, want errCalendar wrapped", err)
		}
		if got := src.sessionCount("2025-01-15"); got != 2 {
			t.Errorf("source calls = %d, want 2 (failures not negatively cached)", got)
		}
	})

	t.Run("LastCompletedSession propagates calendar error", func(t *testing.T) {
		now := nyTime(2025, 1, 15, 17, 0)
		c, src, _, _ := newTestCachedSource(now)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-15" {
				return Session{}, errCalendar
			}
			return fixtureSession(date), nil
		}
		if _, err := c.LastCompletedSession(ctx, now); !errors.Is(err, errCalendar) {
			t.Fatalf("LastCompletedSession error = %v, want errCalendar wrapped", err)
		}
	})

	t.Run("EnsureSessions propagates mid-range error", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 17, 0)
		c, src, _, calendar := newTestCachedSource(clock)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-14" {
				return Session{}, errCalendar
			}
			return fixtureSession(date), nil
		}
		if _, err := c.EnsureSessions(ctx, "2025-01-13", "2025-01-15"); !errors.Is(err, errCalendar) {
			t.Fatalf("EnsureSessions error = %v, want errCalendar wrapped", err)
		}
		if calendar.has("2025-01-14") {
			t.Error("failed calendar date was cached")
		}
	})

	t.Run("DailyBars propagates horizon calendar error", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 17, 0)
		c, src, daily, _ := newTestCachedSource(clock)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-15" {
				return Session{}, errCalendar
			}
			return fixtureSession(date), nil
		}
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 13), utcMarker(2025, 1, 15))
		if !errors.Is(err, errCalendar) {
			t.Fatalf("DailyBars error = %v, want errCalendar wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily calls = %d, want 0", got)
		}
		if got := len(daily.allUpserts()); got != 0 {
			t.Errorf("daily upserts = %d, want 0", got)
		}
	})

	t.Run("DailyBars propagates range calendar error before fetching bars", func(t *testing.T) {
		clock := nyTime(2025, 1, 15, 17, 0)
		c, src, daily, _ := newTestCachedSource(clock)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-14" {
				return Session{}, errCalendar
			}
			return fixtureSession(date), nil
		}
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 13), utcMarker(2025, 1, 15))
		if !errors.Is(err, errCalendar) {
			t.Fatalf("DailyBars error = %v, want errCalendar wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily calls = %d, want 0 (calendar must succeed first)", got)
		}
		if got := len(daily.allUpserts()); got != 0 {
			t.Errorf("daily upserts = %d, want 0", got)
		}
	})
}

func TestCachedSourceDailyBarsPerSymbolErrorSurfaces(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	src := newFakeSource()
	daily := newFakeDailyStore()
	calendar := newFakeMarketDayStore()
	var captured captureHandler
	c := newCachedSource(src, daily, calendar,
		WithClock(func() time.Time { return clock }),
		WithLogger(slog.New(&captured)))
	errUpstream := errors.New("upstream returned status 502")
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		out := make(map[string][]Bar, len(symbols))
		errs := make(map[string]error)
		for _, sym := range symbols {
			if sym == "BAD" {
				errs[sym] = errUpstream
				continue
			}
			out[sym] = fixtureBars(sym, from, to)
		}
		return out, errs, nil
	})

	bars, errs, err := c.DailyBars(context.Background(), []string{"AAPL", "BAD"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if err != nil {
		t.Fatalf("DailyBars overall error = %v, want nil", err)
	}
	if !errors.Is(errs["BAD"], errUpstream) {
		t.Errorf("errs[BAD] = %v, want upstream error", errs["BAD"])
	}
	if _, ok := errs["AAPL"]; ok {
		t.Errorf("errs unexpectedly contains AAPL: %v", errs)
	}
	assertBars(t, bars["AAPL"], []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"})
	if len(bars["BAD"]) != 0 {
		t.Errorf("bars[BAD] = %v, want empty", bars["BAD"])
	}
	for _, row := range daily.allUpserts() {
		if row.Symbol == "BAD" {
			t.Errorf("failed symbol BAD was cached: %+v", row)
		}
	}

	var logged bool
	for _, rec := range captured.snapshot() {
		if rec.Level != slog.LevelWarn {
			continue
		}
		symbol := ""
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "symbol" {
				symbol = a.Value.String()
			}
			return true
		})
		if symbol == "BAD" {
			logged = true
		}
	}
	if !logged {
		t.Errorf("per-symbol error was not logged; records = %v", captured.snapshot())
	}

	// The failed symbol remains missing and is retried; cached AAPL is not.
	src.resetDailyCalls()
	_, errs2, err := c.DailyBars(context.Background(), []string{"AAPL", "BAD"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if err != nil {
		t.Fatalf("second DailyBars: %v", err)
	}
	if !errors.Is(errs2["BAD"], errUpstream) {
		t.Errorf("second errs[BAD] = %v, want upstream error", errs2["BAD"])
	}
	calls := src.dailyCallSnapshot()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].symbols, []string{"BAD"}) {
		t.Errorf("second daily calls = %+v, want only BAD retried", calls)
	}
}

func TestCachedSourceDailyBarsOverallTransportErrorPropagates(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	c, src, daily, _ := newTestCachedSource(clock)
	errTransport := errors.New("batch transport failed")
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		return nil, nil, errTransport
	})

	bars, errs, err := c.DailyBars(context.Background(), []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if !errors.Is(err, errTransport) {
		t.Fatalf("DailyBars error = %v, want errTransport wrapped", err)
	}
	if bars != nil || errs != nil {
		t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
	}
	if got := len(daily.allUpserts()); got != 0 {
		t.Errorf("upserts = %d, want 0", got)
	}
	if got := len(daily.storedRows()); got != 0 {
		t.Errorf("stored rows = %d, want 0", got)
	}

	// Retry after the transport recovers fetches and caches normally.
	src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
		out := make(map[string][]Bar, len(symbols))
		for _, sym := range symbols {
			out[sym] = fixtureBars(sym, from, to)
		}
		return out, map[string]error{}, nil
	})
	bars, errs, err = c.DailyBars(context.Background(), []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
	if err != nil {
		t.Fatalf("retry DailyBars: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("retry errs = %v", errs)
	}
	assertBars(t, bars["AAPL"], []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"})
	if got := len(src.dailyCallSnapshot()); got != 2 {
		t.Errorf("daily calls = %d, want 2", got)
	}
}

func TestCachedSourceDailyBarsStoreErrorsPropagate(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	ctx := context.Background()

	t.Run("GetRange failure", func(t *testing.T) {
		c, src, daily, _ := newTestCachedSource(clock)
		errStore := errors.New("db down")
		daily.getErr = errStore
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
		if !errors.Is(err, errStore) {
			t.Fatalf("error = %v, want store error wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil", bars, errs)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily calls = %d, want 0", got)
		}
	})

	t.Run("UpsertBatch failure", func(t *testing.T) {
		c, src, daily, _ := newTestCachedSource(clock)
		errStore := errors.New("db down")
		daily.upsertErr = errStore
		src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
			out := make(map[string][]Bar, len(symbols))
			for _, sym := range symbols {
				out[sym] = fixtureBars(sym, from, to)
			}
			return out, map[string]error{}, nil
		})
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
		if !errors.Is(err, errStore) {
			t.Fatalf("error = %v, want store error wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil", bars, errs)
		}
	})
}

func TestCachedSourceDailyBarsEdgeCases(t *testing.T) {
	clock := nyTime(2025, 1, 10, 17, 0)
	ctx := context.Background()

	t.Run("empty symbols short-circuit", func(t *testing.T) {
		c, src, daily, _ := newTestCachedSource(clock)
		bars, errs, err := c.DailyBars(ctx, []string{"", "   "}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
		if err != nil {
			t.Fatalf("DailyBars error: %v", err)
		}
		if bars == nil || len(bars) != 0 {
			t.Errorf("bars = %v, want empty non-nil map", bars)
		}
		if errs == nil || len(errs) != 0 {
			t.Errorf("errs = %v, want empty non-nil map", errs)
		}
		if src.totalSessionCalls() != 0 || len(src.dailyCallSnapshot()) != 0 {
			t.Errorf("source was called for empty symbols")
		}
		if daily.getRangeCalls != 0 {
			t.Errorf("store was queried for empty symbols")
		}
	})

	t.Run("from after to is empty", func(t *testing.T) {
		c, src, daily, _ := newTestCachedSource(clock)
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 10), utcMarker(2025, 1, 9))
		if err != nil {
			t.Fatalf("DailyBars error: %v", err)
		}
		if len(bars) != 1 || len(bars["AAPL"]) != 0 {
			t.Errorf("bars = %v, want AAPL empty", bars)
		}
		if errs == nil || len(errs) != 0 {
			t.Errorf("errs = %v, want empty non-nil map", errs)
		}
		if len(src.dailyCallSnapshot()) != 0 || len(daily.allUpserts()) != 0 {
			t.Error("source or store changed for inverted range")
		}
	})

	t.Run("range with only non-trading days makes no fetch", func(t *testing.T) {
		c, src, daily, _ := newTestCachedSource(clock)
		// 2025-01-18 sat, 2025-01-19 sun, 2025-01-20 MLK holiday.
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 18), utcMarker(2025, 1, 20))
		if err != nil {
			t.Fatalf("DailyBars error: %v", err)
		}
		if len(bars["AAPL"]) != 0 || len(errs) != 0 {
			t.Errorf("bars/errs = %v/%v, want empty", bars, errs)
		}
		if len(src.dailyCallSnapshot()) != 0 {
			t.Error("source DailyBars called for a weekend/holiday-only range")
		}
		if len(daily.allUpserts()) != 0 {
			t.Error("store upserted for a weekend/holiday-only range")
		}
	})

	t.Run("EnsureSessions rejects invalid dates", func(t *testing.T) {
		c, _, _, _ := newTestCachedSource(clock)
		if _, err := c.EnsureSessions(ctx, "2025/01/02", "2025-01-03"); err == nil {
			t.Error("EnsureSessions accepted invalid from date")
		}
		if _, err := c.EnsureSessions(ctx, "2025-01-02", "bad"); err == nil {
			t.Error("EnsureSessions accepted invalid to date")
		}
		if got, err := c.EnsureSessions(ctx, "2025-01-03", "2025-01-02"); err != nil || len(got) != 0 {
			t.Errorf("EnsureSessions(from > to) = %v, %v; want empty, nil", got, err)
		}
	})
}

func TestCachedSourceLastCompletedSessionErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("trading day with nil session close from source", func(t *testing.T) {
		now := nyTime(2025, 1, 15, 17, 0)
		c, src, _, _ := newTestCachedSource(now)
		src.sessionFn = func(date core.Date) (Session, error) {
			if date == "2025-01-15" {
				return Session{Date: date, Status: "regular", IsTradingDay: true}, nil
			}
			return fixtureSession(date), nil
		}
		_, err := c.LastCompletedSession(ctx, now)
		if err == nil || !strings.Contains(err.Error(), "no session close") {
			t.Fatalf("LastCompletedSession error = %v, want no session close error", err)
		}
	})

	t.Run("cached trading day with nil session close", func(t *testing.T) {
		now := nyTime(2025, 1, 15, 17, 0)
		c, src, _, calendar := newTestCachedSource(now)
		calendar.rows["2025-01-15"] = models.MarketDay{
			TradeDate:    "2025-01-15",
			Status:       "regular",
			IsTradingDay: true,
		}
		_, err := c.LastCompletedSession(ctx, now)
		if err == nil || !strings.Contains(err.Error(), "no session close") {
			t.Fatalf("LastCompletedSession error = %v, want no session close error", err)
		}
		if got := src.totalSessionCalls(); got != 0 {
			t.Errorf("source Session calls = %d, want 0 (cache hit)", got)
		}
	})

	t.Run("lookback cap exhausted", func(t *testing.T) {
		now := nyTime(2025, 1, 15, 17, 0)
		c, src, _, _ := newTestCachedSource(now)
		src.sessionFn = func(date core.Date) (Session, error) {
			return Session{Date: date, Status: "holiday"}, nil
		}
		_, err := c.LastCompletedSession(ctx, now)
		if err == nil || !strings.Contains(err.Error(), "no trading day found") {
			t.Fatalf("LastCompletedSession error = %v, want lookback exhaustion error", err)
		}
		if got, want := src.totalSessionCalls(), maxHorizonLookback+1; got != want {
			t.Errorf("source Session calls = %d, want %d (today + %d lookback days)", got, want, maxHorizonLookback)
		}
	})
}

func TestCachedSourceCalendarStoreErrorsPropagate(t *testing.T) {
	ctx := context.Background()
	errStore := errors.New("db down")

	t.Run("Get failure", func(t *testing.T) {
		clock := nyTime(2025, 1, 10, 17, 0)
		c, src, daily, calendar := newTestCachedSource(clock)
		calendar.getErr = errStore

		if _, err := c.Session(ctx, utcMarker(2025, 1, 10)); !errors.Is(err, errStore) {
			t.Errorf("Session error = %v, want store error wrapped", err)
		}
		if _, err := c.EnsureSessions(ctx, "2025-01-09", "2025-01-10"); !errors.Is(err, errStore) {
			t.Errorf("EnsureSessions error = %v, want store error wrapped", err)
		}
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 9), utcMarker(2025, 1, 10))
		if !errors.Is(err, errStore) {
			t.Errorf("DailyBars error = %v, want store error wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
		}
		if got := src.totalSessionCalls(); got != 0 {
			t.Errorf("source Session calls = %d, want 0 (store failed first)", got)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily source calls = %d, want 0", got)
		}
		if got := len(daily.allUpserts()); got != 0 {
			t.Errorf("daily upserts = %d, want 0", got)
		}
	})

	t.Run("UpsertBatch failure", func(t *testing.T) {
		clock := nyTime(2025, 1, 10, 17, 0)
		c, src, daily, calendar := newTestCachedSource(clock)
		calendar.upsertErr = errStore

		if _, err := c.Session(ctx, utcMarker(2025, 1, 10)); !errors.Is(err, errStore) {
			t.Errorf("Session error = %v, want store error wrapped", err)
		}
		if _, err := c.EnsureSessions(ctx, "2025-01-09", "2025-01-10"); !errors.Is(err, errStore) {
			t.Errorf("EnsureSessions error = %v, want store error wrapped", err)
		}
		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 9), utcMarker(2025, 1, 10))
		if !errors.Is(err, errStore) {
			t.Errorf("DailyBars error = %v, want store error wrapped", err)
		}
		if bars != nil || errs != nil {
			t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
		}
		if got := len(src.dailyCallSnapshot()); got != 0 {
			t.Errorf("daily source calls = %d, want 0 (calendar caching failed first)", got)
		}
		if got := len(daily.allUpserts()); got != 0 {
			t.Errorf("daily upserts = %d, want 0", got)
		}
	})
}

func TestCachedSourceDailyBarsGroupsMissingRanges(t *testing.T) {
	ctx := context.Background()

	t.Run("one symbol two disjoint gaps makes two narrow calls", func(t *testing.T) {
		clock := nyTime(2025, 1, 10, 17, 0)
		c, src, daily, _ := newTestCachedSource(clock)
		for _, date := range []core.Date{"2025-01-06", "2025-01-08", "2025-01-10"} {
			daily.seed("AAPL", date, fixtureClose(date).String())
		}
		src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
			out := make(map[string][]Bar, len(symbols))
			for _, sym := range symbols {
				out[sym] = fixtureBars(sym, from, to)
			}
			return out, map[string]error{}, nil
		})

		bars, errs, err := c.DailyBars(ctx, []string{"AAPL"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
		if err != nil {
			t.Fatalf("DailyBars: %v", err)
		}
		if len(errs) != 0 {
			t.Fatalf("errs = %v", errs)
		}
		calls := src.dailyCallSnapshot()
		if len(calls) != 2 {
			t.Fatalf("daily calls = %+v, want 2 narrow calls", calls)
		}
		if calls[0].from != "2025-01-07" || calls[0].to != "2025-01-07" || !reflect.DeepEqual(calls[0].symbols, []string{"AAPL"}) {
			t.Errorf("call[0] = %+v, want AAPL 2025-01-07..2025-01-07", calls[0])
		}
		if calls[1].from != "2025-01-09" || calls[1].to != "2025-01-09" || !reflect.DeepEqual(calls[1].symbols, []string{"AAPL"}) {
			t.Errorf("call[1] = %+v, want AAPL 2025-01-09..2025-01-09", calls[1])
		}
		assertBars(t, bars["AAPL"], []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"})
		upserts := daily.allUpserts()
		if len(upserts) != 2 || upserts[0].TradeDate != "2025-01-07" || upserts[1].TradeDate != "2025-01-09" {
			t.Errorf("upserts = %+v, want only 2025-01-07 and 2025-01-09", upserts)
		}
	})

	t.Run("two symbols sharing the same missing range make one batched call", func(t *testing.T) {
		clock := nyTime(2025, 1, 10, 17, 0)
		c, src, daily, _ := newTestCachedSource(clock)
		for _, sym := range []string{"AAPL", "MSFT"} {
			for _, date := range []core.Date{"2025-01-06", "2025-01-07", "2025-01-09", "2025-01-10"} {
				daily.seed(sym, date, fixtureClose(date).String())
			}
		}
		src.setDailyFn(func(symbols []string, from, to core.Date) (map[string][]Bar, map[string]error, error) {
			out := make(map[string][]Bar, len(symbols))
			for _, sym := range symbols {
				out[sym] = fixtureBars(sym, from, to)
			}
			return out, map[string]error{}, nil
		})

		bars, errs, err := c.DailyBars(ctx, []string{"aapl", "msft"}, utcMarker(2025, 1, 6), utcMarker(2025, 1, 10))
		if err != nil {
			t.Fatalf("DailyBars: %v", err)
		}
		if len(errs) != 0 {
			t.Fatalf("errs = %v", errs)
		}
		calls := src.dailyCallSnapshot()
		if len(calls) != 1 {
			t.Fatalf("daily calls = %+v, want 1 batched call", calls)
		}
		if !reflect.DeepEqual(calls[0].symbols, []string{"AAPL", "MSFT"}) ||
			calls[0].from != "2025-01-08" || calls[0].to != "2025-01-08" {
			t.Errorf("call = %+v, want AAPL+MSFT 2025-01-08..2025-01-08", calls[0])
		}
		wantDates := []core.Date{"2025-01-06", "2025-01-07", "2025-01-08", "2025-01-09", "2025-01-10"}
		assertBars(t, bars["AAPL"], wantDates)
		assertBars(t, bars["MSFT"], wantDates)
		upserts := daily.allUpserts()
		if len(upserts) != 2 {
			t.Fatalf("upserts = %+v, want 2 rows (AAPL and MSFT 2025-01-08)", upserts)
		}
		if upserts[0].Symbol != "AAPL" || upserts[0].TradeDate != "2025-01-08" ||
			upserts[1].Symbol != "MSFT" || upserts[1].TradeDate != "2025-01-08" {
			t.Errorf("upserts = %+v", upserts)
		}
	})
}

func TestCachedSourceSessionNormalizesDateToRequested(t *testing.T) {
	clock := nyTime(2025, 1, 21, 17, 0)
	c, src, _, calendar := newTestCachedSource(clock)
	src.sessionFn = func(date core.Date) (Session, error) {
		sess := fixtureSession(date)
		sess.Date = "1999-12-31" // upstream answer carries a different date
		return sess, nil
	}

	got, err := c.Session(context.Background(), utcMarker(2025, 1, 21))
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.Date != "2025-01-21" {
		t.Errorf("Session.Date = %s, want requested 2025-01-21", got.Date)
	}
	upserts := calendar.allUpserts()
	if len(upserts) != 1 || upserts[0].TradeDate != "2025-01-21" {
		t.Errorf("market_days upserts = %+v, want row keyed 2025-01-21", upserts)
	}

	cached, err := c.Session(context.Background(), utcMarker(2025, 1, 21))
	if err != nil {
		t.Fatalf("cached Session: %v", err)
	}
	if cached.Date != "2025-01-21" {
		t.Errorf("cached Session.Date = %s, want 2025-01-21", cached.Date)
	}
}

func TestCachedSourceWithRepositoriesMapsCachedMarketDay(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	fetched := time.Date(2025, 11, 29, 2, 0, 0, 0, time.UTC)
	closeUTC := time.Date(2025, 11, 28, 18, 0, 0, 0, time.UTC)
	columns := []string{"trade_date", "status", "is_trading_day", "session_close_utc", "fetched_at"}
	mock.ExpectQuery(regexp.QuoteMeta(
		"SELECT trade_date, status, is_trading_day, session_close_utc, fetched_at FROM market_days WHERE trade_date = ?")).
		WithArgs("2025-11-28").
		WillReturnRows(sqlmock.NewRows(columns).AddRow("2025-11-28", "early_close", true, closeUTC, fetched))

	src := newFakeSource()
	c := NewCachedSource(src,
		repositories.NewDailyCloseRepo(db),
		repositories.NewMarketDayRepo(db),
		WithClock(func() time.Time { return fetched }),
	)
	sess, err := c.Session(context.Background(), utcMarker(2025, 11, 28))
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if sess.Date != "2025-11-28" || sess.Status != "early_close" || !sess.IsTradingDay || !sess.IsEarlyClose {
		t.Errorf("Session = %+v", sess)
	}
	if sess.SessionCloseUTC == nil || !sess.SessionCloseUTC.Equal(closeUTC) {
		t.Errorf("SessionCloseUTC = %v, want %v", sess.SessionCloseUTC, closeUTC)
	}
	if src.totalSessionCalls() != 0 {
		t.Errorf("source Session called %d times, want 0 on cache hit", src.totalSessionCalls())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet sqlmock expectations: %v", err)
	}
}

// Ensure fake stores satisfy the narrow ports used by the cache.
var (
	_ DailyCloseStore = (*fakeDailyStore)(nil)
	_ MarketDayStore  = (*fakeMarketDayStore)(nil)
)
