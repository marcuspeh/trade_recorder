package clients

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// Wire-shaped structs mirroring market-data-service's schemas.py.

type wireBar struct {
	Ticker    string  `json:"ticker"`
	Timestamp int64   `json:"timestamp"`
	Open      float64 `json:"open"`
	High      float64 `json:"high"`
	Low       float64 `json:"low"`
	Close     float64 `json:"close"`
	Volume    float64 `json:"volume"`
	Source    string  `json:"source"`
}

type wireSegment struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Bars  int    `json:"bars"`
}

type wireBarsResponse struct {
	Ticker         string        `json:"ticker"`
	From           string        `json:"from"`
	To             string        `json:"to"`
	BackfilledBars int           `json:"backfilled_bars"`
	Bars           []wireBar     `json:"bars"`
	Segments       []wireSegment `json:"segments"`
	ServedSegment  *wireSegment  `json:"served_segment"`
	Truncated      bool          `json:"truncated"`
	Interval       string        `json:"interval"`
}

type wireSymbolError struct {
	Ticker     string `json:"ticker"`
	StatusCode int    `json:"status_code"`
	Detail     string `json:"detail"`
}

type wireBatchResponse struct {
	Results []wireBarsResponse `json:"results"`
	Errors  []wireSymbolError  `json:"errors"`
}

type wireCalendar struct {
	Date         string  `json:"date"`
	Status       string  `json:"status"`
	IsTradingDay bool    `json:"is_trading_day"`
	IsHoliday    bool    `json:"is_holiday"`
	IsEarlyClose bool    `json:"is_early_close"`
	Open         *string `json:"open"`
	Close        *string `json:"close"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErrorJSON(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": detail})
}

func ptr[T any](v T) *T { return &v }

func utcPtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func barsResponse(symbol string, bars ...wireBar) wireBarsResponse {
	return wireBarsResponse{
		Ticker:   symbol,
		From:     "2025-01-02T00:00:00Z",
		To:       "2025-07-01T00:00:00Z",
		Bars:     bars,
		Segments: []wireSegment{},
		Interval: "1d",
	}
}

// UTC instants corresponding to America/New_York midnight. Written out
// explicitly so the conversion tests do not share the implementation's
// timezone lookup.
func estMidnight(year int, month time.Month, day int) int64 {
	return time.Date(year, month, day, 5, 0, 0, 0, time.UTC).UnixMilli()
}

func edtMidnight(year int, month time.Month, day int) int64 {
	return time.Date(year, month, day, 4, 0, 0, 0, time.UTC).UnixMilli()
}

func TestNewMDSSourceDefaultsAndOptions(t *testing.T) {
	if got := NewMDSSource("http://example.invalid").chunkSize; got != defaultChunkSize {
		t.Errorf("default chunk size = %d, want %d", got, defaultChunkSize)
	}
	if got := NewMDSSource("http://example.invalid", WithChunkSize(0), WithChunkSize(-5)).chunkSize; got != defaultChunkSize {
		t.Errorf("non-positive chunk size changed default to %d, want %d", got, defaultChunkSize)
	}
	if got := NewMDSSource("http://example.invalid", WithChunkSize(7)).chunkSize; got != 7 {
		t.Errorf("chunk size = %d, want 7", got)
	}
}

func TestMDSSourceDailyBarsChunksAndRequestsRawCloses(t *testing.T) {
	type batchRequest struct {
		symbols  []string
		from     string
		to       string
		adjusted *bool
		interval *string
	}
	var (
		mu       sync.Mutex
		requests []batchRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/market-data/batch" {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		var body struct {
			Symbols  []string `json:"symbols"`
			From     string   `json:"from"`
			To       string   `json:"to"`
			Adjusted *bool    `json:"adjusted"`
			Interval *string  `json:"interval"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, batchRequest{
			symbols:  body.Symbols,
			from:     body.From,
			to:       body.To,
			adjusted: body.Adjusted,
			interval: body.Interval,
		})
		mu.Unlock()

		resp := wireBatchResponse{Results: []wireBarsResponse{}, Errors: []wireSymbolError{}}
		for _, symbol := range body.Symbols {
			resp.Results = append(resp.Results, barsResponse(symbol, wireBar{
				Ticker:    symbol,
				Timestamp: estMidnight(2025, 1, 2),
				Close:     10.5,
				Source:    "polygon",
			}))
		}
		writeJSON(w, resp)
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL, WithChunkSize(2))
	from := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	to := time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)
	bars, errs, err := source.DailyBars(context.Background(),
		[]string{" aapl ", "MSFT", "AAPL", "", "nvda", "goog", "AMZN", "msft"}, from, to)
	if err != nil {
		t.Fatalf("DailyBars error: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("per-symbol errors = %v, want none", errs)
	}

	wantGroups := [][]string{{"AAPL", "MSFT"}, {"NVDA", "GOOG"}, {"AMZN"}}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != len(wantGroups) {
		t.Fatalf("batch requests = %d, want %d: %+v", len(requests), len(wantGroups), requests)
	}
	for i, want := range wantGroups {
		got := requests[i]
		if !reflect.DeepEqual(got.symbols, want) {
			t.Errorf("request %d symbols = %v, want %v", i, got.symbols, want)
		}
		if got.from != "2025-01-02" || got.to != "2025-01-10" {
			t.Errorf("request %d window = %s..%s, want 2025-01-02..2025-01-10", i, got.from, got.to)
		}
		if got.adjusted == nil {
			t.Errorf("request %d omitted adjusted, want adjusted=false", i)
		} else if *got.adjusted {
			t.Errorf("request %d adjusted = true, want false", i)
		}
		if got.interval != nil {
			t.Errorf("request %d sent interval=%q, want omitted for daily bars", i, *got.interval)
		}
	}

	for _, symbol := range []string{"AAPL", "MSFT", "NVDA", "GOOG", "AMZN"} {
		got, ok := bars[symbol]
		if !ok {
			t.Errorf("results missing %s", symbol)
			continue
		}
		if len(got) != 1 {
			t.Errorf("results[%s] has %d bars, want 1", symbol, len(got))
		}
	}
}

