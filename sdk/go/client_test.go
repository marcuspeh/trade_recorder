package tracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

var testTime = time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)

type entryResult struct {
	resp EntryResponse
	err  error
}

type exitResult struct {
	resp ExitResponse
	err  error
}

type trackerResult struct {
	tr  Tracker
	err error
}

func waitChan[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for callback")
		var zero T
		return zero
	}
}

func newBufferLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func readJSONBody(t *testing.T, r *http.Request) map[string]json.RawMessage {
	t.Helper()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read request body: %v", err)
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Errorf("decode request body %q: %v", data, err)
		return nil
	}
	return m
}

func TestNewClientFromEnvAndDefaults(t *testing.T) {
	t.Setenv("TRACKER_URL", "")
	t.Setenv("TRACKER_KEY", "")
	t.Setenv("TRACKER_TIMEOUT", "")
	c := NewClientFromEnv()
	if c.Enabled() {
		t.Fatal("expected disabled client with empty TRACKER_URL")
	}
	if !c.disabled || c.queue != nil || c.done != nil {
		t.Fatalf("disabled client should not start worker: disabled=%v queue=%v done=%v", c.disabled, c.queue, c.done)
	}

	// Disabled client methods are no-ops: callbacks not invoked, no network.
	called := false
	c.UpsertTracker("k", TrackerUpsertRequest{Mode: "live", Name: "n", StartedAt: testTime}, func(Tracker, error) { called = true })
	c.CreateEntry("t", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 1, ExecutedAt: testTime}, func(EntryResponse, error) { called = true })
	c.CreateExit("t", ExitRequest{Quantity: 1, Price: 1, ExecutedAt: testTime}, func(ExitResponse, error) { called = true })
	c.UpdateLevels("e", nil, nil, func(EntryResponse, error) { called = true })
	entries, err := c.ListOpenEntries(context.Background(), "t")
	if err != nil || entries != nil {
		t.Fatalf("disabled ListOpenEntries = %v, %v; want nil, nil", entries, err)
	}
	if called {
		t.Fatal("disabled client invoked a callback")
	}
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatalf("disabled Shutdown = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("disabled Close = %v", err)
	}

	t.Setenv("TRACKER_URL", " http://tracker.example:8000/ ")
	t.Setenv("TRACKER_KEY", " secret ")
	t.Setenv("TRACKER_TIMEOUT", "2s")
	c2 := NewClientFromEnv()
	defer c2.Close()
	if !c2.Enabled() || c2.disabled {
		t.Fatal("expected enabled client")
	}
	if c2.cfg.BaseURL != "http://tracker.example:8000" {
		t.Errorf("BaseURL = %q", c2.cfg.BaseURL)
	}
	if c2.cfg.Key != "secret" {
		t.Errorf("Key = %q", c2.cfg.Key)
	}
	if c2.cfg.Timeout != 2*time.Second {
		t.Errorf("Timeout = %v, want 2s", c2.cfg.Timeout)
	}
	if c2.cfg.Actor != "framework" {
		t.Errorf("Actor = %q, want framework", c2.cfg.Actor)
	}
	if c2.cfg.QueueSize != 1024 || c2.cfg.MaxAttempts != 10 ||
		c2.cfg.RetryBase != time.Second || c2.cfg.RetryMax != 60*time.Second {
		t.Errorf("unexpected defaults: %+v", c2.cfg)
	}

	t.Setenv("TRACKER_TIMEOUT", "not-a-duration")
	c3 := NewClientFromEnv()
	defer c3.Close()
	if c3.cfg.Timeout != 5*time.Second {
		t.Errorf("invalid TRACKER_TIMEOUT fallback = %v, want 5s", c3.cfg.Timeout)
	}

	// NewClient with empty BaseURL is disabled; defaults fill zero fields.
	c4 := NewClient(Config{})
	if c4.Enabled() {
		t.Fatal("NewClient with empty BaseURL should be disabled")
	}
	c5 := NewClient(Config{BaseURL: "http://x/"})
	defer c5.Close()
	if c5.cfg.BaseURL != "http://x" || c5.cfg.Timeout != 5*time.Second ||
		c5.cfg.Actor != "framework" || c5.cfg.QueueSize != 1024 ||
		c5.cfg.MaxAttempts != 10 || c5.cfg.RetryBase != time.Second ||
		c5.cfg.RetryMax != 60*time.Second || c5.logger == nil {
		t.Errorf("unexpected NewClient defaults: %+v", c5.cfg)
	}
}

