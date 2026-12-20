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
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

type fakeStore struct {
	mu                sync.Mutex
	records           map[string]models.IdempotencyKey
	getErr            error
	reserveErr        error
	completeErr       error
	releaseErr        error
	getCalls          int
	reserveCalls      int
	completeCalls     int
	releaseCalls      int
	releaseStaleCalls int
	completeCtx       context.Context
	releaseCtx        context.Context
	releaseStaleCtx   context.Context
	releaseStaleErr   error
}

func newFakeStore() *fakeStore {
	return &fakeStore{records: make(map[string]models.IdempotencyKey)}
}

func (s *fakeStore) Get(_ context.Context, key string) (*models.IdempotencyKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls++
	if s.getErr != nil {
		return nil, s.getErr
	}
	rec, ok := s.records[key]
	if !ok {
		return nil, ErrNotFound
	}
	cp := rec
	cp.ResponseBody = append(json.RawMessage(nil), rec.ResponseBody...)
	return &cp, nil
}

func (s *fakeStore) Reserve(_ context.Context, rec models.IdempotencyKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserveCalls++
	if s.reserveErr != nil {
		return s.reserveErr
	}
	if _, exists := s.records[rec.Key]; exists {
		return ErrDuplicateKey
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

func (s *fakeStore) Complete(ctx context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completeCalls++
	s.completeCtx = ctx
	if s.completeErr != nil {
		return s.completeErr
	}
	rec, ok := s.records[key]
	if !ok || rec.StatusCode != 0 || !rec.CreatedAt.Equal(createdAt) {
		return nil
	}
	rec.StatusCode = statusCode
	rec.ResponseBody = append(json.RawMessage(nil), responseBody...)
	s.records[key] = rec
	return nil
}

func (s *fakeStore) Release(ctx context.Context, key string, createdAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseCalls++
	s.releaseCtx = ctx
	if s.releaseErr != nil {
		return s.releaseErr
	}
	if rec, ok := s.records[key]; ok && rec.StatusCode == 0 && rec.CreatedAt.Equal(createdAt) {
		delete(s.records, key)
	}
	return nil
}

func (s *fakeStore) ReleaseStale(ctx context.Context, key string, cutoff time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseStaleCalls++
	s.releaseStaleCtx = ctx
	if s.releaseStaleErr != nil {
		return false, s.releaseStaleErr
	}
	rec, ok := s.records[key]
	if ok && rec.StatusCode == 0 && !rec.CreatedAt.IsZero() && !rec.CreatedAt.After(cutoff) {
		delete(s.records, key)
		return true, nil
	}
	return false, nil
}

func (s *fakeStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

func (s *fakeStore) record(key string) (models.IdempotencyKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	return rec, ok
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newIdemMW(t *testing.T, store IdempotencyStore) func(http.Handler) http.Handler {
	t.Helper()
	return NewIdempotencyMiddleware(store, WithIdempotencyLogger(discardLogger()))
}

func doRequest(mw func(http.Handler) http.Handler, handler http.Handler, method, target, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if key != "" {
		req.Header.Set(IdempotencyKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	mw(handler).ServeHTTP(rec, req)
	return rec
}

func TestIdempotencyFirstRequestStoresAndRestoresBody(t *testing.T) {
	store := newFakeStore()
	const reqBody = `{"symbol":"AAPL"}`
	const respBody = `{"id":"ent_1"}`

	var calls int
	var gotBody string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("handler read body: %v", err)
		}
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Handler", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(respBody))
	})

	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/trackers/k1/entries", "key-1", reqBody)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if rec.Body.String() != respBody {
		t.Errorf("body = %q, want %q", rec.Body.String(), respBody)
	}
	if rec.Header().Get("X-Handler") != "yes" {
		t.Errorf("handler header not preserved: %v", rec.Header())
	}
	if calls != 1 {
		t.Fatalf("handler calls = %d, want 1", calls)
	}
	if gotBody != reqBody {
		t.Errorf("handler body = %q, want %q", gotBody, reqBody)
	}
	if store.reserveCalls != 1 || store.completeCalls != 1 || store.releaseCalls != 0 {
		t.Errorf("store calls reserve=%d complete=%d release=%d, want 1/1/0",
			store.reserveCalls, store.completeCalls, store.releaseCalls)
	}

	stored, ok := store.record("key-1")
	if !ok {
		t.Fatal("record not stored")
	}
	sum := sha256.Sum256([]byte("POST\n/api/v1/trackers/k1/entries\n" + reqBody))
	wantHash := hex.EncodeToString(sum[:])
	if stored.RequestHash != wantHash {
		t.Errorf("RequestHash = %q, want %q", stored.RequestHash, wantHash)
	}
	if stored.Key != "key-1" || stored.Method != http.MethodPost || stored.Path != "/api/v1/trackers/k1/entries" {
		t.Errorf("stored identity = %+v", stored)
	}
	if stored.StatusCode != http.StatusCreated {
		t.Errorf("StatusCode = %d, want 201", stored.StatusCode)
	}
	if string(stored.ResponseBody) != respBody {
		t.Errorf("ResponseBody = %s, want %s", stored.ResponseBody, respBody)
	}
	if !json.Valid(stored.ResponseBody) {
		t.Errorf("stored ResponseBody is not valid JSON: %s", stored.ResponseBody)
	}
}

func TestIdempotencyReplaySkipsHandler(t *testing.T) {
	store := newFakeStore()
	const respBody = `{"id":"ent_1"}`
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Handler", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(respBody))
	})
	mw := newIdemMW(t, store)

	first := doRequest(mw, handler, http.MethodPost, "/api/v1/trackers/k1/entries", "key-1", `{"a":1}`)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want 201", first.Code)
	}

	second := doRequest(mw, handler, http.MethodPost, "/api/v1/trackers/k1/entries", "key-1", `{"a":1}`)
	if second.Code != http.StatusCreated {
		t.Errorf("replay status = %d, want stored 201", second.Code)
	}
	if second.Body.String() != respBody {
		t.Errorf("replay body = %q, want %q", second.Body.String(), respBody)
	}
	if ct := second.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("replay Content-Type = %q, want application/json", ct)
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
	if store.reserveCalls != 1 || store.completeCalls != 1 {
		t.Errorf("store calls reserve=%d complete=%d, want 1/1", store.reserveCalls, store.completeCalls)
	}
}

func TestIdempotencyReplayReturnsStoredStatus(t *testing.T) {
	store := newFakeStore()
	store.records["key-200"] = models.IdempotencyKey{
		Key:          "key-200",
		Method:       http.MethodPut,
		Path:         "/api/v1/trackers/k1",
		RequestHash:  requestHash(http.MethodPut, "/api/v1/trackers/k1", []byte(`{"mode":"live"}`)),
		StatusCode:   http.StatusOK,
		ResponseBody: json.RawMessage(`{"mode":"live"}`),
	}
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPut, "/api/v1/trackers/k1", "key-200", `{"mode":"live"}`)
	if called {
		t.Fatal("handler called on replay")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != `{"mode":"live"}` {
		t.Errorf("body = %q", rec.Body.String())
	}
}

