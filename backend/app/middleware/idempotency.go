package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"

	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// IdempotencyKeyHeader is the client-supplied replay key header.
const IdempotencyKeyHeader = "Idempotency-Key"

// DefaultMaxBodyBytes is the default maximum request body size accepted on
// idempotent POST/PUT requests (2 MiB). It matches the API handlers' body
// limit so the middleware never buffers more than a handler would accept.
const DefaultMaxBodyBytes int64 = 2 << 20

// maxIdempotencyKeyLen matches idempotency_keys.key VARCHAR(255).
const maxIdempotencyKeyLen = 255

const (
	// defaultReservationTTL bounds how long a crashed handler can block
	// retries for an Idempotency-Key. It must stay above the expected handler
	// duration: reclaiming a placeholder for a slow handler still running
	// could let a duplicate execute the mutation twice.
	defaultReservationTTL = 60 * time.Second
	// defaultCleanupTimeout bounds Complete/Release (and stale/panic cleanup)
	// so a slow database cannot delay returning the handler response.
	defaultCleanupTimeout = 5 * time.Second
	// maxReservationAttempts bounds the Get/Reserve loop when placeholders
	// are stale or a concurrent reservation race resolves between calls.
	maxReservationAttempts = 3
)

var (
	// ErrNotFound is returned by IdempotencyStore.Get when no record exists
	// for the key.
	ErrNotFound = errors.New("middleware: idempotency key not found")
	// ErrDuplicateKey is returned by IdempotencyStore.Reserve when a
	// concurrent request already reserved or completed the key (primary-key
	// conflict).
	ErrDuplicateKey = errors.New("middleware: idempotency key already exists")
)

// IdempotencyStore is the persistence contract for the Idempotency-Key replay
// store.
//
// Get returns ErrNotFound when the key is absent. A row with status_code 0
// is an in-progress reservation.
//
// Reserve inserts a placeholder row (status_code 0, response_body NULL,
// created_at from rec.CreatedAt as the ownership token) and returns
// ErrDuplicateKey on a primary-key conflict.
//
// Complete updates a placeholder row owned by createdAt (WHERE key = ? AND
// status_code = 0 AND created_at = ?) with the persisted status code and JSON
// response body (nil for an empty body). Updating 0 rows is benign.
//
// Release deletes an incomplete placeholder row owned by createdAt (WHERE
// key = ? AND status_code = 0 AND created_at = ?); completed rows and another
// reservation's placeholder are never removed.
//
// ReleaseStale deletes an incomplete placeholder whose created_at <= cutoff
// (WHERE key = ? AND status_code = 0 AND created_at <= ?) and reports whether
// a row was deleted, so a stale reclaim cannot delete a successor's fresh
// reservation.
type IdempotencyStore interface {
	Get(ctx context.Context, key string) (*models.IdempotencyKey, error)
	Reserve(ctx context.Context, rec models.IdempotencyKey) error
	Complete(ctx context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error
	Release(ctx context.Context, key string, createdAt time.Time) error
	ReleaseStale(ctx context.Context, key string, cutoff time.Time) (bool, error)
}

// RepoIdempotencyStore adapts repositories.IdempotencyRepo to
// IdempotencyStore for production wiring.
type RepoIdempotencyStore struct {
	repo *repositories.IdempotencyRepo
}

// NewRepoIdempotencyStore wraps repo as an IdempotencyStore.
func NewRepoIdempotencyStore(repo *repositories.IdempotencyRepo) *RepoIdempotencyStore {
	return &RepoIdempotencyStore{repo: repo}
}

// Get translates repositories.ErrNotFound to ErrNotFound.
func (s *RepoIdempotencyStore) Get(ctx context.Context, key string) (*models.IdempotencyKey, error) {
	rec, err := s.repo.Get(ctx, key)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return rec, nil
}

// Reserve translates a MySQL duplicate-key error (1062) to an error wrapping
// both ErrDuplicateKey and the original MySQL error.
func (s *RepoIdempotencyStore) Reserve(ctx context.Context, rec models.IdempotencyKey) error {
	return mapDuplicateKey(s.repo.Reserve(ctx, rec))
}

// Complete updates the reserved row (matched by its created_at token) with
// the response status and body.
func (s *RepoIdempotencyStore) Complete(ctx context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	return s.repo.Complete(ctx, key, createdAt, statusCode, responseBody)
}

// Release deletes an incomplete reservation matched by its created_at token.
func (s *RepoIdempotencyStore) Release(ctx context.Context, key string, createdAt time.Time) error {
	return s.repo.Release(ctx, key, createdAt)
}

// ReleaseStale deletes an incomplete reservation at or before cutoff.
func (s *RepoIdempotencyStore) ReleaseStale(ctx context.Context, key string, cutoff time.Time) (bool, error) {
	return s.repo.ReleaseStale(ctx, key, cutoff)
}

func mapDuplicateKey(err error) error {
	if err == nil {
		return nil
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return fmt.Errorf("%w: %w", ErrDuplicateKey, err)
	}
	return err
}

// IdempotencyOption configures the idempotency middleware.
type IdempotencyOption func(*idempotencyConfig)

type idempotencyConfig struct {
	logger         *slog.Logger
	reservationTTL time.Duration
	cleanupTimeout time.Duration
	maxBodyBytes   int64
}

// WithIdempotencyLogger overrides the logger used for replay/conflict events
// and store warnings.
func WithIdempotencyLogger(logger *slog.Logger) IdempotencyOption {
	return func(c *idempotencyConfig) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithReservationTTL sets how long an incomplete placeholder (status_code 0)
// is considered live before a duplicate request may reclaim it. Defaults to
// 60s. Keep it above the expected handler duration: a shorter TTL recovers
// crashed-handler keys sooner, but reclaiming a placeholder for a slow
// handler still running could let a duplicate execute the mutation twice.
// Non-positive values are ignored.
func WithReservationTTL(d time.Duration) IdempotencyOption {
	return func(c *idempotencyConfig) {
		if d > 0 {
			c.reservationTTL = d
		}
	}
}

// WithCleanupTimeout bounds Complete/Release (and stale-placeholder and
// post-panic cleanup) so a slow database cannot delay the handler response.
// Defaults to 5s. Non-positive values are ignored.
func WithCleanupTimeout(d time.Duration) IdempotencyOption {
	return func(c *idempotencyConfig) {
		if d > 0 {
			c.cleanupTimeout = d
		}
	}
}

// WithMaxBodyBytes overrides the maximum request body size accepted on
// idempotent POST/PUT requests. Defaults to DefaultMaxBodyBytes (2 MiB),
// matching the API handlers' limit. Non-positive values are ignored.
func WithMaxBodyBytes(n int64) IdempotencyOption {
	return func(c *idempotencyConfig) {
		if n > 0 {
			c.maxBodyBytes = n
		}
	}
}

// cleanupContext returns the request context without cancellation (the
// handler already finished or panicked) bounded by cleanupTimeout.
func (c *idempotencyConfig) cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), c.cleanupTimeout)
}