func TestWireUpsertTrackerAndHeaders(t *testing.T) {
	type capture struct {
		method     string
		escaped    string
		actor      string
		apiKey     string
		contentTyp string
		body       map[string]json.RawMessage
	}
	var mu sync.Mutex
	var got capture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(t, r)
		mu.Lock()
		got = capture{
			method:     r.Method,
			escaped:    r.URL.EscapedPath(),
			actor:      r.Header.Get("X-Actor"),
			apiKey:     r.Header.Get("X-API-Key"),
			contentTyp: r.Header.Get("Content-Type"),
			body:       body,
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{
			"id":"trk-1","key":"live/strat 1","mode":"live","name":"Strat",
			"strategy_name":null,"run_id":"run-1","broker_account":"du123",
			"base_currency":"USD","started_at":"2026-12-22T14:30:00Z",
			"ended_at":null,"meta":{"range":{"from":"2026-01-01"}},
			"notes":null,"tags":["paper"],"archived":false,
			"created_at":"2026-12-22T14:30:01Z","updated_at":"2026-12-22T14:30:02Z"
		}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL, Key: "secret"})
	defer c.Close()
	done := make(chan trackerResult, 1)
	strategy := "trend"
	runID := "run-1"
	account := "du123"
	ended := testTime.Add(24 * time.Hour)
	c.UpsertTracker("live/strat 1", TrackerUpsertRequest{
		Mode:          "live",
		Name:          "Strat",
		StrategyName:  &strategy,
		RunID:         &runID,
		BrokerAccount: &account,
		BaseCurrency:  "USD",
		StartedAt:     testTime,
		EndedAt:       &ended,
		Meta:          map[string]any{"range": map[string]any{"from": "2026-01-01"}},
	}, func(tr Tracker, err error) {
		done <- trackerResult{tr, err}
	})

	res := waitChan(t, done)
	if res.err != nil {
		t.Fatalf("UpsertTracker error: %v", res.err)
	}
	if res.tr.ID != "trk-1" || res.tr.Key != "live/strat 1" || res.tr.RunID != "run-1" ||
		res.tr.StrategyName != "" || res.tr.EndedAt != nil || !res.tr.StartedAt.Equal(testTime) {
		t.Errorf("unexpected tracker response: %+v", res.tr)
	}
	if !strings.Contains(string(res.tr.Meta), `"from":"2026-01-01"`) {
		t.Errorf("tracker meta = %s", res.tr.Meta)
	}

	mu.Lock()
	g := got
	mu.Unlock()
	if g.method != http.MethodPut {
		t.Errorf("method = %q, want PUT", g.method)
	}
	if g.escaped != "/api/v1/trackers/live%2Fstrat%201" {
		t.Errorf("escaped path = %q", g.escaped)
	}
	if g.actor != "framework" {
		t.Errorf("X-Actor = %q, want framework", g.actor)
	}
	if g.apiKey != "secret" {
		t.Errorf("X-API-Key = %q, want secret", g.apiKey)
	}
	if g.contentTyp != "application/json" {
		t.Errorf("Content-Type = %q", g.contentTyp)
	}

	wantFields := map[string]string{
		"mode":           `"live"`,
		"name":           `"Strat"`,
		"strategy_name":  `"trend"`,
		"run_id":         `"run-1"`,
		"broker_account": `"du123"`,
		"base_currency":  `"USD"`,
		"started_at":     `"2026-12-22T14:30:00Z"`,
		"ended_at":       `"2026-12-23T14:30:00Z"`,
		"meta":           `{"range":{"from":"2026-01-01"}}`,
	}
	for field, want := range wantFields {
		raw, ok := g.body[field]
		if !ok {
			t.Errorf("body missing field %q", field)
			continue
		}
		if string(raw) != want {
			t.Errorf("body[%s] = %s, want %s", field, raw, want)
		}
	}
	if len(g.body) != len(wantFields) {
		t.Errorf("body has %d fields, want %d: %v", len(g.body), len(wantFields), g.body)
	}

	// Actor override and absent Key header.
	var hdrMu sync.Mutex
	var actor, apiKey string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readJSONBody(t, r)
		hdrMu.Lock()
		actor = r.Header.Get("X-Actor")
		apiKey = r.Header.Get("X-API-Key")
		hdrMu.Unlock()
		_, _ = w.Write([]byte(`{"id":"trk-2"}`))
	}))
	defer srv2.Close()
	c2 := NewClient(Config{BaseURL: srv2.URL, Actor: "api"})
	defer c2.Close()
	done2 := make(chan trackerResult, 1)
	c2.UpsertTracker("k", TrackerUpsertRequest{Mode: "live", Name: "n", StartedAt: testTime},
		func(tr Tracker, err error) { done2 <- trackerResult{tr, err} })
	if res := waitChan(t, done2); res.err != nil || res.tr.ID != "trk-2" {
		t.Fatalf("second upsert = %+v, %v", res.tr, res.err)
	}
	hdrMu.Lock()
	if actor != "api" {
		t.Errorf("X-Actor override = %q, want api", actor)
	}
	if apiKey != "" {
		t.Errorf("X-API-Key should be absent when Key empty, got %q", apiKey)
	}
	hdrMu.Unlock()
}