func TestIdempotencyConflict(t *testing.T) {
	tests := []struct {
		name       string
		secondMeth string
		secondPath string
		secondBody string
	}{
		{"different body", http.MethodPost, "/api/v1/trackers/k1/entries", `{"a":2}`},
		{"different path", http.MethodPost, "/api/v1/trackers/k2/entries", `{"a":1}`},
		{"different method", http.MethodPut, "/api/v1/trackers/k1/entries", `{"a":1}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			var calls int
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"ent_1"}`))
			})
			mw := newIdemMW(t, store)
			first := doRequest(mw, handler, http.MethodPost, "/api/v1/trackers/k1/entries", "key-1", `{"a":1}`)
			if first.Code != http.StatusCreated {
				t.Fatalf("first status = %d, want 201", first.Code)
			}

			second := doRequest(mw, handler, tc.secondMeth, tc.secondPath, "key-1", tc.secondBody)
			if second.Code != http.StatusConflict {
				t.Fatalf("conflict status = %d, want 409", second.Code)
			}
			if ct := second.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			env := decodeErrorEnvelope(t, second.Body.Bytes())
			if env.Error != "idempotency_conflict" {
				t.Errorf("error = %q, want idempotency_conflict", env.Error)
			}
			if env.Message == "" {
				t.Error("message is empty")
			}
			if got, _ := env.Details["key"].(string); got != "key-1" {
				t.Errorf("details.key = %v, want key-1", env.Details["key"])
			}
			if calls != 1 {
				t.Errorf("handler calls = %d, want 1", calls)
			}
		})
	}
}

func TestIdempotencyDifferentKeyPasses(t *testing.T) {
	store := newFakeStore()
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"n":%d}`, calls)
	})
	mw := newIdemMW(t, store)

	first := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	second := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-2", `{}`)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses = %d, %d; want 201, 201", first.Code, second.Code)
	}
	if calls != 2 {
		t.Errorf("handler calls = %d, want 2", calls)
	}
	if store.count() != 2 {
		t.Errorf("stored records = %d, want 2", store.count())
	}
}

func TestIdempotencyNonMutationMethodsPassThrough(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			store := newFakeStore()
			called := false
			var gotBody string
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				b, _ := io.ReadAll(r.Body)
				gotBody = string(b)
				w.WriteHeader(http.StatusOK)
			})
			const body = `{"touch":true}`
			rec := doRequest(newIdemMW(t, store), handler, method, "/api/v1/x", "key-1", body)
			if !called {
				t.Fatal("handler not called")
			}
			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
			if gotBody != body {
				t.Errorf("handler body = %q, want %q", gotBody, body)
			}
			if store.getCalls != 0 || store.reserveCalls != 0 || store.completeCalls != 0 || store.releaseCalls != 0 || store.releaseStaleCalls != 0 {
				t.Errorf("store touched: gets=%d reserve=%d complete=%d release=%d releaseStale=%d",
					store.getCalls, store.reserveCalls, store.completeCalls, store.releaseCalls, store.releaseStaleCalls)
			}
		})
	}
}

func TestIdempotencyMissingOrEmptyKeyPassesThrough(t *testing.T) {
	for _, key := range []string{"", "   "} {
		store := newFakeStore()
		var calls int
		var gotBody string
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			w.WriteHeader(http.StatusCreated)
		})
		const body = `{"a":1}`
		rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", key, body)
		if rec.Code != http.StatusCreated || calls != 1 {
			t.Fatalf("key %q: status=%d calls=%d, want 201/1", key, rec.Code, calls)
		}
		if gotBody != body {
			t.Errorf("key %q: handler body = %q, want %q", key, gotBody, body)
		}
		if store.getCalls != 0 || store.reserveCalls != 0 {
			t.Errorf("key %q: store touched", key)
		}
	}
}

func TestIdempotencyKeyTooLong(t *testing.T) {
	store := newFakeStore()
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", strings.Repeat("a", 256), `{}`)
	if called {
		t.Fatal("handler called for over-long key")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "invalid_idempotency_key" {
		t.Errorf("error = %q, want invalid_idempotency_key", env.Error)
	}
	if got, _ := env.Details["max_length"].(float64); got != 255 {
		t.Errorf("details.max_length = %v, want 255", env.Details["max_length"])
	}
	if store.reserveCalls != 0 {
		t.Errorf("reserve calls = %d, want 0", store.reserveCalls)
	}
}

func TestIdempotencyKeyMaxLengthAccepted(t *testing.T) {
	store := newFakeStore()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	key := strings.Repeat("a", 255)
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", key, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if _, ok := store.record(key); !ok {
		t.Error("record not stored for max-length key")
	}
}

func TestIdempotencyNon2xxNotStoredAndRetryRunsHandler(t *testing.T) {
	for _, status := range []int{
		http.StatusFound,
		http.StatusBadRequest,
		http.StatusUnprocessableEntity,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	} {
		t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
			store := newFakeStore()
			var calls int
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"x","message":"y"}`))
			})
			mw := newIdemMW(t, store)

			first := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{"a":1}`)
			if first.Code != status {
				t.Fatalf("first status = %d, want %d", first.Code, status)
			}
			if first.Body.String() != `{"error":"x","message":"y"}` {
				t.Errorf("first body = %q", first.Body.String())
			}
			if store.reserveCalls != 1 || store.completeCalls != 0 || store.releaseCalls != 1 {
				t.Errorf("store calls reserve=%d complete=%d release=%d, want 1/0/1",
					store.reserveCalls, store.completeCalls, store.releaseCalls)
			}
			if store.count() != 0 {
				t.Errorf("non-2xx response left stored rows: %d", store.count())
			}

			second := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{"a":1}`)
			if second.Code != status {
				t.Errorf("retry status = %d, want %d", second.Code, status)
			}
			if calls != 2 {
				t.Errorf("handler calls = %d, want 2", calls)
			}
			if store.reserveCalls != 2 || store.releaseCalls != 2 || store.count() != 0 {
				t.Errorf("retry left reservation: reserve=%d release=%d rows=%d",
					store.reserveCalls, store.releaseCalls, store.count())
			}
		})
	}
}

func TestIdempotencyNoContentEmptyBodyStored(t *testing.T) {
	store := newFakeStore()
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	})
	mw := newIdemMW(t, store)

	first := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if first.Code != http.StatusNoContent {
		t.Fatalf("first status = %d, want 204", first.Code)
	}
	stored, ok := store.record("key-1")
	if !ok {
		t.Fatal("204 record not stored")
	}
	if stored.ResponseBody != nil {
		t.Errorf("ResponseBody = %s, want nil", stored.ResponseBody)
	}

	second := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if second.Code != http.StatusNoContent {
		t.Errorf("replay status = %d, want 204", second.Code)
	}
	if second.Body.Len() != 0 {
		t.Errorf("replay body = %q, want empty", second.Body.String())
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
}