// NewIdempotencyMiddleware returns middleware enforcing Idempotency-Key
// replay on POST and PUT requests. Place it inside RequestID and Actor and
// outside RequestLogging:
//
//	RequestID → Actor → Idempotency → RequestLogging → mux
//
// Behaviour:
//   - Methods other than POST/PUT, and requests without a non-empty
//     Idempotency-Key header (trimmed), pass through untouched.
//   - The key is limited to 255 characters (idempotency_keys.key VARCHAR(255));
//     longer keys get a 400 invalid_idempotency_key error envelope.
//   - POST/PUT bodies carrying an Idempotency-Key are read with a size cap
//     (DefaultMaxBodyBytes, 2 MiB, override WithMaxBodyBytes) before hashing.
//     At most limit+1 bytes are read; a larger body returns 413
//     request_too_large as a JSON error envelope without running the handler
//     or touching the idempotency store (no reservation is left behind).
//   - The request hash is SHA-256 hex of method + "\n" + URL path + "\n" +
//     request body (query string and all headers, including X-Actor, are
//     excluded).
//   - An existing completed record with the same method, path and hash
//     replays the stored status code and body (Content-Type application/json)
//     without invoking the handler. The stored status is returned (201 for a
//     created resource): per tech design §8 the middleware returns stored
//     status/body; the PRD's "200 on idempotent replay" applies to
//     external_id dedupe inside handlers. A mismatch returns 409
//     idempotency_conflict. An incomplete placeholder (status_code 0) returns
//     409 idempotency_conflict with message "request with this Idempotency-Key
//     is in progress" unless its CreatedAt is older than the reservation TTL
//     (default 60s, WithReservationTTL); zero CreatedAt is treated as fresh.
//     A stale placeholder is reclaimed with ReleaseStale (DELETE WHERE key = ?
//     AND status_code = 0 AND created_at <= now-TTL), which cannot delete a
//     successor's fresh reservation, and the Get/Reserve flow is retried
//     within a bounded loop.
//   - When no record exists, the key is reserved BEFORE the handler runs so
//     concurrent duplicates cannot both execute the mutation. Reserve writes
//     an explicit created_at token (UTC truncated to the millisecond); every
//     later Complete/Release matches that token so an old owner can never
//     affect a successor's reservation. If Reserve races (ErrDuplicateKey),
//     or a re-read returns ErrNotFound because the racing request released,
//     the Get/Reserve step is retried (up to 3 attempts). On exhaustion a
//     final Get classifies the key: completed match replays, mismatch → 409,
//     placeholder → 409 in-progress; 500 only if that Get fails.
//   - The handler runs with its body restored. Only 2xx responses (200–299)
//     are completed and stored; 1xx/3xx/4xx/5xx release the reservation so
//     retries re-run the handler (5xx in particular are never stored).
//     Non-JSON non-empty 2xx bodies are logged and the reservation released.
//     Empty 2xx bodies are stored as NULL. 409 idempotency conflicts are
//     generated by the middleware and never stored.
//   - If the handler panics while the reservation is held, the reservation is
//     released best-effort (bounded cleanup context) and the panic is
//     re-raised so net/http still handles it.
//   - Complete and Release run on context.WithTimeout(context.WithoutCancel(
//     request ctx), cleanupTimeout) (default 5s, WithCleanupTimeout) so a
//     disconnected client or slow database cannot leave a placeholder or
//     indefinitely delay the response.
//   - A lookup/reserve failure returns 500 internal_error. A Complete failure
//     is logged, the reservation is released best-effort, and the handler's
//     response is still returned.
//   - Replay, conflict and in-progress events are logged with request_id,
//     method, path, status and replayed so requests intercepted before
//     RequestLogging remain observable.
func NewIdempotencyMiddleware(store IdempotencyStore, opts ...IdempotencyOption) func(http.Handler) http.Handler {
	if store == nil {
		panic("middleware: nil IdempotencyStore")
	}
	cfg := idempotencyConfig{
		logger:         slog.Default(),
		reservationTTL: defaultReservationTTL,
		cleanupTimeout: defaultCleanupTimeout,
		maxBodyBytes:   DefaultMaxBodyBytes,
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost && r.Method != http.MethodPut {
				next.ServeHTTP(w, r)
				return
			}
			key := strings.TrimSpace(r.Header.Get(IdempotencyKeyHeader))
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			if utf8.RuneCountInString(key) > maxIdempotencyKeyLen {
				writeError(w, http.StatusBadRequest, "invalid_idempotency_key",
					"Idempotency-Key must be at most 255 characters",
					map[string]any{"max_length": maxIdempotencyKeyLen})
				return
			}

			body, err := readRequestBody(r, cfg.maxBodyBytes)
			if err != nil {
				if errors.Is(err, errBodyTooLarge) {
					cfg.logger.WarnContext(r.Context(), "request body too large",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key,
						"max_bytes", cfg.maxBodyBytes)
					writeError(w, http.StatusRequestEntityTooLarge, "request_too_large",
						fmt.Sprintf("request body must be at most %d bytes", cfg.maxBodyBytes),
						map[string]any{"max_bytes": cfg.maxBodyBytes})
					return
				}
				writeError(w, http.StatusBadRequest, "invalid_request",
					"failed to read request body", nil)
				return
			}
			hash := requestHash(r.Method, r.URL.Path, body)

			var reservedAt time.Time
			for attempt := 1; ; attempt++ {
				rec, getErr := store.Get(r.Context(), key)
				if getErr == nil && rec != nil {
					if rec.StatusCode == 0 {
						if !isStale(rec.CreatedAt, cfg.reservationTTL) {
							writeInProgressConflict(w, r, key, cfg.logger)
							return
						}
						if attempt >= maxReservationAttempts {
							cfg.logger.WarnContext(r.Context(), "idempotency stale reservation still present after retries",
								"request_id", RequestIDFromContext(r.Context()),
								"method", r.Method, "path", r.URL.Path, "key", key)
							writeInProgressConflict(w, r, key, cfg.logger)
							return
						}
						cutoff := time.Now().UTC().Add(-cfg.reservationTTL)
						cleanupCtx, cancel := cfg.cleanupContext(r.Context())
						_, relErr := store.ReleaseStale(cleanupCtx, key, cutoff)
						cancel()
						if relErr != nil {
							cfg.logger.WarnContext(r.Context(), "idempotency stale reservation release failed",
								"request_id", RequestIDFromContext(r.Context()),
								"method", r.Method, "path", r.URL.Path, "key", key, "err", relErr)
						}
						// Whether we deleted the stale row or another request
						// already replaced/completed it, re-read to classify.
						continue
					}
					resolveCompleted(w, r, key, hash, rec, cfg.logger)
					return
				}
				if getErr != nil && !errors.Is(getErr, ErrNotFound) {
					cfg.logger.ErrorContext(r.Context(), "idempotency lookup failed",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key, "err", getErr)
					writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
					return
				}

				reserveAt := time.Now().UTC().Truncate(time.Millisecond)
				reserveErr := store.Reserve(r.Context(), models.IdempotencyKey{
					Key:         key,
					Method:      r.Method,
					Path:        r.URL.Path,
					RequestHash: hash,
					CreatedAt:   reserveAt,
				})
				if reserveErr == nil {
					reservedAt = reserveAt
					break
				}
				if errors.Is(reserveErr, ErrDuplicateKey) {
					if attempt >= maxReservationAttempts {
						rec, finalErr := store.Get(r.Context(), key)
						if finalErr != nil || rec == nil {
							cfg.logger.ErrorContext(r.Context(), "idempotency reserve retries exhausted; final lookup failed",
								"request_id", RequestIDFromContext(r.Context()),
								"method", r.Method, "path", r.URL.Path, "key", key, "err", finalErr)
							writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
							return
						}
						if rec.StatusCode == 0 {
							writeInProgressConflict(w, r, key, cfg.logger)
							return
						}
						resolveCompleted(w, r, key, hash, rec, cfg.logger)
						return
					}
					// Another request reserved (or reserved and released)
					// between Get and Reserve; re-run Get/Reserve.
					continue
				}
				cfg.logger.ErrorContext(r.Context(), "idempotency reserve failed",
					"request_id", RequestIDFromContext(r.Context()),
					"method", r.Method, "path", r.URL.Path, "key", key, "err", reserveErr)
				writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
				return
			}

			r.Body = io.NopCloser(bytes.NewReader(body))
			capture := newResponseBuffer()
			if panicked := runHandler(next, capture, r); panicked != nil {
				cleanupCtx, cancel := cfg.cleanupContext(r.Context())
				if relErr := store.Release(cleanupCtx, key, reservedAt); relErr != nil {
					cfg.logger.WarnContext(r.Context(), "idempotency release after handler panic failed",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key, "err", relErr)
				}
				cancel()
				panic(panicked)
			}
			status := capture.statusCode()
			respBody := capture.body.Bytes()

			persist := status >= 200 && status < 300
			var storedBody json.RawMessage
			if persist && len(respBody) > 0 {
				if json.Valid(respBody) {
					storedBody = append(json.RawMessage(nil), respBody...)
				} else {
					cfg.logger.WarnContext(r.Context(), "idempotency: response body is not JSON; not storing",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key, "status", status)
					persist = false
				}
			}

			if persist {
				cleanupCtx, cancel := cfg.cleanupContext(r.Context())
				completeErr := store.Complete(cleanupCtx, key, reservedAt, status, storedBody)
				cancel()
				if completeErr != nil {
					cfg.logger.ErrorContext(r.Context(), "idempotency complete failed",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key, "status", status, "err", completeErr)
					releaseCtx, releaseCancel := cfg.cleanupContext(r.Context())
					relErr := store.Release(releaseCtx, key, reservedAt)
					releaseCancel()
					if relErr != nil {
						cfg.logger.WarnContext(r.Context(), "idempotency release after complete failure failed",
							"request_id", RequestIDFromContext(r.Context()),
							"method", r.Method, "path", r.URL.Path, "key", key, "err", relErr)
					}
				}
			} else {
				cleanupCtx, cancel := cfg.cleanupContext(r.Context())
				relErr := store.Release(cleanupCtx, key, reservedAt)
				cancel()
				if relErr != nil {
					cfg.logger.WarnContext(r.Context(), "idempotency release failed",
						"request_id", RequestIDFromContext(r.Context()),
						"method", r.Method, "path", r.URL.Path, "key", key, "status", status, "err", relErr)
				}
			}
			capture.commit(w)
		})
	}
}