func TestWireCreateEntryAndResponse(t *testing.T) {
	var mu sync.Mutex
	var method, path, actor, contentType string
	var body map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := readJSONBody(t, r)
		mu.Lock()
		method, path = r.Method, r.URL.Path
		actor, contentType = r.Header.Get("X-Actor"), r.Header.Get("Content-Type")
		body = b
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{
			"id":"entry-1","tracker_id":"trk-1","external_id":"fill-1","order_ref":"ord-1",
			"symbol":"AAPL","side":"LONG","quantity":10.5,"remaining_quantity":10.5,
			"entry_price":123.45,"entry_time":"2026-12-22T14:30:00Z","commission":0,
			"initial_sl":120.25,"initial_tp":140,"current_sl":120.25,"current_tp":140,
			"status":"OPEN","source":"live","notes":null,"tags":["a","b"],
			"planned_rr":2.5,"created_at":"2026-12-22T14:30:01Z","updated_at":"2026-12-22T14:30:01Z",
			"warnings":["missing_precision"]
		}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL})
	defer c.Close()
	sl, tp := 120.25, 140.0
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{
		Symbol:     "AAPL",
		Side:       "LONG",
		Quantity:   10.5,
		Price:      123.45,
		ExecutedAt: testTime,
		StopLoss:   &sl,
		TakeProfit: &tp,
		OrderRef:   "ord-1",
		ExternalID: "fill-1",
		Source:     "live",
		Tags:       []string{"a", "b"},
	}, func(resp EntryResponse, err error) {
		done <- entryResult{resp, err}
	})

	res := waitChan(t, done)
	if res.err != nil {
		t.Fatalf("CreateEntry error: %v", res.err)
	}
	gotResp := res.resp
	if gotResp.ID != "entry-1" || gotResp.ExternalID != "fill-1" || gotResp.OrderRef != "ord-1" ||
		gotResp.TrackerID != "trk-1" || gotResp.Status != "OPEN" ||
		gotResp.PlannedRR == nil || *gotResp.PlannedRR != 2.5 ||
		gotResp.CurrentSL == nil || *gotResp.CurrentSL != 120.25 ||
		gotResp.CurrentTP == nil || *gotResp.CurrentTP != 140 ||
		!gotResp.EntryTime.Equal(testTime) || len(gotResp.Tags) != 2 ||
		len(gotResp.Warnings) != 1 || gotResp.Warnings[0] != "missing_precision" {
		t.Errorf("unexpected EntryResponse: %+v", gotResp)
	}

	mu.Lock()
	defer mu.Unlock()
	if method != http.MethodPost || path != "/api/v1/trackers/trk-1/entries" {
		t.Errorf("request = %s %s", method, path)
	}
	if actor != "framework" || contentType != "application/json" {
		t.Errorf("headers actor=%q content-type=%q", actor, contentType)
	}
	want := map[string]string{
		"symbol":      `"AAPL"`,
		"side":        `"LONG"`,
		"quantity":    `10.5`,
		"price":       `123.45`,
		"executed_at": `"2026-12-22T14:30:00Z"`,
		"stop_loss":   `120.25`,
		"take_profit": `140`,
		"order_ref":   `"ord-1"`,
		"external_id": `"fill-1"`,
		"source":      `"live"`,
		"tags":        `["a","b"]`,
	}
	for field, wantRaw := range want {
		raw, ok := body[field]
		if !ok {
			t.Errorf("body missing %q", field)
			continue
		}
		if string(raw) != wantRaw {
			t.Errorf("body[%s] = %s, want %s", field, raw, wantRaw)
		}
	}
	for _, omitted := range []string{"commission", "notes"} {
		if _, ok := body[omitted]; ok {
			t.Errorf("zero %q should be omitted, got %s", omitted, body[omitted])
		}
	}
}

func TestWireCreateExit(t *testing.T) {
	var mu sync.Mutex
	var method, path string
	var body map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := readJSONBody(t, r)
		mu.Lock()
		method, path, body = r.Method, r.URL.Path, b
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{
			"allocations":[{
				"id":"exit-1","tracker_id":"trk-1","entry_id":"entry-1",
				"external_id":"fill-2","quantity":5,"price":130,"exit_time":"2026-12-22T15:00:00Z",
				"commission":0.5,"reason":"TP","reason_source":"INFERRED","source":"live",
				"realized_pnl":32.0,"realized_r":1.5,"notes":null,
				"created_at":"2026-12-22T15:00:01Z","updated_at":"2026-12-22T15:00:01Z"
			}],
			"created":true
		}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL})
	defer c.Close()
	done := make(chan exitResult, 1)
	c.CreateExit("trk-1", ExitRequest{
		Quantity:   5,
		Price:      130,
		ExecutedAt: testTime,
		Commission: 0.5,
		ExternalID: "fill-2",
		OrderRef:   "ord-1",
		Symbol:     "AAPL",
		Reason:     "MANUAL",
		Notes:      "manual close",
		Source:     "live",
	}, func(resp ExitResponse, err error) { done <- exitResult{resp, err} })

	res := waitChan(t, done)
	if res.err != nil {
		t.Fatalf("CreateExit error: %v", res.err)
	}
	if !res.resp.Created || len(res.resp.Allocations) != 1 {
		t.Fatalf("unexpected ExitResponse: %+v", res.resp)
	}
	alloc := res.resp.Allocations[0]
	exitTime := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	if alloc.ID != "exit-1" || alloc.EntryID != "entry-1" || alloc.ExternalID != "fill-2" ||
		alloc.Reason != "TP" || alloc.RealizedPnL != 32 || alloc.RealizedR == nil || *alloc.RealizedR != 1.5 ||
		!alloc.ExitTime.Equal(exitTime) {
		t.Errorf("unexpected allocation: %+v", alloc)
	}

	mu.Lock()
	defer mu.Unlock()
	if method != http.MethodPost || path != "/api/v1/trackers/trk-1/exits" {
		t.Errorf("request = %s %s", method, path)
	}
	want := map[string]string{
		"quantity":    `5`,
		"price":       `130`,
		"executed_at": `"2026-12-22T14:30:00Z"`,
		"commission":  `0.5`,
		"external_id": `"fill-2"`,
		"order_ref":   `"ord-1"`,
		"symbol":      `"AAPL"`,
		"reason":      `"MANUAL"`,
		"notes":       `"manual close"`,
		"source":      `"live"`,
	}
	for field, wantRaw := range want {
		raw, ok := body[field]
		if !ok {
			t.Errorf("body missing %q", field)
			continue
		}
		if string(raw) != wantRaw {
			t.Errorf("body[%s] = %s, want %s", field, raw, wantRaw)
		}
	}
	if _, ok := body["entry_id"]; ok {
		t.Errorf("empty entry_id should be omitted, got %s", body["entry_id"])
	}
}