func TestIdempotencyNonJSONBodyNotStored(t *testing.T) {
	store := newFakeStore()
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("plain text"))
	})
	mw := newIdemMW(t, store)

	first := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if first.Code != http.StatusOK || first.Body.String() != "plain text" {
		t.Fatalf("first = %d %q, want 200 %q", first.Code, first.Body.String(), "plain text")
	}
	if store.completeCalls != 0 || store.releaseCalls != 1 || store.count() != 0 {
		t.Errorf("non-JSON body left reservation: complete=%d release=%d rows=%d",
			store.completeCalls, store.releaseCalls, store.count())
	}
	second := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if second.Code != http.StatusOK || calls != 2 {
		t.Errorf("retry: status=%d calls=%d, want 200/2", second.Code, calls)
	}
}

func TestIdempotencyGetErrorReturns500(t *testing.T) {
	store := newFakeStore()
	store.getErr = errors.New("db down")
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if called {
		t.Fatal("handler called after store lookup failure")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "internal_error" {
		t.Errorf("error = %q, want internal_error", env.Error)
	}
	if env.Message == "" {
		t.Error("message is empty")
	}
	if store.reserveCalls != 0 {
		t.Errorf("reserve calls = %d, want 0", store.reserveCalls)
	}
}

func TestIdempotencyReserveErrorReturns500(t *testing.T) {
	store := newFakeStore()
	store.reserveErr = errors.New("db down")
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if called {
		t.Fatal("handler called after reserve failure")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "internal_error" {
		t.Errorf("error = %q, want internal_error", env.Error)
	}
	if store.completeCalls != 0 || store.releaseCalls != 0 {
		t.Errorf("complete=%d release=%d, want 0/0", store.completeCalls, store.releaseCalls)
	}
}

func TestIdempotencyCompleteErrorReleasesAndReturnsHandlerResponse(t *testing.T) {
	store := newFakeStore()
	store.completeErr = errors.New("db write down")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ent_1"}`))
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if rec.Body.String() != `{"id":"ent_1"}` {
		t.Errorf("body = %q", rec.Body.String())
	}
	if store.reserveCalls != 1 || store.completeCalls != 1 || store.releaseCalls != 1 {
		t.Errorf("store calls reserve=%d complete=%d release=%d, want 1/1/1",
			store.reserveCalls, store.completeCalls, store.releaseCalls)
	}
	if store.count() != 0 {
		t.Errorf("placeholder not released after complete failure: rows=%d", store.count())
	}
}

func TestIdempotencyReleaseErrorStillReturnsHandlerResponse(t *testing.T) {
	store := newFakeStore()
	store.releaseErr = errors.New("db down")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal_error"}`))
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if rec.Body.String() != `{"error":"internal_error"}` {
		t.Errorf("body = %q", rec.Body.String())
	}
	if store.releaseCalls != 1 {
		t.Errorf("release calls = %d, want 1", store.releaseCalls)
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func (failingBody) Close() error             { return nil }

func TestIdempotencyBodyReadError(t *testing.T) {
	store := newFakeStore()
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", nil)
	req.Header.Set(IdempotencyKeyHeader, "key-1")
	req.Body = failingBody{}
	rec := httptest.NewRecorder()
	newIdemMW(t, store)(handler).ServeHTTP(rec, req)

	if called {
		t.Fatal("handler called after body read failure")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "invalid_request" {
		t.Errorf("error = %q, want invalid_request", env.Error)
	}
	if store.getCalls != 0 || store.reserveCalls != 0 {
		t.Errorf("store touched: gets=%d reserve=%d", store.getCalls, store.reserveCalls)
	}
}

func TestIdempotencyRejectsOversizeBody(t *testing.T) {
	store := newFakeStore()
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })

	oversize := strings.Repeat("a", int(DefaultMaxBodyBytes)+1)
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-big", oversize)
	if called {
		t.Fatal("handler called after oversize body")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "request_too_large" {
		t.Errorf("error = %q, want request_too_large", env.Error)
	}
	if env.Message == "" {
		t.Error("message is empty")
	}
	if got, ok := env.Details["max_bytes"].(float64); !ok || int64(got) != DefaultMaxBodyBytes {
		t.Errorf("details.max_bytes = %#v, want %d", env.Details["max_bytes"], DefaultMaxBodyBytes)
	}
	if store.getCalls != 0 || store.reserveCalls != 0 {
		t.Errorf("store touched: gets=%d reserve=%d", store.getCalls, store.reserveCalls)
	}
	if store.count() != 0 {
		t.Errorf("reservation left behind: %d record(s)", store.count())
	}

	// A body exactly at the limit is accepted.
	atLimit := strings.Repeat("a", int(DefaultMaxBodyBytes))
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	rec = doRequest(newIdemMW(t, store), okHandler, http.MethodPost, "/api/v1/x", "key-at-limit", atLimit)
	if rec.Code != http.StatusOK {
		t.Fatalf("at-limit status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
}

func TestIdempotencyWithMaxBodyBytesOverride(t *testing.T) {
	store := newFakeStore()
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	mw := NewIdempotencyMiddleware(store,
		WithIdempotencyLogger(discardLogger()),
		WithMaxBodyBytes(10))

	// 11 bytes exceeds the custom limit.
	rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-small-big", `{"a":12345}`)
	if called {
		t.Fatal("handler called over custom limit")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if env := decodeErrorEnvelope(t, rec.Body.Bytes()); env.Error != "request_too_large" {
		t.Errorf("error = %q, want request_too_large", env.Error)
	}

	// 10 bytes is at the custom limit.
	rec = doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-small-ok", `{"a":1234}`)
	if !called {
		t.Fatal("handler not called at custom limit")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestIdempotencyHashExcludesQueryAndNormalizesKey(t *testing.T) {
	store := newFakeStore()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x?foo=bar", "  key-trim  ", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	stored, ok := store.record("key-trim")
	if !ok {
		t.Fatal("key was not trimmed before lookup/store")
	}
	wantHash := requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`))
	if stored.RequestHash != wantHash {
		t.Errorf("RequestHash = %q, want %q (query string excluded)", stored.RequestHash, wantHash)
	}
	if stored.Path != "/api/v1/x" {
		t.Errorf("Path = %q, want /api/v1/x", stored.Path)
	}
}

func TestIdempotencyExistingPlaceholderReturnsInProgress(t *testing.T) {
	tests := []struct {
		name      string
		createdAt time.Time
	}{
		{"fresh placeholder", time.Now().UTC()},
		{"zero createdAt treated fresh", time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			store.records["key-1"] = models.IdempotencyKey{
				Key:         "key-1",
				Method:      http.MethodPost,
				Path:        "/api/v1/x",
				RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
				StatusCode:  0,
				CreatedAt:   tc.createdAt,
			}
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
			rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
			if called {
				t.Fatal("handler called for in-progress key")
			}
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409", rec.Code)
			}
			env := decodeErrorEnvelope(t, rec.Body.Bytes())
			if env.Error != "idempotency_conflict" {
				t.Errorf("error = %q, want idempotency_conflict", env.Error)
			}
			if env.Message != "request with this Idempotency-Key is in progress" {
				t.Errorf("message = %q", env.Message)
			}
			if got, _ := env.Details["key"].(string); got != "key-1" {
				t.Errorf("details.key = %v, want key-1", env.Details["key"])
			}
			if store.reserveCalls != 0 || store.releaseCalls != 0 || store.releaseStaleCalls != 0 {
				t.Errorf("store touched: reserve=%d release=%d releaseStale=%d, want 0/0/0",
					store.reserveCalls, store.releaseCalls, store.releaseStaleCalls)
			}
		})
	}
}

func TestIdempotencyStalePlaceholderReclaimedAfterTTL(t *testing.T) {
	store := newFakeStore()
	store.records["key-1"] = models.IdempotencyKey{
		Key:         "key-1",
		Method:      http.MethodPost,
		Path:        "/api/v1/x",
		RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
		StatusCode:  0,
		CreatedAt:   time.Now().Add(-2 * time.Minute).UTC(),
	}
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"new"}`))
	})
	mw := NewIdempotencyMiddleware(store,
		WithIdempotencyLogger(discardLogger()),
		WithReservationTTL(30*time.Second))
	rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"id":"new"}` {
		t.Errorf("body = %q", rec.Body.String())
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
	if store.releaseStaleCalls != 1 || store.reserveCalls != 1 || store.completeCalls != 1 {
		t.Errorf("store calls releaseStale=%d reserve=%d complete=%d, want 1/1/1",
			store.releaseStaleCalls, store.reserveCalls, store.completeCalls)
	}
	if store.releaseCalls != 0 {
		t.Errorf("token Release calls = %d, want 0", store.releaseCalls)
	}
	stored, ok := store.record("key-1")
	if !ok || stored.StatusCode != http.StatusCreated || string(stored.ResponseBody) != `{"id":"new"}` {
		t.Errorf("stored record = %+v (ok=%v)", stored, ok)
	}
}

// duplicateRaceStore simulates another request reserving the same key between
// this request's initial Get and its Reserve call.
type duplicateRaceStore struct {
	mu         sync.Mutex
	gets       int
	rec        *models.IdempotencyKey
	mismatch   bool
	inProgress bool
	reReadErr  error
}

func (s *duplicateRaceStore) Get(_ context.Context, key string) (*models.IdempotencyKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets++
	if s.gets == 1 {
		return nil, ErrNotFound
	}
	if s.reReadErr != nil {
		return nil, s.reReadErr
	}
	if s.rec == nil {
		return nil, ErrNotFound
	}
	cp := *s.rec
	cp.ResponseBody = append(json.RawMessage(nil), s.rec.ResponseBody...)
	return &cp, nil
}

func (s *duplicateRaceStore) Reserve(_ context.Context, rec models.IdempotencyKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	competitor := models.IdempotencyKey{
		Key:          rec.Key,
		Method:       rec.Method,
		Path:         rec.Path,
		RequestHash:  rec.RequestHash,
		StatusCode:   http.StatusOK,
		ResponseBody: json.RawMessage(`{"winner":true}`),
	}
	if s.mismatch {
		competitor.RequestHash = strings.Repeat("b", 64)
	}
	if s.inProgress {
		competitor.StatusCode = 0
		competitor.ResponseBody = nil
		competitor.CreatedAt = time.Now().UTC()
	}
	s.rec = &competitor
	return ErrDuplicateKey
}

func (s *duplicateRaceStore) Complete(context.Context, string, time.Time, int, json.RawMessage) error {
	return errors.New("unexpected Complete")
}

func (s *duplicateRaceStore) Release(context.Context, string, time.Time) error {
	return errors.New("unexpected Release")
}

func (s *duplicateRaceStore) ReleaseStale(context.Context, string, time.Time) (bool, error) {
	return false, errors.New("unexpected ReleaseStale")
}

func TestIdempotencyReserveRaceReplaysWinner(t *testing.T) {
	store := &duplicateRaceStore{}
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"loser":true}`))
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 replay of winner", rec.Code)
	}
	if rec.Body.String() != `{"winner":true}` {
		t.Errorf("body = %q, want winner replay", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if calls != 0 {
		t.Errorf("handler calls = %d, want 0 (loser must not execute)", calls)
	}
}

func TestIdempotencyReserveRaceMismatchConflicts(t *testing.T) {
	store := &duplicateRaceStore{mismatch: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "idempotency_conflict" {
		t.Errorf("error = %q, want idempotency_conflict", env.Error)
	}
}

func TestIdempotencyReserveRaceInProgressConflicts(t *testing.T) {
	store := &duplicateRaceStore{inProgress: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "idempotency_conflict" {
		t.Errorf("error = %q, want idempotency_conflict", env.Error)
	}
	if env.Message != "request with this Idempotency-Key is in progress" {
		t.Errorf("message = %q", env.Message)
	}
}

func TestIdempotencyReserveRaceReReadError(t *testing.T) {
	store := &duplicateRaceStore{reReadErr: errors.New("db down")}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "internal_error" {
		t.Errorf("error = %q, want internal_error", env.Error)
	}
}

func TestIdempotencyConcurrentDuplicateRequests(t *testing.T) {
	store := newFakeStore()
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"n":%d}`, n)
	})
	mw := newIdemMW(t, store)

	const workers = 8
	start := make(chan struct{})
	recorders := make([]*httptest.ResponseRecorder, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			recorders[i] = doRequest(mw, handler, http.MethodPost, "/api/v1/x", "race-key", `{"a":1}`)
		}(i)
	}
	close(start)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("handler executions = %d, want exactly 1", got)
	}
	stored, ok := store.record("race-key")
	if !ok {
		t.Fatal("record not stored")
	}
	if store.count() != 1 {
		t.Errorf("stored records = %d, want 1", store.count())
	}
	if stored.StatusCode != http.StatusCreated || string(stored.ResponseBody) != `{"n":1}` {
		t.Errorf("stored record = status %d body %q", stored.StatusCode, stored.ResponseBody)
	}

	created := 0
	for i, rec := range recorders {
		switch rec.Code {
		case http.StatusCreated:
			created++
			if rec.Body.String() != string(stored.ResponseBody) {
				t.Errorf("worker %d: body = %q, want stored %q", i, rec.Body.String(), stored.ResponseBody)
			}
		case http.StatusConflict:
			env := decodeErrorEnvelope(t, rec.Body.Bytes())
			if env.Error != "idempotency_conflict" {
				t.Errorf("worker %d: conflict error = %q, want idempotency_conflict", i, env.Error)
			}
		default:
			t.Errorf("worker %d: unexpected status %d body %s", i, rec.Code, rec.Body.String())
		}
	}
	if created == 0 {
		t.Error("no caller received the created response")
	}
}

func parseLogEntry(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("decode log line %q: %v", buf.String(), err)
	}
	return entry
}

func TestIdempotencyLogsInterceptedEvents(t *testing.T) {
	tests := []struct {
		name       string
		prep       func(*fakeStore, string)
		body       string
		wantMsg    string
		wantStatus float64
		wantReplay bool
	}{
		{
			name: "replay",
			prep: func(s *fakeStore, key string) {
				s.records[key] = models.IdempotencyKey{
					Key:          key,
					Method:       http.MethodPost,
					Path:         "/api/v1/x",
					RequestHash:  requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
					StatusCode:   http.StatusOK,
					ResponseBody: json.RawMessage(`{}`),
				}
			},
			body:       `{}`,
			wantMsg:    "idempotency replay",
			wantStatus: http.StatusOK,
			wantReplay: true,
		},
		{
			name: "conflict",
			prep: func(s *fakeStore, key string) {
				s.records[key] = models.IdempotencyKey{
					Key:          key,
					Method:       http.MethodPost,
					Path:         "/api/v1/x",
					RequestHash:  requestHash(http.MethodPost, "/api/v1/x", []byte(`{"other":1}`)),
					StatusCode:   http.StatusCreated,
					ResponseBody: json.RawMessage(`{}`),
				}
			},
			body:       `{}`,
			wantMsg:    "idempotency conflict",
			wantStatus: http.StatusConflict,
			wantReplay: false,
		},
		{
			name: "in progress",
			prep: func(s *fakeStore, key string) {
				s.records[key] = models.IdempotencyKey{
					Key:         key,
					Method:      http.MethodPost,
					Path:        "/api/v1/x",
					RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
					StatusCode:  0,
					CreatedAt:   time.Now().UTC(),
				}
			},
			body:       `{}`,
			wantMsg:    "idempotency in progress",
			wantStatus: http.StatusConflict,
			wantReplay: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			tc.prep(store, "key-1")
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil))
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("handler should not run for intercepted request")
			})
			mw := NewIdempotencyMiddleware(store, WithIdempotencyLogger(logger))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(tc.body))
			req.Header.Set(IdempotencyKeyHeader, "key-1")
			req.Header.Set(RequestIDHeader, "rid-idem")
			rec := httptest.NewRecorder()
			RequestID(mw(handler)).ServeHTTP(rec, req)

			entry := parseLogEntry(t, &buf)
			if entry["msg"] != tc.wantMsg {
				t.Errorf("msg = %v, want %q", entry["msg"], tc.wantMsg)
			}
			if entry["request_id"] != "rid-idem" {
				t.Errorf("request_id = %v, want rid-idem", entry["request_id"])
			}
			if entry["method"] != http.MethodPost {
				t.Errorf("method = %v, want POST", entry["method"])
			}
			if entry["path"] != "/api/v1/x" {
				t.Errorf("path = %v, want /api/v1/x", entry["path"])
			}
			if entry["status"] != tc.wantStatus {
				t.Errorf("status = %v, want %v", entry["status"], tc.wantStatus)
			}
			if entry["replayed"] != tc.wantReplay {
				t.Errorf("replayed = %v, want %v", entry["replayed"], tc.wantReplay)
			}
		})
	}
}

func TestMiddlewareChainCapturesRoutePattern(t *testing.T) {
	store := newFakeStore()
	var reqLogBuf bytes.Buffer
	reqLogger := slog.New(slog.NewJSONHandler(&reqLogBuf, nil))

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/trackers/{key}", func(w http.ResponseWriter, r *http.Request) {
		if got := ActorFromContext(r.Context()); got != core.ActorUI {
			t.Errorf("ActorFromContext = %q, want ui", got)
		}
		if got := RequestIDFromContext(r.Context()); got != "rid-chain" {
			t.Errorf("RequestIDFromContext = %q, want rid-chain", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"key":"k1"}`))
	})

	idem := NewIdempotencyMiddleware(store, WithIdempotencyLogger(discardLogger()))
	chain := RequestID(Actor(idem(RequestLogging(reqLogger)(mux))))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/trackers/k1", strings.NewReader(`{"mode":"live"}`))
	req.Header.Set(RequestIDHeader, "rid-chain")
	req.Header.Set(ActorHeader, "ui")
	req.Header.Set(IdempotencyKeyHeader, "chain-key")
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(RequestIDHeader) != "rid-chain" {
		t.Errorf("response X-Request-ID = %q, want rid-chain", rec.Header().Get(RequestIDHeader))
	}
	entry := parseLogEntry(t, &reqLogBuf)
	if entry["msg"] != "http request" {
		t.Errorf("msg = %v, want http request", entry["msg"])
	}
	if entry["route"] != "POST /api/v1/trackers/{key}" {
		t.Errorf("route = %v, want POST /api/v1/trackers/{key}", entry["route"])
	}
	if entry["path"] != "/api/v1/trackers/k1" {
		t.Errorf("path = %v, want /api/v1/trackers/k1", entry["path"])
	}
	if entry["request_id"] != "rid-chain" {
		t.Errorf("request_id = %v, want rid-chain", entry["request_id"])
	}
	if entry["status"] != float64(http.StatusCreated) {
		t.Errorf("status = %v, want 201", entry["status"])
	}
	if store.count() != 1 {
		t.Errorf("stored records = %d, want 1", store.count())
	}
}