// runHandler runs next while converting a panic into a returned value so the
// caller can release its reservation before re-panicking.
func runHandler(next http.Handler, w http.ResponseWriter, r *http.Request) (panicked any) {
	defer func() {
		if p := recover(); p != nil {
			panicked = p
		}
	}()
	next.ServeHTTP(w, r)
	return nil
}

// isStale reports whether an incomplete placeholder's CreatedAt is older than
// ttl. Zero CreatedAt is unknown and treated as fresh (not stale).
func isStale(createdAt time.Time, ttl time.Duration) bool {
	if createdAt.IsZero() || ttl <= 0 {
		return false
	}
	return time.Since(createdAt) > ttl
}

// resolveCompleted handles a completed row found by Get: a method/path/hash
// mismatch → 409 conflict, otherwise replay the stored status/body.
func resolveCompleted(w http.ResponseWriter, r *http.Request, key, hash string, rec *models.IdempotencyKey, logger *slog.Logger) {
	if rec.Method != r.Method || rec.Path != r.URL.Path || rec.RequestHash != hash {
		logIdempotencyEvent(logger, slog.LevelWarn, r, "idempotency conflict", key, http.StatusConflict, false)
		writeConflict(w, key)
		return
	}
	logIdempotencyEvent(logger, slog.LevelInfo, r, "idempotency replay", key, rec.StatusCode, true)
	writeReplay(w, rec)
}