func TestWireUpdateLevelsNullSemantics(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name     string
		sl, tp   *float64
		wantBody string
	}{
		{"set both", f(10.5), f(20.25), `{"stop_loss":10.5,"take_profit":20.25}`},
		{"clear take profit", f(10.5), nil, `{"stop_loss":10.5,"take_profit":null}`},
		{"clear both", nil, nil, `{"stop_loss":null,"take_profit":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var method, path, rawBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				mu.Lock()
				method, path, rawBody = r.Method, r.URL.Path, string(data)
				mu.Unlock()
				_, _ = w.Write([]byte(`{"id":"entry-1","status":"OPEN","current_sl":10.5,"current_tp":null,"warnings":[]}`))
			}))
			defer srv.Close()

			c := NewClient(Config{BaseURL: srv.URL})
			defer c.Close()
			done := make(chan entryResult, 1)
			c.UpdateLevels("entry-1", tc.sl, tc.tp, func(resp EntryResponse, err error) {
				done <- entryResult{resp, err}
			})
			res := waitChan(t, done)
			if res.err != nil {
				t.Fatalf("UpdateLevels error: %v", res.err)
			}
			if res.resp.ID != "entry-1" {
				t.Errorf("response ID = %q", res.resp.ID)
			}
			mu.Lock()
			m, p, b := method, path, rawBody
			mu.Unlock()
			if m != http.MethodPatch || p != "/api/v1/entries/entry-1" {
				t.Errorf("request = %s %s", m, p)
			}
			if b != tc.wantBody {
				t.Errorf("body = %s, want %s", b, tc.wantBody)
			}
		})
	}
}

func TestListOpenEntries(t *testing.T) {
	var mu sync.Mutex
	var method, path, rawQuery, status, actor string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		method = r.Method
		path = r.URL.Path
		rawQuery = r.URL.RawQuery
		status = r.URL.Query().Get("status")
		actor = r.Header.Get("X-Actor")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"entries":[
			{"id":"entry-1","tracker_id":"trk-1","external_id":"fill-1","order_ref":"ord-1",
			 "symbol":"AAPL","side":"LONG","quantity":10,"remaining_quantity":6,
			 "entry_price":100,"entry_time":"2026-12-22T14:30:00Z","commission":1,
			 "initial_sl":95,"initial_tp":110,"current_sl":96,"current_tp":null,
			 "status":"PARTIALLY_CLOSED","source":"live","notes":null,"tags":[],
			 "planned_rr":2,"created_at":"2026-12-22T14:30:01Z","updated_at":"2026-12-22T14:30:01Z"},
			{"id":"entry-2","tracker_id":"trk-1","external_id":null,"order_ref":null,
			 "symbol":"MSFT","side":"SHORT","quantity":3,"remaining_quantity":3,
			 "entry_price":200,"entry_time":"2026-12-22T14:31:00Z","commission":0,
			 "initial_sl":null,"initial_tp":null,"current_sl":null,"current_tp":null,
			 "status":"OPEN","source":"live","notes":null,"tags":[],
			 "planned_rr":null,"created_at":"2026-12-22T14:31:01Z","updated_at":"2026-12-22T14:31:01Z"}
		]}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL})
	defer c.Close()
	entries, err := c.ListOpenEntries(context.Background(), "trk-1")
	if err != nil {
		t.Fatalf("ListOpenEntries error: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	e1, e2 := entries[0], entries[1]
	if e1.ID != "entry-1" || e1.RemainingQuantity != 6 || e1.OrderRef != "ord-1" ||
		e1.Status != "PARTIALLY_CLOSED" || e1.CurrentSL == nil || *e1.CurrentSL != 96 ||
		e1.CurrentTP != nil || e1.InitialTP == nil || *e1.InitialTP != 110 ||
		!e1.EntryTime.Equal(testTime) {
		t.Errorf("entry 1 = %+v", e1)
	}
	if e2.ID != "entry-2" || e2.ExternalID != "" || e2.CurrentSL != nil || e2.PlannedRR != nil ||
		e2.Side != "SHORT" {
		t.Errorf("entry 2 = %+v", e2)
	}

	mu.Lock()
	if method != http.MethodGet || path != "/api/v1/trackers/trk-1/entries" {
		t.Errorf("request = %s %s", method, path)
	}
	if status != "OPEN,PARTIALLY_CLOSED" {
		t.Errorf("status query = %q", status)
	}
	if rawQuery != "status=OPEN%2CPARTIALLY_CLOSED" {
		t.Errorf("raw query = %q", rawQuery)
	}
	if actor != "framework" {
		t.Errorf("X-Actor = %q", actor)
	}
	mu.Unlock()

	// Sync call honors the per-request timeout.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	defer slow.Close()
	ct := NewClient(Config{BaseURL: slow.URL, Timeout: 30 * time.Millisecond})
	defer ct.Close()
	start := time.Now()
	_, err = ct.ListOpenEntries(context.Background(), "trk-1")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("timeout took %v, want ~30ms", elapsed)
	}
}

func TestNextRetryDelay(t *testing.T) {
	d := time.Second
	var got []time.Duration
	for i := 0; i < 8; i++ {
		d = nextRetryDelay(d, 60*time.Second)
		got = append(got, d)
	}
	want := []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, 60 * time.Second, 60 * time.Second, 60 * time.Second,
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delay[%d] = %v, want %v (all: %v)", i, got[i], want[i], got)
		}
	}
}

func TestRetryBackoffThenSuccess(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readJSONBody(t, r)
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"entry-1","external_id":"fill-1"}`))
	}))
	defer srv.Close()

	c := NewClient(Config{
		BaseURL:     srv.URL,
		RetryBase:   10 * time.Millisecond,
		RetryMax:    100 * time.Millisecond,
		MaxAttempts: 5,
	})
	defer c.Close()
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "fill-1"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err != nil {
		t.Fatalf("CreateEntry error: %v", res.err)
	}
	if res.resp.ID != "entry-1" {
		t.Errorf("response ID = %q", res.resp.ID)
	}
	if got := attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) != 3 {
		t.Fatalf("recorded %d attempts, want 3", len(times))
	}
	if gap := times[1].Sub(times[0]); gap < 10*time.Millisecond {
		t.Errorf("first retry gap = %v, want >= 10ms", gap)
	}
	if gap := times[2].Sub(times[1]); gap < 20*time.Millisecond {
		t.Errorf("second retry gap = %v, want >= 20ms", gap)
	}
}

