// Package middleware provides HTTP middleware for the trade tracker API:
// request correlation ids, X-Actor resolution, request logging and
// Idempotency-Key replay.
//
// Recommended chain order:
//
//	RequestID → Actor → Idempotency → RequestLogging → mux
//
// RequestLogging must be innermost, directly wrapping the ServeMux, so it
// sees r.Pattern populated by the router. Idempotency intercepts replays and
// conflicts before RequestLogging and logs those events itself.
//
// Actor rejects an unknown X-Actor with a 400 invalid_actor error envelope on
// every method (fail fast) so handlers/services never receive an invalid
// actor; LedgerService still validates normalizeActor as defense in depth.
package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	loggingsdk "github.com/marcuspeh/logging/sdk/go"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

const (
	// RequestIDHeader is the inbound/outbound correlation id header, matching
	// config_store.
	RequestIDHeader = "X-Request-ID"
	// ActorHeader carries who performed a mutation: api, ui or framework.
	ActorHeader = "X-Actor"
)

// RequestID mirrors config_store's correlation middleware: it reuses the
// inbound X-Request-ID when non-empty, otherwise generates a fresh
// loggingsdk.NewLogID(). The resolved id is bound to the request context via
// loggingsdk.WithLogID (so slog and the logging SDK carry it as log_id) and
// echoed on the response header before the handler runs.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get(RequestIDHeader))
		if id == "" {
			id = loggingsdk.NewLogID()
		}
		w.Header().Set(RequestIDHeader, id)
		ctx := loggingsdk.WithLogID(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequestIDFromContext returns the correlation id bound by RequestID, or ""
// when the context carries none.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(loggingsdk.LogIDKey).(string)
	return id
}

type actorContextKey struct{}

// Actor resolves the X-Actor header (api, ui or framework; trimmed and
// case-insensitive) and stores it on the request context. Absent or empty
// defaults to api. Unknown values are rejected fail-fast on every method with
// a 400 error envelope
// {"error":"invalid_actor","message":...,"details":{"actor":...}} so handlers
// and services never see an invalid actor; services still validate
// normalizeActor as defense in depth. X-Actor is not part of the idempotency
// request hash.
func Actor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimSpace(r.Header.Get(ActorHeader))
		actor := core.ActorAPI
		if raw != "" {
			actor = core.Actor(strings.ToLower(raw))
			if !actor.Valid() {
				writeError(w, http.StatusBadRequest, "invalid_actor",
					"actor must be api, ui or framework",
					map[string]any{"actor": raw})
				return
			}
		}
		ctx := context.WithValue(r.Context(), actorContextKey{}, actor)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ActorFromContext returns the actor resolved by Actor, defaulting to api
// when the context carries none.
func ActorFromContext(ctx context.Context) core.Actor {
	if ctx != nil {
		if actor, ok := ctx.Value(actorContextKey{}).(core.Actor); ok && actor.Valid() {
			return actor
		}
	}
	return core.ActorAPI
}

// RequestLogging logs one structured line per request with request_id,
// method, route, path, status and latency_ms. A nil logger uses
// slog.Default(). Place it innermost, directly wrapping the ServeMux, in the
// chain RequestID → Actor → Idempotency → RequestLogging → mux: RequestID
// binds request_id and the logging SDK log_id on the context, and wrapping the
// mux directly lets it read r.Pattern after routing. Requests intercepted by
// Idempotency (replay/conflict/in-progress) never reach RequestLogging and are
// logged by the idempotency middleware itself.
func RequestLogging(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			route := r.Pattern
			if route == "" {
				route = r.URL.Path
			}
			logger.InfoContext(r.Context(), "http request",
				"request_id", RequestIDFromContext(r.Context()),
				"method", r.Method,
				"route", route,
				"path", r.URL.Path,
				"status", sw.statusCode(),
				"latency_ms", float64(time.Since(start).Microseconds())/1000,
			)
		})
	}
}

// statusWriter records the response status for request logging while passing
// through to the underlying writer.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(p []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(p)
}

func (s *statusWriter) statusCode() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// errorEnvelope is the API error body from tech design §8:
// {"error":"machine_code","message":"...","details":{...}}.
type errorEnvelope struct {
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorEnvelope{
		Error:   code,
		Message: message,
		Details: details,
	})
}