func TestMDSSourceDailyBarsParsesDatesAndExactCloses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := wireBatchResponse{
			Results: []wireBarsResponse{barsResponse("AAPL",
				// Deliberately out of date order: winter and summer NY
				// midnights plus a third date.
				wireBar{Ticker: "AAPL", Timestamp: edtMidnight(2025, 7, 1), Close: 123.45, Source: "polygon"},
				wireBar{Ticker: "AAPL", Timestamp: estMidnight(2025, 1, 3), Close: 1000000.01, Source: "polygon"},
				wireBar{Ticker: "AAPL", Timestamp: estMidnight(2025, 1, 2), Close: 0.1, Source: "longbridge"},
			)},
			Errors: []wireSymbolError{},
		}
		writeJSON(w, resp)
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL)
	bars, errs, err := source.DailyBars(context.Background(), []string{"AAPL"},
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 7, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("DailyBars error: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("per-symbol errors = %v, want none", errs)
	}
	got := bars["AAPL"]
	want := []struct {
		date   core.Date
		close  string
		source string
	}{
		{date: "2025-01-02", close: "0.1", source: "longbridge"},
		{date: "2025-01-03", close: "1000000.01", source: "polygon"},
		{date: "2025-07-01", close: "123.45", source: "polygon"},
	}
	if len(got) != len(want) {
		t.Fatalf("bars = %v, want %d bars", got, len(want))
	}
	for i, w := range want {
		if got[i].TradeDate != w.date {
			t.Errorf("bar[%d].TradeDate = %s, want %s", i, got[i].TradeDate, w.date)
		}
		if got[i].Close.String() != w.close {
			t.Errorf("bar[%d].Close = %s, want %s", i, got[i].Close.String(), w.close)
		}
		if got[i].Source != w.source {
			t.Errorf("bar[%d].Source = %q, want %q", i, got[i].Source, w.source)
		}
	}
}

