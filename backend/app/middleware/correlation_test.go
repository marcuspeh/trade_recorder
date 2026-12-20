package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	loggingsdk "github.com/marcuspeh/logging/sdk/go"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

var generatedLogIDPattern = regexp.MustCompile(`^\d{8}-\d{4}-[0-9a-z]{6}$`)

// ctxIDHandler captures the loggingsdk.LogIDKey value seen on the record's
// context, mimicking logging_setup's logIDHandler.
type ctxIDHandler struct {
	seen string
}

func (h *ctxIDHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *ctxIDHandler) Handle(ctx context.Context, _ slog.Record) error {
	h.seen, _ = ctx.Value(loggingsdk.LogIDKey).(string)
	return nil
}

func (h *ctxIDHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *ctxIDHandler) WithGroup(string) slog.Handler      { return h }

func TestRequestIDInbound(t *testing.T) {
	var gotCtxLID, gotGetter string
	logHandler := &ctxIDHandler{}
	logger := slog.New(logHandler)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGetter = RequestIDFromContext(r.Context())
		gotCtxLID, _ = r.Context().Value(loggingsdk.LogIDKey).(string)
		logger.InfoContext(r.Context(), "inside handler")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("ok"))
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/ping", nil)
	req.Header.Set(RequestIDHeader, "req-inbound-1")
	rec := httptest.NewRecorder()
	RequestID(handler).ServeHTTP(rec, req)

	if gotGetter != "req-inbound-1" {
		t.Errorf("RequestIDFromContext = %q, want req-inbound-1", gotGetter)
	}
	if gotCtxLID != "req-inbound-1" {
		t.Errorf("ctx LogIDKey = %q, want req-inbound-1", gotCtxLID)
	}
	if logHandler.seen != "req-inbound-1" {
		t.Errorf("logger context log id = %q, want req-inbound-1", logHandler.seen)
	}
	if got := rec.Header().Get(RequestIDHeader); got != "req-inbound-1" {
		t.Errorf("response X-Request-ID = %q, want req-inbound-1", got)
	}
	if rec.Code != http.StatusAccepted {
		t.Errorf("status = %d, want 202", rec.Code)
	}
	if rec.Body.String() != "ok" {
		t.Errorf("body = %q, want ok", rec.Body.String())
	}
}

func TestRequestIDGenerated(t *testing.T) {
	var seen []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, RequestIDFromContext(r.Context()))
	})

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		RequestID(handler).ServeHTTP(rec, req)

		header := rec.Header().Get(RequestIDHeader)
		if header == "" {
			t.Fatalf("request %d: response X-Request-ID is empty", i)
		}
		if !generatedLogIDPattern.MatchString(header) {
			t.Errorf("request %d: generated id %q does not match %s", i, header, generatedLogIDPattern)
		}
		if seen[i] != header {
			t.Errorf("request %d: context id %q != response header %q", i, seen[i], header)
		}
	}
	if seen[0] == seen[1] {
		t.Errorf("two requests got the same generated id %q", seen[0])
	}
}

func TestRequestIDEmptyHeaderGenerates(t *testing.T) {
	for _, val := range []string{"", "   "} {
		var got string
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = RequestIDFromContext(r.Context())
		})
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(RequestIDHeader, val)
		rec := httptest.NewRecorder()
		RequestID(handler).ServeHTTP(rec, req)
		if !generatedLogIDPattern.MatchString(got) {
			t.Errorf("header %q: context id %q not generated", val, got)
		}
		if rec.Header().Get(RequestIDHeader) != got {
			t.Errorf("header %q: response header %q != context id %q", val, rec.Header().Get(RequestIDHeader), got)
		}
	}
}

func TestRequestIDFromContextNoValue(t *testing.T) {
	if got := RequestIDFromContext(nil); got != "" {
		t.Errorf("RequestIDFromContext(nil) = %q, want empty", got)
	}
	if got := RequestIDFromContext(context.Background()); got != "" {
		t.Errorf("RequestIDFromContext(background) = %q, want empty", got)
	}
}

func decodeErrorEnvelope(t *testing.T, body []byte) struct {
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
} {
	t.Helper()
	var env struct {
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode error envelope %q: %v", body, err)
	}
	return env
}