func TestRetryExhaustedLogsAndDrops(t *testing.T) {
	var attempts atomic.Int32
	var succeed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readJSONBody(t, r)
		attempts.Add(1)
		if !succeed.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"unavailable"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"entry-ok"}`))
	}))
	defer srv.Close()

	logger, logs := newBufferLogger()
	c := NewClient(Config{
		BaseURL:     srv.URL,
		MaxAttempts: 3,
		RetryBase:   time.Millisecond,
		RetryMax:    2 * time.Millisecond,
		Logger:      logger,
	})
	defer c.Close()
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-exhaust"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err == nil {
		t.Fatal("expected error after retry exhaustion")
	}
	var apiErr *APIError
	if !errors.As(res.err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("error = %v, want *APIError 503", res.err)
	}
	if got := attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
	logText := logs.String()
	if !strings.Contains(logText, "dropping event after failure") || !strings.Contains(logText, "ext-exhaust") {
		t.Errorf("expected drop log with external_id, got:\n%s", logText)
	}
	if !strings.Contains(logText, "after 3 attempts") {
		t.Errorf("expected attempt count in drop log, got:\n%s", logText)
	}

	// Worker remains usable after a drop.
	succeed.Store(true)
	done2 := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-ok"},
		func(resp EntryResponse, err error) { done2 <- entryResult{resp, err} })
	if res := waitChan(t, done2); res.err != nil || res.resp.ID != "entry-ok" {
		t.Fatalf("follow-up entry = %+v, %v", res.resp, res.err)
	}
}

func TestRetryClassification(t *testing.T) {
	cases := []struct {
		name       string
		failStatus int
		wantTries  int32
		wantOK     bool
	}{
		{"400 no retry", http.StatusBadRequest, 1, false},
		{"409 conflict no retry", http.StatusConflict, 1, false},
		{"422 no retry", http.StatusUnprocessableEntity, 1, false},
		{"408 retried", http.StatusRequestTimeout, 2, true},
		{"429 retried", http.StatusTooManyRequests, 2, true},
		{"501 retried", http.StatusNotImplemented, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				readJSONBody(t, r)
				if attempts.Add(1) == 1 {
					w.WriteHeader(tc.failStatus)
					_, _ = w.Write([]byte(`{"error":"nope"}`))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"entry-1"}`))
			}))
			defer srv.Close()
			logger, logs := newBufferLogger()
			c := NewClient(Config{BaseURL: srv.URL, MaxAttempts: 3, RetryBase: time.Millisecond, RetryMax: time.Millisecond, Logger: logger})
			defer c.Close()
			done := make(chan entryResult, 1)
			c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-4xx"},
				func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
			res := waitChan(t, done)
			if tc.wantOK {
				if res.err != nil || res.resp.ID != "entry-1" {
					t.Fatalf("result = %+v, %v; want success", res.resp, res.err)
				}
			} else {
				var apiErr *APIError
				if !errors.As(res.err, &apiErr) || apiErr.StatusCode != tc.failStatus {
					t.Fatalf("error = %v, want *APIError %d", res.err, tc.failStatus)
				}
				if !strings.Contains(logs.String(), "ext-4xx") {
					t.Errorf("drop log missing external_id:\n%s", logs.String())
				}
			}
			if got := attempts.Load(); got != tc.wantTries {
				t.Errorf("attempts = %d, want %d", got, tc.wantTries)
			}
		})
	}
}