func TestIdempotencyHandlerPanicReleasesReservation(t *testing.T) {
	store := newFakeStore()
	mw := newIdemMW(t, store)
	panicking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(`{}`))
	req.Header.Set(IdempotencyKeyHeader, "key-1")
	rec := httptest.NewRecorder()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		mw(panicking).ServeHTTP(rec, req)
	}()

	if recovered != "boom" {
		t.Fatalf("recovered = %v, want boom", recovered)
	}
	if store.reserveCalls != 1 || store.releaseCalls != 1 || store.completeCalls != 0 {
		t.Errorf("store calls reserve=%d release=%d complete=%d, want 1/1/0",
			store.reserveCalls, store.releaseCalls, store.completeCalls)
	}
	if store.count() != 0 {
		t.Fatalf("panicking handler leaked reservation: rows=%d", store.count())
	}

	var calls int
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ent_1"}`))
	})
	second := doRequest(mw, okHandler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if second.Code != http.StatusCreated {
		t.Fatalf("retry status = %d, want 201 (body %s)", second.Code, second.Body.String())
	}
	if second.Body.String() != `{"id":"ent_1"}` {
		t.Errorf("retry body = %q", second.Body.String())
	}
	if calls != 1 {
		t.Errorf("retry handler calls = %d, want 1", calls)
	}
	if store.reserveCalls != 2 || store.completeCalls != 1 || store.count() != 1 {
		t.Errorf("retry store state: reserve=%d complete=%d rows=%d, want 2/1/1",
			store.reserveCalls, store.completeCalls, store.count())
	}
}