func TestMDSSourceDailyBarsMapsPerSymbolErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := wireBatchResponse{
			Results: []wireBarsResponse{barsResponse("AAPL", wireBar{
				Ticker:    "AAPL",
				Timestamp: estMidnight(2025, 1, 2),
				Close:     42.5,
			})},
			Errors: []wireSymbolError{{Ticker: "BAD", StatusCode: 502, Detail: "upstream timeout"}},
		}
		writeJSON(w, resp)
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL)
	bars, errs, err := source.DailyBars(context.Background(), []string{"AAPL", "BAD"},
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("DailyBars error = %v, want nil", err)
	}
	if len(bars["AAPL"]) != 1 {
		t.Errorf("bars[AAPL] = %v, want 1 bar", bars["AAPL"])
	}
	if _, ok := bars["BAD"]; ok {
		t.Errorf("bars contains failed symbol BAD")
	}
	if _, ok := errs["AAPL"]; ok {
		t.Errorf("errs unexpectedly contains AAPL")
	}
	errBAD, ok := errs["BAD"]
	if !ok {
		t.Fatalf("errs missing BAD: %v", errs)
	}
	msg := errBAD.Error()
	if !strings.Contains(msg, "502") || !strings.Contains(msg, "upstream timeout") {
		t.Errorf("errs[BAD] = %q, want status 502 and detail", msg)
	}
}

func TestMDSSourceDailyBarsChunkFailureIsOverallError(t *testing.T) {
	var calls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		writeErrorJSON(w, http.StatusInternalServerError, "batch exploded")
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL, WithChunkSize(2))
	bars, errs, err := source.DailyBars(context.Background(),
		[]string{"AAPL", "MSFT", "NVDA"},
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("DailyBars error = nil, want overall error on HTTP 500")
	}
	if !strings.Contains(err.Error(), "batch exploded") {
		t.Errorf("error = %q, want upstream detail", err.Error())
	}
	if bars != nil || errs != nil {
		t.Errorf("maps = (%v, %v), want nil on overall error", bars, errs)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("server calls = %d, want 1 (stop at failed chunk)", calls)
	}
}

func TestMDSSourceDailyBarsEmptySymbols(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		writeErrorJSON(w, http.StatusInternalServerError, "unexpected")
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL)
	bars, errs, err := source.DailyBars(context.Background(), []string{"", "   "},
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("DailyBars error = %v, want nil", err)
	}
	if bars == nil || len(bars) != 0 {
		t.Errorf("bars = %v, want empty non-nil map", bars)
	}
	if errs == nil || len(errs) != 0 {
		t.Errorf("errs = %v, want empty non-nil map", errs)
	}
}

func TestMDSSourceDailyBarsContextCanceled(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()

	source := NewMDSSource(srv.URL)
	bars, errs, err := source.DailyBars(ctx, []string{"AAPL"},
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("DailyBars error = nil, want context cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want errors.Is(context.Canceled)", err)
	}
	if bars != nil || errs != nil {
		t.Errorf("maps = (%v, %v), want nil on cancellation", bars, errs)
	}
}

type captureHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureHandler) snapshot() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]slog.Record(nil), h.records...)
}

func TestMDSSourceDailyBarsLogsTruncated(t *testing.T) {
	var captured captureHandler
	prev := slog.Default()
	slog.SetDefault(slog.New(&captured))
	defer slog.SetDefault(prev)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served := &wireSegment{Start: "2020-01-03T00:00:00Z", End: "2025-01-03T00:00:00Z", Bars: 1200}
		resp := wireBatchResponse{
			Results: []wireBarsResponse{{
				Ticker: "OLD",
				From:   "2018-01-02T00:00:00Z",
				To:     "2025-01-03T00:00:00Z",
				Bars:   []wireBar{},
				Segments: []wireSegment{
					{Start: "2018-01-02T00:00:00Z", End: "2020-01-02T00:00:00Z", Bars: 500},
					*served,
				},
				ServedSegment: served,
				Truncated:     true,
				Interval:      "1d",
			}},
			Errors: []wireSymbolError{},
		}
		writeJSON(w, resp)
	}))
	defer srv.Close()

	source := NewMDSSource(srv.URL)
	bars, errs, err := source.DailyBars(context.Background(), []string{"OLD"},
		time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("DailyBars error = %v, want nil (truncation is not fatal)", err)
	}
	if len(errs) != 0 {
		t.Fatalf("per-symbol errors = %v, want none", errs)
	}
	if got, ok := bars["OLD"]; !ok || len(got) != 0 {
		t.Errorf("bars[OLD] = (%v, %v), want present empty slice", got, ok)
	}

	var found bool
	for _, rec := range captured.snapshot() {
		if rec.Level != slog.LevelWarn || !strings.Contains(strings.ToLower(rec.Message), "truncated") {
			continue
		}
		symbol := ""
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "symbol" {
				symbol = a.Value.String()
			}
			return true
		})
		if symbol == "OLD" {
			found = true
		}
	}
	if !found {
		t.Errorf("no warn log with truncated message and symbol=OLD; records = %v", captured.snapshot())
	}
}