func TestFIFOAndHeadOfLineRetry(t *testing.T) {
	var mu sync.Mutex
	var seq []string
	failedFirst := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExternalID string `json:"external_id"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		seq = append(seq, req.ExternalID)
		fail := req.ExternalID == "ext-1" && !failedFirst
		if fail {
			failedFirst = true
		}
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-` + req.ExternalID + `"}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL, RetryBase: time.Millisecond, RetryMax: time.Millisecond})
	defer c.Close()
	done := make(chan entryResult, 3)
	for _, ext := range []string{"ext-1", "ext-2", "ext-3"} {
		c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: ext},
			func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	}
	var gotOrder []string
	for i := 0; i < 3; i++ {
		res := waitChan(t, done)
		if res.err != nil {
			t.Fatalf("entry %d error: %v", i, res.err)
		}
		gotOrder = append(gotOrder, res.resp.ID)
	}
	wantOrder := []string{"id-ext-1", "id-ext-2", "id-ext-3"}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Errorf("callback order = %v, want %v", gotOrder, wantOrder)
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	wantSeq := []string{"ext-1", "ext-1", "ext-2", "ext-3"}
	if len(seq) != len(wantSeq) {
		t.Fatalf("request sequence = %v, want %v", seq, wantSeq)
	}
	for i := range wantSeq {
		if seq[i] != wantSeq[i] {
			t.Errorf("request sequence = %v, want %v", seq, wantSeq)
			break
		}
	}
}

// TestDedupeExternalIDOnRetry simulates the server committing the entry and
// then losing the response (500): the retry carries the same external_id and
// identical payload, and the server replays the existing entry (200).
func TestDedupeExternalIDOnRetry(t *testing.T) {
	var mu sync.Mutex
	entries := map[string]string{}
	createdCount := 0
	var bodies [][]byte
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var req struct {
			ExternalID string `json:"external_id"`
		}
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		bodies = append(bodies, data)
		attempts++
		id, exists := entries[req.ExternalID]
		if !exists {
			id = "entry-1"
			entries[req.ExternalID] = id
			createdCount++
		}
		attempt := attempts
		mu.Unlock()
		if attempt == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"lost response"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"` + id + `","external_id":"` + req.ExternalID + `","status":"OPEN"}`))
	}))
	defer srv.Close()

	c := NewClient(Config{BaseURL: srv.URL, RetryBase: time.Millisecond, RetryMax: time.Millisecond})
	defer c.Close()
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{
		Symbol: "AAPL", Side: "LONG", Quantity: 2, Price: 100.25,
		ExecutedAt: testTime, OrderRef: "ord-1", ExternalID: "fill-1",
	}, func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err != nil {
		t.Fatalf("CreateEntry error: %v", res.err)
	}
	if res.resp.ID != "entry-1" || res.resp.ExternalID != "fill-1" {
		t.Errorf("response = %+v", res.resp)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
	if len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) {
		t.Errorf("retry payload changed:\n0: %s\n1: %s", bodies[0], bodies[1])
	}
	if createdCount != 1 || len(entries) != 1 {
		t.Errorf("server created %d entries (map %v), want 1", createdCount, entries)
	}
}

func TestBufferFullNonBlockingDrop(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer doRelease()

	var mu sync.Mutex
	var seen []string
	var startOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExternalID string `json:"external_id"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		seen = append(seen, req.ExternalID)
		mu.Unlock()
		startOnce.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-` + req.ExternalID + `","external_id":"` + req.ExternalID + `"}`))
	}))
	defer srv.Close()

	logger, logs := newBufferLogger()
	c := NewClient(Config{BaseURL: srv.URL, QueueSize: 1, Logger: logger})
	defer c.Close()

	done := make(chan entryResult, 2)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-1"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never sent first request")
	}
	// Worker is blocked on ext-1; ext-2 occupies the single buffer slot.
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-2"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })

	// ext-3 must return immediately and be dropped with the callback error.
	var overflowErr error
	start := time.Now()
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-3"},
		func(resp EntryResponse, err error) { overflowErr = err })
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Errorf("enqueue on full buffer blocked for %v", elapsed)
	}
	if !errors.Is(overflowErr, ErrQueueFull) {
		t.Errorf("overflow callback err = %v, want ErrQueueFull", overflowErr)
	}
	logText := logs.String()
	if !strings.Contains(logText, "queue full") || !strings.Contains(logText, "ext-3") {
		t.Errorf("expected queue-full log with external_id, got:\n%s", logText)
	}

	// Unblock: ext-1 and ext-2 proceed; ext-3 was never sent.
	doRelease()
	got := map[string]string{}
	for i := 0; i < 2; i++ {
		res := waitChan(t, done)
		if res.err != nil {
			t.Fatalf("queued entry error: %v", res.err)
		}
		got[res.resp.ExternalID] = res.resp.ID
	}
	if got["ext-1"] != "id-ext-1" || got["ext-2"] != "id-ext-2" {
		t.Errorf("unexpected queued results: %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "ext-1" || seen[1] != "ext-2" {
		t.Errorf("server saw %v, want [ext-1 ext-2]", seen)
	}
}