// reserveRaceRetryStore returns ErrNotFound from Get until a later Reserve
// succeeds, simulating a racing request that released its reservation between
// this request's Reserve ErrDuplicateKey and re-read.
type reserveRaceRetryStore struct {
	mu              sync.Mutex
	getCalls        int
	reserveCalls    int
	rec             *models.IdempotencyKey
	finalRec        *models.IdempotencyKey
	alwaysDuplicate bool
}

func (s *reserveRaceRetryStore) Get(_ context.Context, key string) (*models.IdempotencyKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls++
	if s.rec != nil {
		cp := *s.rec
		cp.ResponseBody = append(json.RawMessage(nil), s.rec.ResponseBody...)
		return &cp, nil
	}
	if s.finalRec != nil && s.getCalls == maxReservationAttempts+1 {
		cp := *s.finalRec
		cp.ResponseBody = append(json.RawMessage(nil), s.finalRec.ResponseBody...)
		return &cp, nil
	}
	return nil, ErrNotFound
}

func (s *reserveRaceRetryStore) Reserve(_ context.Context, rec models.IdempotencyKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserveCalls++
	if s.alwaysDuplicate || s.reserveCalls == 1 {
		return ErrDuplicateKey
	}
	s.rec = &models.IdempotencyKey{
		Key:         rec.Key,
		Method:      rec.Method,
		Path:        rec.Path,
		RequestHash: rec.RequestHash,
		CreatedAt:   rec.CreatedAt,
	}
	return nil
}