func logIdempotencyEvent(logger *slog.Logger, level slog.Level, r *http.Request, msg, key string, status int, replayed bool) {
	if logger == nil {
		return
	}
	logger.Log(r.Context(), level, msg,
		"request_id", RequestIDFromContext(r.Context()),
		"method", r.Method,
		"path", r.URL.Path,
		"status", status,
		"replayed", replayed,
		"key", key,
	)
}

func writeInProgressConflict(w http.ResponseWriter, r *http.Request, key string, logger *slog.Logger) {
	logIdempotencyEvent(logger, slog.LevelWarn, r, "idempotency in progress", key, http.StatusConflict, false)
	writeError(w, http.StatusConflict, "idempotency_conflict",
		"request with this Idempotency-Key is in progress",
		map[string]any{"key": key})
}

func writeConflict(w http.ResponseWriter, key string) {
	writeError(w, http.StatusConflict, "idempotency_conflict",
		"Idempotency-Key was already used with a different request",
		map[string]any{"key": key})
}

func writeReplay(w http.ResponseWriter, rec *models.IdempotencyKey) {
	if len(rec.ResponseBody) > 0 {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(rec.StatusCode)
	if len(rec.ResponseBody) > 0 {
		_, _ = w.Write(rec.ResponseBody)
	}
}

// requestHash is SHA-256 hex of method + "\n" + path + "\n" + body matching
// the idempotency_keys.request_hash CHAR(64) column. The query string and all
// headers (including X-Actor) are excluded.
func requestHash(method, path string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{'\n'})
	h.Write([]byte(path))
	h.Write([]byte{'\n'})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// errBodyTooLarge reports that a request body exceeded the configured cap.
var errBodyTooLarge = errors.New("middleware: request body too large")

// readRequestBody reads at most maxBytes+1 bytes so an oversized body is
// detected without buffering it unboundedly.
func readRequestBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	if maxBytes <= 0 {
		return nil, errBodyTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, errBodyTooLarge
	}
	return body, nil
}

// responseBuffer captures a handler's headers, status and body so the
// middleware can decide whether to store/replay before writing the real
// response. Buffered (non-streaming), which fits the JSON API.
type responseBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newResponseBuffer() *responseBuffer {
	return &responseBuffer{header: make(http.Header)}
}

func (b *responseBuffer) Header() http.Header {
	return b.header
}

func (b *responseBuffer) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *responseBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *responseBuffer) statusCode() int {
	if b.status == 0 {
		return http.StatusOK
	}
	return b.status
}

func (b *responseBuffer) commit(w http.ResponseWriter) {
	for k, vals := range b.header {
		w.Header()[k] = append([]string(nil), vals...)
	}
	w.WriteHeader(b.statusCode())
	if b.body.Len() > 0 {
		_, _ = w.Write(b.body.Bytes())
	}
}