func TestMDSSourceSession(t *testing.T) {
	cases := []struct {
		name     string
		date     time.Time
		calendar wireCalendar
		want     Session
	}{
		{
			name: "regular winter EST close",
			date: time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-01-15T00:00:00Z",
				Status:       "regular",
				IsTradingDay: true,
				Open:         ptr("2025-01-15T09:30:00-05:00"),
				Close:        ptr("2025-01-15T16:00:00-05:00"),
			},
			want: Session{
				Date:            "2025-01-15",
				Status:          "regular",
				IsTradingDay:    true,
				SessionCloseUTC: utcPtr(time.Date(2025, 1, 15, 21, 0, 0, 0, time.UTC)),
			},
		},
		{
			name: "regular summer EDT close",
			date: time.Date(2025, 7, 15, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-07-15T00:00:00Z",
				Status:       "regular",
				IsTradingDay: true,
				Open:         ptr("2025-07-15T09:30:00-04:00"),
				Close:        ptr("2025-07-15T16:00:00-04:00"),
			},
			want: Session{
				Date:            "2025-07-15",
				Status:          "regular",
				IsTradingDay:    true,
				SessionCloseUTC: utcPtr(time.Date(2025, 7, 15, 20, 0, 0, 0, time.UTC)),
			},
		},
		{
			name: "early close winter EST",
			date: time.Date(2025, 11, 28, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-11-28T00:00:00Z",
				Status:       "early_close",
				IsTradingDay: true,
				IsEarlyClose: true,
				Open:         ptr("2025-11-28T09:30:00-05:00"),
				Close:        ptr("2025-11-28T13:00:00-05:00"),
			},
			want: Session{
				Date:            "2025-11-28",
				Status:          "early_close",
				IsTradingDay:    true,
				IsEarlyClose:    true,
				SessionCloseUTC: utcPtr(time.Date(2025, 11, 28, 18, 0, 0, 0, time.UTC)),
			},
		},
		{
			name: "early close summer EDT",
			date: time.Date(2025, 7, 3, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-07-03T00:00:00Z",
				Status:       "early_close",
				IsTradingDay: true,
				IsEarlyClose: true,
				Open:         ptr("2025-07-03T09:30:00-04:00"),
				Close:        ptr("2025-07-03T13:00:00-04:00"),
			},
			want: Session{
				Date:            "2025-07-03",
				Status:          "early_close",
				IsTradingDay:    true,
				IsEarlyClose:    true,
				SessionCloseUTC: utcPtr(time.Date(2025, 7, 3, 17, 0, 0, 0, time.UTC)),
			},
		},
		{
			name: "weekend",
			date: time.Date(2025, 1, 18, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-01-18T00:00:00Z",
				Status:       "weekend",
				IsTradingDay: false,
			},
			want: Session{
				Date:   "2025-01-18",
				Status: "weekend",
			},
		},
		{
			name: "holiday",
			date: time.Date(2025, 1, 20, 0, 0, 0, 0, time.UTC),
			calendar: wireCalendar{
				Date:         "2025-01-20T00:00:00Z",
				Status:       "holiday",
				IsTradingDay: false,
				IsHoliday:    true,
			},
			want: Session{
				Date:   "2025-01-20",
				Status: "holiday",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotDate string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/market-calendar" {
					writeErrorJSON(w, http.StatusNotFound, "unexpected request")
					return
				}
				gotDate = r.URL.Query().Get("date")
				writeJSON(w, tc.calendar)
			}))
			defer srv.Close()

			source := NewMDSSource(srv.URL)
			got, err := source.Session(context.Background(), tc.date)
			if err != nil {
				t.Fatalf("Session error: %v", err)
			}
			wantQuery := tc.date.Format("2006-01-02")
			if gotDate != wantQuery {
				t.Errorf("request date = %q, want %q", gotDate, wantQuery)
			}
			if got.Date != tc.want.Date {
				t.Errorf("Date = %s, want %s", got.Date, tc.want.Date)
			}
			if got.Status != tc.want.Status {
				t.Errorf("Status = %q, want %q", got.Status, tc.want.Status)
			}
			if got.IsTradingDay != tc.want.IsTradingDay {
				t.Errorf("IsTradingDay = %v, want %v", got.IsTradingDay, tc.want.IsTradingDay)
			}
			if got.IsEarlyClose != tc.want.IsEarlyClose {
				t.Errorf("IsEarlyClose = %v, want %v", got.IsEarlyClose, tc.want.IsEarlyClose)
			}
			switch {
			case tc.want.SessionCloseUTC == nil && got.SessionCloseUTC != nil:
				t.Errorf("SessionCloseUTC = %v, want nil", got.SessionCloseUTC)
			case tc.want.SessionCloseUTC != nil && got.SessionCloseUTC == nil:
				t.Errorf("SessionCloseUTC = nil, want %v", tc.want.SessionCloseUTC)
			case tc.want.SessionCloseUTC != nil && !got.SessionCloseUTC.Equal(*tc.want.SessionCloseUTC):
				t.Errorf("SessionCloseUTC = %v, want %v", got.SessionCloseUTC, tc.want.SessionCloseUTC)
			}
			if tc.want.SessionCloseUTC != nil && got.SessionCloseUTC != nil && got.SessionCloseUTC.Location() != time.UTC {
				t.Errorf("SessionCloseUTC location = %v, want UTC", got.SessionCloseUTC.Location())
			}
		})
	}
}