func (s *reserveRaceRetryStore) Complete(_ context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && s.rec.StatusCode == 0 && s.rec.CreatedAt.Equal(createdAt) {
		s.rec.StatusCode = statusCode
		s.rec.ResponseBody = append(json.RawMessage(nil), responseBody...)
	}
	return nil
}

func (s *reserveRaceRetryStore) Release(_ context.Context, key string, createdAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && s.rec.StatusCode == 0 && s.rec.CreatedAt.Equal(createdAt) {
		s.rec = nil
	}
	return nil
}

func (s *reserveRaceRetryStore) ReleaseStale(_ context.Context, key string, cutoff time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && s.rec.StatusCode == 0 && !s.rec.CreatedAt.IsZero() && !s.rec.CreatedAt.After(cutoff) {
		s.rec = nil
		return true, nil
	}
	return false, nil
}

func TestIdempotencyReserveRaceErrNotFoundRetrySucceeds(t *testing.T) {
	store := &reserveRaceRetryStore{}
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"ok":true}` {
		t.Errorf("body = %q", rec.Body.String())
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
	if store.getCalls != 2 || store.reserveCalls != 2 {
		t.Errorf("get=%d reserve=%d, want 2/2 (one retry after ErrNotFound)", store.getCalls, store.reserveCalls)
	}
	if store.rec == nil || store.rec.StatusCode != http.StatusCreated {
		t.Errorf("stored record = %+v, want completed 201", store.rec)
	}
}

func TestIdempotencyReserveRetryExhaustedReturns500(t *testing.T) {
	store := &reserveRaceRetryStore{alwaysDuplicate: true}
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
	if called {
		t.Fatal("handler called after exhausted reserve retries")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	env := decodeErrorEnvelope(t, rec.Body.Bytes())
	if env.Error != "internal_error" {
		t.Errorf("error = %q, want internal_error", env.Error)
	}
	if store.getCalls != maxReservationAttempts+1 || store.reserveCalls != maxReservationAttempts {
		t.Errorf("get=%d reserve=%d, want %d get (%d attempts + final classify) and %d reserve",
			store.getCalls, store.reserveCalls, maxReservationAttempts+1, maxReservationAttempts, maxReservationAttempts)
	}
}

func TestIdempotencyActorExcludedFromRequestHash(t *testing.T) {
	store := newFakeStore()
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ent_1"}`))
	})
	idem := NewIdempotencyMiddleware(store, WithIdempotencyLogger(discardLogger()))
	mw := Actor(idem(handler))
	const body = `{"a":1}`

	send := func(actor string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(body))
		req.Header.Set(IdempotencyKeyHeader, "key-actor")
		req.Header.Set(ActorHeader, actor)
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		return rec
	}

	first := send("ui")
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want 201 (body %s)", first.Code, first.Body.String())
	}
	second := send("framework")
	if second.Code != http.StatusCreated {
		t.Fatalf("second status = %d, want 201 replay (not 409) body %s", second.Code, second.Body.String())
	}
	if second.Body.String() != `{"id":"ent_1"}` {
		t.Errorf("second body = %q", second.Body.String())
	}
	if calls != 1 {
		t.Errorf("handler calls = %d, want 1", calls)
	}
	if store.reserveCalls != 1 || store.completeCalls != 1 {
		t.Errorf("store calls reserve=%d complete=%d, want 1/1", store.reserveCalls, store.completeCalls)
	}
}