func TestActor(t *testing.T) {
	tests := []struct {
		name       string
		header     string
		wantStatus int
		wantActor  core.Actor
	}{
		{"absent defaults api", "", http.StatusOK, core.ActorAPI},
		{"empty defaults api", "   ", http.StatusOK, core.ActorAPI},
		{"api", "api", http.StatusOK, core.ActorAPI},
		{"ui", "ui", http.StatusOK, core.ActorUI},
		{"framework", "framework", http.StatusOK, core.ActorFramework},
		{"trimmed and case insensitive", "  FrAmEwOrK  ", http.StatusOK, core.ActorFramework},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got core.Actor
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				got = ActorFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
			if tc.header != "" {
				req.Header.Set(ActorHeader, tc.header)
			}
			rec := httptest.NewRecorder()
			Actor(handler).ServeHTTP(rec, req)

			if !called {
				t.Fatal("handler was not called")
			}
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if got != tc.wantActor {
				t.Errorf("ActorFromContext = %q, want %q", got, tc.wantActor)
			}
		})
	}
}

func TestActorInvalid(t *testing.T) {
	tests := []struct {
		name     string
		header   string
		wantEcho string
	}{
		{"unknown", "admin", "admin"},
		{"uppercase unknown", "  BOT  ", "BOT"},
		{"partial", "framework2", "framework2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
			})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
			req.Header.Set(ActorHeader, tc.header)
			rec := httptest.NewRecorder()
			Actor(handler).ServeHTTP(rec, req)

			if called {
				t.Fatal("handler called for invalid actor")
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			env := decodeErrorEnvelope(t, rec.Body.Bytes())
			if env.Error != "invalid_actor" {
				t.Errorf("error = %q, want invalid_actor", env.Error)
			}
			if env.Message == "" {
				t.Error("message is empty")
			}
			if got, _ := env.Details["actor"].(string); got != tc.wantEcho {
				t.Errorf("details.actor = %v, want %q", env.Details["actor"], tc.wantEcho)
			}
		})
	}
}

func TestActorFromContextDefault(t *testing.T) {
	if got := ActorFromContext(nil); got != core.ActorAPI {
		t.Errorf("ActorFromContext(nil) = %q, want api", got)
	}
	if got := ActorFromContext(context.Background()); got != core.ActorAPI {
		t.Errorf("ActorFromContext(background) = %q, want api", got)
	}
}

func TestRequestLogging(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/trackers/k1/entries?x=1", nil)
	req.Header.Set(RequestIDHeader, "rid-log")
	rec := httptest.NewRecorder()
	RequestID(RequestLogging(logger)(handler)).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("decode log line %q: %v", buf.String(), err)
	}
	if entry["msg"] != "http request" {
		t.Errorf("msg = %v, want http request", entry["msg"])
	}
	if entry["request_id"] != "rid-log" {
		t.Errorf("request_id = %v, want rid-log", entry["request_id"])
	}
	if entry["method"] != http.MethodPost {
		t.Errorf("method = %v, want POST", entry["method"])
	}
	if entry["path"] != "/api/v1/trackers/k1/entries" {
		t.Errorf("path = %v, want /api/v1/trackers/k1/entries", entry["path"])
	}
	if entry["route"] != "/api/v1/trackers/k1/entries" {
		t.Errorf("route = %v, want path fallback", entry["route"])
	}
	if entry["status"] != float64(http.StatusCreated) {
		t.Errorf("status = %v, want 201", entry["status"])
	}
	if _, ok := entry["latency_ms"]; !ok {
		t.Error("latency_ms missing from log line")
	}
}

func TestRequestLoggingDefaultsStatusOK(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	RequestLogging(logger)(handler).ServeHTTP(rec, req)

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("decode log line %q: %v", buf.String(), err)
	}
	if entry["status"] != float64(http.StatusOK) {
		t.Errorf("status = %v, want 200", entry["status"])
	}
}

func TestRequestLoggingUsesRoutePattern(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/trackers/{key}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/trackers/k1", nil)
	rec := httptest.NewRecorder()
	RequestLogging(logger)(mux).ServeHTTP(rec, req)

	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("decode log line %q: %v", buf.String(), err)
	}
	if entry["route"] != "POST /api/v1/trackers/{key}" {
		t.Errorf("route = %v, want POST /api/v1/trackers/{key}", entry["route"])
	}
	if entry["path"] != "/api/v1/trackers/k1" {
		t.Errorf("path = %v, want /api/v1/trackers/k1", entry["path"])
	}
}