func TestMDSSourceSessionErrors(t *testing.T) {
	date := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantSubstr string
	}{
		{
			name: "http 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeErrorJSON(w, http.StatusInternalServerError, "calendar exploded")
			},
			wantSubstr: "calendar exploded",
		},
		{
			name: "http 400 out of range",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeErrorJSON(w, http.StatusBadRequest, "date out of range")
			},
			wantSubstr: "date out of range",
		},
		{
			name: "trading day without close",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, wireCalendar{
					Date:         "2025-01-15T00:00:00Z",
					Status:       "regular",
					IsTradingDay: true,
				})
			},
			wantSubstr: "no close",
		},
		{
			name: "trading day with malformed close",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, wireCalendar{
					Date:         "2025-01-15T00:00:00Z",
					Status:       "regular",
					IsTradingDay: true,
					Close:        ptr("16:00"),
				})
			},
			wantSubstr: "invalid close",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			source := NewMDSSource(srv.URL)
			got, err := source.Session(context.Background(), date)
			if err == nil {
				t.Fatalf("Session error = nil, want error containing %q", tc.wantSubstr)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
			if got != (Session{}) {
				t.Errorf("Session = %+v, want zero value on error", got)
			}
		})
	}
}

func TestMDSSourceSessionContextCanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErrorJSON(w, http.StatusInternalServerError, "should not be reached")
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	source := NewMDSSource(srv.URL)
	got, err := source.Session(ctx, time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("Session error = nil, want context cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want errors.Is(context.Canceled)", err)
	}
	if got != (Session{}) {
		t.Errorf("Session = %+v, want zero value on error", got)
	}
}

func TestFloatToDecimalExact(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{in: 123.45, want: "123.45"},
		{in: 0.1, want: "0.1"},
		{in: 1000000.01, want: "1000000.01"},
		{in: 0, want: "0"},
	}
	for _, tc := range cases {
		got, err := floatToDecimal(tc.in)
		if err != nil {
			t.Errorf("floatToDecimal(%v) error: %v", tc.in, err)
			continue
		}
		if got.String() != tc.want {
			t.Errorf("floatToDecimal(%v) = %s, want %s", tc.in, got.String(), tc.want)
		}
	}
	if _, err := floatToDecimal(math.NaN()); err == nil {
		t.Error("floatToDecimal(NaN) error = nil, want error")
	}
	if _, err := floatToDecimal(math.Inf(1)); err == nil {
		t.Error("floatToDecimal(+Inf) error = nil, want error")
	}
}