func TestIdempotencyCleanupContextHasTimeout(t *testing.T) {
	const cleanupTimeout = 500 * time.Millisecond
	checkDeadline := func(t *testing.T, ctx context.Context) {
		t.Helper()
		if ctx == nil {
			t.Fatal("cleanup context was not captured")
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("cleanup context has no deadline")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || remaining > cleanupTimeout {
			t.Errorf("cleanup deadline remaining = %v, want (0, %v]", remaining, cleanupTimeout)
		}
	}

	t.Run("complete", func(t *testing.T) {
		store := newFakeStore()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		})
		mw := NewIdempotencyMiddleware(store,
			WithIdempotencyLogger(discardLogger()),
			WithCleanupTimeout(cleanupTimeout))
		rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
		checkDeadline(t, store.completeCtx)
	})

	t.Run("release", func(t *testing.T) {
		store := newFakeStore()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"x"}`))
		})
		mw := NewIdempotencyMiddleware(store,
			WithIdempotencyLogger(discardLogger()),
			WithCleanupTimeout(cleanupTimeout))
		rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		checkDeadline(t, store.releaseCtx)
	})
}

func TestIdempotencyCleanupContextTimeoutDerivedPaths(t *testing.T) {
	const cleanupTimeout = 500 * time.Millisecond
	checkDeadline := func(t *testing.T, ctx context.Context) {
		t.Helper()
		if ctx == nil {
			t.Fatal("cleanup context was not captured")
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("cleanup context has no deadline")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || remaining > cleanupTimeout {
			t.Errorf("cleanup deadline remaining = %v, want (0, %v]", remaining, cleanupTimeout)
		}
	}

	t.Run("stale release", func(t *testing.T) {
		store := newFakeStore()
		store.records["key-1"] = models.IdempotencyKey{
			Key:         "key-1",
			Method:      http.MethodPost,
			Path:        "/api/v1/x",
			RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
			StatusCode:  0,
			CreatedAt:   time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Millisecond),
		}
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		})
		mw := NewIdempotencyMiddleware(store,
			WithIdempotencyLogger(discardLogger()),
			WithReservationTTL(30*time.Second),
			WithCleanupTimeout(cleanupTimeout))
		rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
		}
		checkDeadline(t, store.releaseStaleCtx)
	})

	t.Run("panic release", func(t *testing.T) {
		store := newFakeStore()
		mw := NewIdempotencyMiddleware(store,
			WithIdempotencyLogger(discardLogger()),
			WithCleanupTimeout(cleanupTimeout))
		panicking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("boom") })
		req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(`{}`))
		req.Header.Set(IdempotencyKeyHeader, "key-1")
		rec := httptest.NewRecorder()
		func() {
			defer func() { _ = recover() }()
			mw(panicking).ServeHTTP(rec, req)
		}()
		if store.releaseCalls != 1 {
			t.Fatalf("release calls = %d, want 1", store.releaseCalls)
		}
		checkDeadline(t, store.releaseCtx)
	})

	t.Run("release after complete failure", func(t *testing.T) {
		store := newFakeStore()
		store.completeErr = errors.New("db write down")
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		})
		mw := NewIdempotencyMiddleware(store,
			WithIdempotencyLogger(discardLogger()),
			WithCleanupTimeout(cleanupTimeout))
		rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
		if store.releaseCalls != 1 {
			t.Fatalf("release calls = %d, want 1", store.releaseCalls)
		}
		checkDeadline(t, store.completeCtx)
		checkDeadline(t, store.releaseCtx)
	})
}

func TestIdempotencyOptionsIgnoreNonPositive(t *testing.T) {
	cfg := idempotencyConfig{
		reservationTTL: defaultReservationTTL,
		cleanupTimeout: defaultCleanupTimeout,
		maxBodyBytes:   DefaultMaxBodyBytes,
	}
	for _, d := range []time.Duration{0, -time.Second} {
		WithReservationTTL(d)(&cfg)
		WithCleanupTimeout(d)(&cfg)
	}
	for _, n := range []int64{0, -1} {
		WithMaxBodyBytes(n)(&cfg)
	}
	if cfg.reservationTTL != defaultReservationTTL {
		t.Errorf("reservationTTL = %v, want default %v", cfg.reservationTTL, defaultReservationTTL)
	}
	if cfg.cleanupTimeout != defaultCleanupTimeout {
		t.Errorf("cleanupTimeout = %v, want default %v", cfg.cleanupTimeout, defaultCleanupTimeout)
	}
	if cfg.maxBodyBytes != DefaultMaxBodyBytes {
		t.Errorf("maxBodyBytes = %v, want default %v", cfg.maxBodyBytes, DefaultMaxBodyBytes)
	}
	if defaultReservationTTL != 60*time.Second {
		t.Errorf("defaultReservationTTL = %v, want 60s", defaultReservationTTL)
	}
	if defaultCleanupTimeout != 5*time.Second {
		t.Errorf("defaultCleanupTimeout = %v, want 5s", defaultCleanupTimeout)
	}
	if DefaultMaxBodyBytes != 2<<20 {
		t.Errorf("DefaultMaxBodyBytes = %d, want 2 MiB", DefaultMaxBodyBytes)
	}
}

func TestIdempotencyNonPositiveTTLKeepsPlaceholderFresh(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			store := newFakeStore()
			store.records["key-1"] = models.IdempotencyKey{
				Key:         "key-1",
				Method:      http.MethodPost,
				Path:        "/api/v1/x",
				RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{}`)),
				StatusCode:  0,
				CreatedAt:   time.Now().Add(-30 * time.Second).UTC().Truncate(time.Millisecond),
			}
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
			mw := NewIdempotencyMiddleware(store,
				WithIdempotencyLogger(discardLogger()),
				WithReservationTTL(d))
			rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", `{}`)
			if called {
				t.Fatal("handler called")
			}
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409 (default 60s TTL treats 30s placeholder as fresh)", rec.Code)
			}
			if store.releaseStaleCalls != 0 {
				t.Errorf("releaseStale calls = %d, want 0", store.releaseStaleCalls)
			}
		})
	}
}

func TestIdempotencyReserveRetryExhaustedClassifiesFinalGet(t *testing.T) {
	const body = `{}`
	hash := requestHash(http.MethodPost, "/api/v1/x", []byte(body))
	base := models.IdempotencyKey{
		Key:         "key-1",
		Method:      http.MethodPost,
		Path:        "/api/v1/x",
		RequestHash: hash,
		CreatedAt:   time.Now().UTC().Truncate(time.Millisecond),
	}
	tests := []struct {
		name        string
		final       models.IdempotencyKey
		wantStatus  int
		wantBody    string
		wantError   string
		wantMessage string
	}{
		{
			name: "completed match replays",
			final: func() models.IdempotencyKey {
				r := base
				r.StatusCode = http.StatusOK
				r.ResponseBody = json.RawMessage(`{"replayed":true}`)
				return r
			}(),
			wantStatus: http.StatusOK,
			wantBody:   `{"replayed":true}`,
		},
		{
			name: "mismatch conflicts",
			final: func() models.IdempotencyKey {
				r := base
				r.StatusCode = http.StatusCreated
				r.RequestHash = strings.Repeat("b", 64)
				r.ResponseBody = json.RawMessage(`{}`)
				return r
			}(),
			wantStatus: http.StatusConflict,
			wantError:  "idempotency_conflict",
		},
		{
			name: "placeholder in progress",
			final: func() models.IdempotencyKey {
				r := base
				r.StatusCode = 0
				return r
			}(),
			wantStatus:  http.StatusConflict,
			wantError:   "idempotency_conflict",
			wantMessage: "request with this Idempotency-Key is in progress",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			final := tc.final
			store := &reserveRaceRetryStore{alwaysDuplicate: true, finalRec: &final}
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
			rec := doRequest(newIdemMW(t, store), handler, http.MethodPost, "/api/v1/x", "key-1", body)
			if called {
				t.Fatal("handler called after exhausted reserve retries")
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Errorf("body = %q, want %q", rec.Body.String(), tc.wantBody)
			}
			if tc.wantError != "" {
				env := decodeErrorEnvelope(t, rec.Body.Bytes())
				if env.Error != tc.wantError {
					t.Errorf("error = %q, want %q", env.Error, tc.wantError)
				}
				if tc.wantMessage != "" && env.Message != tc.wantMessage {
					t.Errorf("message = %q, want %q", env.Message, tc.wantMessage)
				}
			}
			if store.getCalls != maxReservationAttempts+1 || store.reserveCalls != maxReservationAttempts {
				t.Errorf("get=%d reserve=%d, want %d/%d",
					store.getCalls, store.reserveCalls, maxReservationAttempts+1, maxReservationAttempts)
			}
		})
	}
}

// staleInterleaveStore deterministically reproduces the stale-reclaim race:
// two requests both observe the stale placeholder; the first to call
// ReleaseStale reclaims it and reserves a fresh placeholder, while the second
// blocks inside ReleaseStale until the fresh reservation exists and then must
// delete nothing because its created_at is after the cutoff.
type staleInterleaveStore struct {
	mu             sync.Mutex
	rec            *models.IdempotencyKey
	getCalls       int
	releaseCalls   int
	staleDeletes   int
	bothGotten     chan struct{}
	freshReserved  chan struct{}
	closeBothOnce  sync.Once
	closeFreshOnce sync.Once
}

func newStaleInterleaveStore(stale models.IdempotencyKey) *staleInterleaveStore {
	return &staleInterleaveStore{
		rec:           &stale,
		bothGotten:    make(chan struct{}),
		freshReserved: make(chan struct{}),
	}
}