func TestShutdownFlushesQueueAndRejectsNewWork(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExternalID string `json:"external_id"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req)
		mu.Lock()
		seen = append(seen, req.ExternalID)
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-` + req.ExternalID + `"}`))
	}))
	defer srv.Close()

	logger, logs := newBufferLogger()
	c := NewClient(Config{BaseURL: srv.URL, QueueSize: 16, Logger: logger})
	done := make(chan entryResult, 5)
	for _, ext := range []string{"ext-1", "ext-2", "ext-3", "ext-4", "ext-5"} {
		c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: ext},
			func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown error: %v", err)
	}
	for i := 0; i < 5; i++ {
		res := waitChan(t, done)
		if res.err != nil {
			t.Fatalf("flushed entry error: %v", res.err)
		}
	}
	if c.Enabled() {
		t.Error("client should be disabled after Shutdown")
	}
	mu.Lock()
	if len(seen) != 5 {
		t.Errorf("server saw %d entries, want 5", len(seen))
	}
	for i, ext := range []string{"ext-1", "ext-2", "ext-3", "ext-4", "ext-5"} {
		if i < len(seen) && seen[i] != ext {
			t.Errorf("order[%d] = %q, want %q", i, seen[i], ext)
		}
	}
	mu.Unlock()

	// Enqueue after Shutdown fails synchronously with ErrClosed.
	var closedErr error
	called := false
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-late"},
		func(resp EntryResponse, err error) { called = true; closedErr = err })
	if !called || !errors.Is(closedErr, ErrClosed) {
		t.Errorf("post-shutdown callback called=%v err=%v, want ErrClosed", called, closedErr)
	}
	if !strings.Contains(logs.String(), "client closed") || !strings.Contains(logs.String(), "ext-late") {
		t.Errorf("expected closed drop log, got:\n%s", logs.String())
	}
}

func TestCloseFlushes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExternalID string `json:"external_id"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-` + req.ExternalID + `"}`))
	}))
	defer srv.Close()
	c := NewClient(Config{BaseURL: srv.URL})
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-close"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	if err := c.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	res := waitChan(t, done)
	if res.err != nil || res.resp.ID != "id-ext-close" {
		t.Fatalf("Close flush result = %+v, %v", res.resp, res.err)
	}
}

func TestShutdownCancelsPendingRetry(t *testing.T) {
	firstAttempt := make(chan struct{})
	var once sync.Once
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readJSONBody(t, r)
		attempts.Add(1)
		once.Do(func() { close(firstAttempt) })
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	logger, logs := newBufferLogger()
	c := NewClient(Config{
		BaseURL:     srv.URL,
		RetryBase:   time.Second,
		RetryMax:    time.Second,
		MaxAttempts: 10,
		Logger:      logger,
	})
	done := make(chan entryResult, 2)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-pending"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-queued"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	select {
	case <-firstAttempt:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never attempted first request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("Shutdown took %v, want ~50ms (pending 1s backoff canceled)", elapsed)
	}
	for i := 0; i < 2; i++ {
		res := waitChan(t, done)
		if res.err == nil || !errors.Is(res.err, context.Canceled) {
			t.Errorf("entry %d error = %v, want context.Canceled", i, res.err)
		}
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1 (no retry after shutdown cancel)", got)
	}
	if !strings.Contains(logs.String(), "dropping event after failure") || !strings.Contains(logs.String(), "ext-pending") {
		t.Errorf("expected drop log, got:\n%s", logs.String())
	}
}