func (s *staleInterleaveStore) Get(_ context.Context, key string) (*models.IdempotencyKey, error) {
	s.mu.Lock()
	s.getCalls++
	call := s.getCalls
	if call <= 2 {
		if s.rec == nil {
			s.mu.Unlock()
			return nil, ErrNotFound
		}
		cp := *s.rec
		if call == 2 {
			s.closeBothOnce.Do(func() { close(s.bothGotten) })
		}
		s.mu.Unlock()
		if call == 1 {
			<-s.bothGotten
		}
		return &cp, nil
	}
	var rec *models.IdempotencyKey
	if s.rec != nil {
		cp := *s.rec
		cp.ResponseBody = append(json.RawMessage(nil), s.rec.ResponseBody...)
		rec = &cp
	}
	s.mu.Unlock()
	if rec == nil {
		return nil, ErrNotFound
	}
	return rec, nil
}

func (s *staleInterleaveStore) Reserve(_ context.Context, rec models.IdempotencyKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil {
		return ErrDuplicateKey
	}
	cp := rec
	cp.StatusCode = 0
	cp.ResponseBody = nil
	s.rec = &cp
	s.closeFreshOnce.Do(func() { close(s.freshReserved) })
	return nil
}

func (s *staleInterleaveStore) Complete(_ context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && s.rec.StatusCode == 0 && s.rec.CreatedAt.Equal(createdAt) {
		s.rec.StatusCode = statusCode
		s.rec.ResponseBody = append(json.RawMessage(nil), responseBody...)
	}
	return nil
}

func (s *staleInterleaveStore) Release(_ context.Context, key string, createdAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec != nil && s.rec.StatusCode == 0 && s.rec.CreatedAt.Equal(createdAt) {
		s.rec = nil
	}
	return nil
}

func (s *staleInterleaveStore) ReleaseStale(_ context.Context, key string, cutoff time.Time) (bool, error) {
	s.mu.Lock()
	s.releaseCalls++
	call := s.releaseCalls
	if call > 1 {
		s.mu.Unlock()
		<-s.freshReserved
		s.mu.Lock()
	}
	deleted := false
	if s.rec != nil && s.rec.StatusCode == 0 &&
		!s.rec.CreatedAt.IsZero() && !s.rec.CreatedAt.After(cutoff) {
		s.rec = nil
		deleted = true
		s.staleDeletes++
	}
	s.mu.Unlock()
	return deleted, nil
}

func (s *staleInterleaveStore) snapshot() (models.IdempotencyKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec == nil {
		return models.IdempotencyKey{}, false
	}
	cp := *s.rec
	cp.ResponseBody = append(json.RawMessage(nil), s.rec.ResponseBody...)
	return cp, true
}

func TestIdempotencyStaleReclaimDoesNotDeleteSuccessor(t *testing.T) {
	const body = `{}`
	stale := models.IdempotencyKey{
		Key:         "key-1",
		Method:      http.MethodPost,
		Path:        "/api/v1/x",
		RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(body)),
		StatusCode:  0,
		CreatedAt:   time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Millisecond),
	}
	store := newStaleInterleaveStore(stale)
	allowFinish := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(allowFinish) }) }
	defer releaseHandler()

	var handlerCalls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := handlerCalls.Add(1)
		<-allowFinish
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"n":%d}`, n)
	})
	mw := NewIdempotencyMiddleware(store,
		WithIdempotencyLogger(discardLogger()),
		WithReservationTTL(30*time.Second))

	type result struct {
		code int
		body string
	}
	respCh := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			rec := doRequest(mw, handler, http.MethodPost, "/api/v1/x", "key-1", body)
			respCh <- result{code: rec.Code, body: rec.Body.String()}
		}()
	}
	wait := func() result {
		select {
		case r := <-respCh:
			return r
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for response")
			return result{}
		}
	}

	first := wait()
	if first.code != http.StatusConflict {
		t.Fatalf("first response status = %d body %s, want 409 in-progress", first.code, first.body)
	}
	env := decodeErrorEnvelope(t, []byte(first.body))
	if env.Error != "idempotency_conflict" || env.Message != "request with this Idempotency-Key is in progress" {
		t.Errorf("first envelope = %+v, want in-progress idempotency_conflict", env)
	}

	releaseHandler()
	second := wait()
	if second.code != http.StatusCreated {
		t.Fatalf("second response status = %d body %s, want 201", second.code, second.body)
	}
	if got := handlerCalls.Load(); got != 1 {
		t.Errorf("handler executions = %d, want exactly 1", got)
	}
	stored, ok := store.snapshot()
	if !ok || stored.StatusCode != http.StatusCreated || string(stored.ResponseBody) != `{"n":1}` {
		t.Errorf("stored record = %+v (ok=%v), want completed 201 n=1", stored, ok)
	}
	if store.releaseCalls != 2 {
		t.Errorf("releaseStale calls = %d, want 2", store.releaseCalls)
	}
	if store.staleDeletes != 1 {
		t.Errorf("stale deletes = %d, want 1 (loser must not delete successor placeholder)", store.staleDeletes)
	}
}

func TestIdempotencyConcurrentStaleReclaimExecutesOnce(t *testing.T) {
	store := newFakeStore()
	store.records["race-key"] = models.IdempotencyKey{
		Key:         "race-key",
		Method:      http.MethodPost,
		Path:        "/api/v1/x",
		RequestHash: requestHash(http.MethodPost, "/api/v1/x", []byte(`{"a":1}`)),
		StatusCode:  0,
		CreatedAt:   time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Millisecond),
	}
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"n":%d}`, n)
	})
	mw := NewIdempotencyMiddleware(store,
		WithIdempotencyLogger(discardLogger()),
		WithReservationTTL(30*time.Second))

	const workers = 8
	start := make(chan struct{})
	recorders := make([]*httptest.ResponseRecorder, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			recorders[i] = doRequest(mw, handler, http.MethodPost, "/api/v1/x", "race-key", `{"a":1}`)
		}(i)
	}
	close(start)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("handler executions = %d, want exactly 1", got)
	}
	stored, ok := store.record("race-key")
	if !ok {
		t.Fatal("record missing")
	}
	if stored.StatusCode != http.StatusCreated || string(stored.ResponseBody) != `{"n":1}` {
		t.Fatalf("stored record = status %d body %q", stored.StatusCode, stored.ResponseBody)
	}
	created := 0
	for i, rec := range recorders {
		switch rec.Code {
		case http.StatusCreated:
			created++
			if rec.Body.String() != string(stored.ResponseBody) {
				t.Errorf("worker %d: body = %q, want stored %q", i, rec.Body.String(), stored.ResponseBody)
			}
		case http.StatusConflict:
			env := decodeErrorEnvelope(t, rec.Body.Bytes())
			if env.Error != "idempotency_conflict" {
				t.Errorf("worker %d: error = %q, want idempotency_conflict", i, env.Error)
			}
		default:
			t.Errorf("worker %d: unexpected status %d body %s", i, rec.Code, rec.Body.String())
		}
	}
	if created == 0 {
		t.Error("no caller received the created response")
	}
}