func TestConcurrentEnqueueAndShutdownRace(t *testing.T) {
	var serverCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExternalID string `json:"external_id"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req)
		serverCount.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"id-` + req.ExternalID + `"}`))
	}))
	defer srv.Close()

	const workers = 8
	const perWorker = 25
	var callbacks atomic.Int32
	var successes atomic.Int32
	var unexpectedErr atomic.Int32

	c := NewClient(Config{BaseURL: srv.URL, QueueSize: 1024})
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < perWorker; i++ {
				ext := strings.Join([]string{"w", string(rune('0' + w)), "i", string(rune('0' + i/10)), string(rune('0' + i%10))}, "-")
				c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: ext},
					func(resp EntryResponse, err error) {
						callbacks.Add(1)
						if err == nil {
							successes.Add(1)
						} else if !errors.Is(err, ErrClosed) {
							unexpectedErr.Add(1)
						}
					})
			}
		}(w)
	}
	close(start)
	time.Sleep(2 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown error: %v", err)
	}
	wg.Wait()

	total := int32(workers * perWorker)
	if got := callbacks.Load(); got != total {
		t.Errorf("callbacks = %d, want %d", got, total)
	}
	if got := unexpectedErr.Load(); got != 0 {
		t.Errorf("unexpected callback errors = %d", got)
	}
	if got := successes.Load(); got != serverCount.Load() {
		t.Errorf("successes = %d, server requests = %d; want equal", got, serverCount.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIsRetryable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"parse url error", &url.Error{Op: "parse", URL: "http://[::1", Err: errors.New("missing ']'")}, false},
		{"network url error", &url.Error{Op: "Post", URL: "http://x", Err: errors.New("connection refused")}, true},
		{"context canceled", context.Canceled, false},
		{"400", &APIError{StatusCode: 400}, false},
		{"408", &APIError{StatusCode: 408}, true},
		{"409", &APIError{StatusCode: 409}, false},
		{"429", &APIError{StatusCode: 429}, true},
		{"500", &APIError{StatusCode: 500}, true},
		{"503", &APIError{StatusCode: 503}, true},
		{"other transport error", errors.New("eof"), true},
	}
	for _, tc := range cases {
		if got := isRetryable(tc.err); got != tc.want {
			t.Errorf("%s: isRetryable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNetworkErrorRetried(t *testing.T) {
	var attempts atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return nil, errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	})}
	logger, logs := newBufferLogger()
	c := NewClient(Config{
		BaseURL:     "http://tracker.invalid",
		HTTPClient:  hc,
		MaxAttempts: 3,
		RetryBase:   time.Millisecond,
		RetryMax:    time.Millisecond,
		Logger:      logger,
	})
	defer c.Close()
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-network"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err == nil || !strings.Contains(res.err.Error(), "connection refused") {
		t.Fatalf("error = %v, want connection refused", res.err)
	}
	if got := attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3", got)
	}
	if !strings.Contains(logs.String(), "dropping event after failure") || !strings.Contains(logs.String(), "ext-network") {
		t.Errorf("expected drop log with external_id, got:\n%s", logs.String())
	}
}

func TestMalformedURLNotRetried(t *testing.T) {
	var calls atomic.Int32
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("transport should not be called")
	})}
	logger, logs := newBufferLogger()
	c := NewClient(Config{
		BaseURL:     "http://[::1",
		HTTPClient:  hc,
		MaxAttempts: 3,
		RetryBase:   500 * time.Millisecond,
		RetryMax:    500 * time.Millisecond,
		Logger:      logger,
	})
	defer c.Close()
	done := make(chan entryResult, 1)
	start := time.Now()
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-badurl"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err == nil {
		t.Fatal("expected error for malformed URL")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Errorf("dropped after %v, want immediate (no retry backoff)", elapsed)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("transport calls = %d, want 0", got)
	}
	if strings.Contains(logs.String(), "retrying") {
		t.Errorf("malformed URL should not be retried, got:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "dropping event after failure") || !strings.Contains(logs.String(), "ext-badurl") {
		t.Errorf("expected drop log with external_id, got:\n%s", logs.String())
	}
}

func TestMalformed2xxBodyNotRetried(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readJSONBody(t, r)
		attempts.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`not-json`))
	}))
	defer srv.Close()
	logger, logs := newBufferLogger()
	c := NewClient(Config{
		BaseURL:     srv.URL,
		MaxAttempts: 4,
		RetryBase:   time.Millisecond,
		RetryMax:    time.Millisecond,
		Logger:      logger,
	})
	defer c.Close()
	done := make(chan entryResult, 1)
	c.CreateEntry("trk-1", EntryRequest{Symbol: "AAPL", Side: "LONG", Quantity: 1, Price: 100, ExecutedAt: testTime, ExternalID: "ext-badjson"},
		func(resp EntryResponse, err error) { done <- entryResult{resp, err} })
	res := waitChan(t, done)
	if res.err == nil || !strings.Contains(res.err.Error(), "decode create entry response") {
		t.Fatalf("error = %v, want decode error", res.err)
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
	if strings.Contains(logs.String(), "retrying") {
		t.Errorf("malformed 2xx body should not be retried, got:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "dropping event after failure") || !strings.Contains(logs.String(), "ext-badjson") {
		t.Errorf("expected drop log with external_id, got:\n%s", logs.String())
	}
}

func TestTruncateUTF8(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello world", 5, "hello..."},
		{"a" + strings.Repeat("é", 10), 2, "a..."},
		{strings.Repeat("é", 300), 7, "ééé..."},
		{"€€€", 4, "€..."},
	}
	for _, tc := range cases {
		got := truncate(tc.in, tc.max)
		if got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("truncate(%q, %d) produced invalid UTF-8: %q", tc.in, tc.max, got)
		}
	}
}
