package tracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultTimeout      = 5 * time.Second
	defaultActor        = "framework"
	defaultQueueSize    = 1024
	defaultMaxAttempts  = 10
	defaultRetryBase    = 1 * time.Second
	defaultRetryMax     = 60 * time.Second
	defaultCloseTimeout = 5 * time.Second
	maxResponseBytes    = 4 << 20
	maxErrorBodyChars   = 512
)

// Sentinel errors returned to callbacks when work is dropped before or after
// being queued.
var (
	ErrQueueFull = errors.New("tracker sdk: queue full")
	ErrClosed    = errors.New("tracker sdk: client closed")
)

// APIError is a non-2xx HTTP response from the tracker API.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("tracker api: status %d", e.StatusCode)
	}
	return fmt.Sprintf("tracker api: status %d: %s", e.StatusCode, e.Body)
}

// Config configures a Client. Zero values select defaults; an empty BaseURL
// disables the client (all asynchronous methods are no-ops and
// ListOpenEntries returns nil, nil).
type Config struct {
	// BaseURL is the tracker service root, e.g. "http://trade-tracker:8000".
	BaseURL string
	// Key, when non-empty, is sent as the X-API-Key header on every request.
	// The current API has no authentication and ignores the header; it is
	// reserved for future use.
	Key string
	// Timeout is the per-HTTP-request timeout (default 5s).
	Timeout time.Duration
	// Actor is sent as the X-Actor header (default "framework").
	Actor string
	// QueueSize is the async queue capacity (default 1024).
	QueueSize int
	// MaxAttempts is the total attempts per event including the first
	// (default 10).
	MaxAttempts int
	// RetryBase is the delay before the first retry; doubles per retry
	// (default 1s).
	RetryBase time.Duration
	// RetryMax caps the retry delay (default 60s).
	RetryMax time.Duration
	// Logger receives queue/drop/retry logs (default slog.Default()).
	Logger *slog.Logger
	// HTTPClient overrides the HTTP client (default &http.Client{}); the
	// per-request timeout still applies via context.
	HTTPClient *http.Client
}

// Client is an asynchronous client for the trade tracker API.
type Client struct {
	cfg        Config
	httpClient *http.Client
	logger     *slog.Logger
	disabled   bool

	mu     sync.RWMutex
	closed bool
	queue  chan job

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// NewClientFromEnv builds a Client from TRACKER_URL, TRACKER_KEY and
// TRACKER_TIMEOUT. An empty TRACKER_URL yields a disabled no-op client.
func NewClientFromEnv() *Client {
	cfg := Config{
		BaseURL: os.Getenv("TRACKER_URL"),
		Key:     strings.TrimSpace(os.Getenv("TRACKER_KEY")),
	}
	if raw := strings.TrimSpace(os.Getenv("TRACKER_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			slog.Warn("tracker sdk: invalid TRACKER_TIMEOUT; using default",
				"value", raw, "default", defaultTimeout)
		} else {
			cfg.Timeout = d
		}
	}
	return NewClient(cfg)
}

// NewClient builds a Client and starts its worker goroutine unless BaseURL is
// empty. Callers must eventually call Shutdown or Close on an enabled client.
func NewClient(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Actor == "" {
		cfg.Actor = defaultActor
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueueSize
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = defaultRetryBase
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = defaultRetryMax
	}
	if cfg.RetryMax < cfg.RetryBase {
		cfg.RetryMax = cfg.RetryBase
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	c := &Client{
		cfg:        cfg,
		httpClient: httpClient,
		logger:     logger,
	}
	if cfg.BaseURL == "" {
		c.disabled = true
		return c
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.queue = make(chan job, cfg.QueueSize)
	c.done = make(chan struct{})
	go c.run()
	return c
}

// Enabled reports whether the client delivers events (false when BaseURL is
// empty or after Shutdown/Close).
func (c *Client) Enabled() bool {
	if c.disabled {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return !c.closed
}

type job struct {
	kind       string
	externalID string
	// do performs one HTTP attempt. It returns err == nil on success (after
	// invoking any success callback) or retryable=false for permanent errors.
	do func(ctx context.Context) (retryable bool, err error)
	// onFail is invoked exactly once when the job is dropped (queue full,
	// closed, permanent error or retry exhaustion).
	onFail func(error)
}

func (c *Client) submit(j job) {
	if c.disabled {
		return
	}
	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		c.logger.Error("tracker sdk: client closed; dropping event",
			"kind", j.kind, "external_id", j.externalID, "err", ErrClosed)
		if j.onFail != nil {
			j.onFail(ErrClosed)
		}
		return
	}
	select {
	case c.queue <- j:
		c.mu.RUnlock()
	default:
		c.mu.RUnlock()
		c.logger.Error("tracker sdk: queue full; dropping event",
			"kind", j.kind, "external_id", j.externalID,
			"queue_size", c.cfg.QueueSize, "err", ErrQueueFull)
		if j.onFail != nil {
			j.onFail(ErrQueueFull)
		}
	}
}

func (c *Client) failSync(kind, externalID string, err error, onFail func(error)) {
	c.logger.Error("tracker sdk: dropping event",
		"kind", kind, "external_id", externalID, "err", err)
	if onFail != nil {
		onFail(err)
	}
}

func (c *Client) run() {
	defer close(c.done)
	for j := range c.queue {
		if err := c.execute(j); err != nil {
			c.logger.Error("tracker sdk: dropping event after failure",
				"kind", j.kind, "external_id", j.externalID, "err", err)
			if j.onFail != nil {
				j.onFail(err)
			}
		}
	}
}

// execute retries the same job head-of-line before the worker moves on, so
// submit order is preserved across the whole queue.
func (c *Client) execute(j job) error {
	ctx := c.ctx
	delay := c.cfg.RetryBase
	for attempt := 1; attempt <= c.cfg.MaxAttempts; attempt++ {
		retryable, err := j.do(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), err)
		}
		if !retryable {
			return err
		}
		if attempt == c.cfg.MaxAttempts {
			return fmt.Errorf("after %d attempts: %w", attempt, err)
		}
		c.logger.Warn("tracker sdk: request failed; retrying",
			"kind", j.kind, "external_id", j.externalID,
			"attempt", attempt, "retry_in", delay, "err", err)
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), err)
		}
		delay = nextRetryDelay(delay, c.cfg.RetryMax)
	}
	return nil
}

// nextRetryDelay doubles the current delay, capped at max.
func nextRetryDelay(d, max time.Duration) time.Duration {
	next := d * 2
	if next <= 0 || next > max {
		return max
	}
	return next
}

// Shutdown stops accepting new events, flushes the queued events with normal
// retry behavior, and waits for the worker to finish. If ctx expires first,
// in-flight requests and pending retries are canceled, remaining queued events
// are dropped (logged and reported to their callbacks), and ctx.Err() is
// returned. Shutdown is a no-op on a disabled client.
//
// Shutdown is intended to be called once. Concurrent calls are safe, but the
// worker context is shared: if any caller's ctx expires it cancels the worker
// and aborts the other caller's drain too. Callbacks and custom HTTP transports
// are expected to be fast/bounded so that draining can complete before ctx
// expires. Do not call Shutdown or Close from inside a callback invoked by the
// worker goroutine (it would wait on itself).
func (c *Client) Shutdown(ctx context.Context) error {
	if c.disabled {
		return nil
	}
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.queue)
	}
	c.mu.Unlock()
	select {
	case <-c.done:
		c.cancel()
		return nil
	case <-ctx.Done():
		c.cancel()
		<-c.done
		return ctx.Err()
	}
}

// Close calls Shutdown with a 5 second timeout.
func (c *Client) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), defaultCloseTimeout)
	defer cancel()
	return c.Shutdown(ctx)
}

// UpsertTracker enqueues PUT /api/v1/trackers/{key}. It is naturally
// idempotent, but the server overwrites all framework-owned fields with the
// payload, so always send the complete TrackerUpsertRequest (omitted optional
// fields are cleared/defaulted).
//
// onDone is optional. It runs on the worker goroutine when the request
// completes, or synchronously on the calling goroutine if the event is dropped
// before queueing (queue full, client closed, JSON marshal failure). Keep it
// fast and non-blocking; do not call Shutdown/Close from the worker callback.
func (c *Client) UpsertTracker(key string, req TrackerUpsertRequest, onDone func(Tracker, error)) {
	if c.disabled {
		return
	}
	fail := func(err error) {
		if onDone != nil {
			onDone(Tracker{}, err)
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		c.failSync("upsert_tracker", key, err, fail)
		return
	}
	path := "/api/v1/trackers/" + url.PathEscape(key)
	c.submit(job{
		kind:       "upsert_tracker",
		externalID: key,
		do: func(ctx context.Context) (bool, error) {
			data, err := c.doRequest(ctx, http.MethodPut, path, body)
			if err != nil {
				return isRetryable(err), err
			}
			var resp Tracker
			if err := json.Unmarshal(data, &resp); err != nil {
				return false, fmt.Errorf("decode upsert tracker response: %w", err)
			}
			if onDone != nil {
				onDone(resp, nil)
			}
			return false, nil
		},
		onFail: fail,
	})
}

// CreateEntry enqueues POST /api/v1/trackers/{trackerID}/entries. Include
// ExternalID so retries and replays are deduplicated by the server.
//
// onDone is optional and receives the created (or replayed) entry, including
// its ID for remembering order_ref -> entry_id. It runs on the worker goroutine
// when the request completes, or synchronously on the calling goroutine if the
// event is dropped before queueing (queue full, client closed, JSON marshal
// failure). Keep it fast and non-blocking; do not call Shutdown/Close from the
// worker callback.
func (c *Client) CreateEntry(trackerID string, req EntryRequest, onDone func(EntryResponse, error)) {
	if c.disabled {
		return
	}
	fail := func(err error) {
		if onDone != nil {
			onDone(EntryResponse{}, err)
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		c.failSync("create_entry", req.ExternalID, err, fail)
		return
	}
	path := "/api/v1/trackers/" + url.PathEscape(trackerID) + "/entries"
	c.submit(job{
		kind:       "create_entry",
		externalID: req.ExternalID,
		do: func(ctx context.Context) (bool, error) {
			data, err := c.doRequest(ctx, http.MethodPost, path, body)
			if err != nil {
				return isRetryable(err), err
			}
			var resp EntryResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				return false, fmt.Errorf("decode create entry response: %w", err)
			}
			if onDone != nil {
				onDone(resp, nil)
			}
			return false, nil
		},
		onFail: fail,
	})
}

// CreateExit enqueues POST /api/v1/trackers/{trackerID}/exits. Include
// ExternalID so retries and replays are deduplicated by the server.
//
// onDone is optional and receives the allocations and created flag. It runs on
// the worker goroutine when the request completes, or synchronously on the
// calling goroutine if the event is dropped before queueing (queue full, client
// closed, JSON marshal failure). Keep it fast and non-blocking; do not call
// Shutdown/Close from the worker callback.
func (c *Client) CreateExit(trackerID string, req ExitRequest, onDone func(ExitResponse, error)) {
	if c.disabled {
		return
	}
	fail := func(err error) {
		if onDone != nil {
			onDone(ExitResponse{}, err)
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		c.failSync("create_exit", req.ExternalID, err, fail)
		return
	}
	path := "/api/v1/trackers/" + url.PathEscape(trackerID) + "/exits"
	c.submit(job{
		kind:       "create_exit",
		externalID: req.ExternalID,
		do: func(ctx context.Context) (bool, error) {
			data, err := c.doRequest(ctx, http.MethodPost, path, body)
			if err != nil {
				return isRetryable(err), err
			}
			var resp ExitResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				return false, fmt.Errorf("decode create exit response: %w", err)
			}
			if onDone != nil {
				onDone(resp, nil)
			}
			return false, nil
		},
		onFail: fail,
	})
}

// UpdateLevels enqueues PATCH /api/v1/entries/{entryID} with the entry's
// current stop loss and take profit. Both levels are always sent; nil clears
// that level (JSON null). Idempotent because the server only appends SL/TP
// history when a level changes.
//
// onDone is optional. It runs on the worker goroutine when the request
// completes, or synchronously on the calling goroutine if the event is dropped
// before queueing (queue full, client closed, JSON marshal failure). Keep it
// fast and non-blocking; do not call Shutdown/Close from the worker callback.
func (c *Client) UpdateLevels(entryID string, stopLoss, takeProfit *float64, onDone func(EntryResponse, error)) {
	if c.disabled {
		return
	}
	fail := func(err error) {
		if onDone != nil {
			onDone(EntryResponse{}, err)
		}
	}
	body, err := json.Marshal(UpdateLevelsRequest{StopLoss: stopLoss, TakeProfit: takeProfit})
	if err != nil {
		c.failSync("update_levels", entryID, err, fail)
		return
	}
	path := "/api/v1/entries/" + url.PathEscape(entryID)
	c.submit(job{
		kind:       "update_levels",
		externalID: entryID,
		do: func(ctx context.Context) (bool, error) {
			data, err := c.doRequest(ctx, http.MethodPatch, path, body)
			if err != nil {
				return isRetryable(err), err
			}
			var resp EntryResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				return false, fmt.Errorf("decode update levels response: %w", err)
			}
			if onDone != nil {
				onDone(resp, nil)
			}
			return false, nil
		},
		onFail: fail,
	})
}

// ListOpenEntries synchronously fetches open and partially closed entries
// (GET /api/v1/trackers/{trackerID}/entries?status=OPEN,PARTIALLY_CLOSED) so
// the caller can seed its open-position state. It uses ctx with the client
// timeout applied. On a disabled client it returns nil, nil without making a
// request.
func (c *Client) ListOpenEntries(ctx context.Context, trackerID string) ([]Entry, error) {
	if c.disabled {
		return nil, nil
	}
	q := url.Values{}
	q.Set("status", "OPEN,PARTIALLY_CLOSED")
	path := "/api/v1/trackers/" + url.PathEscape(trackerID) + "/entries?" + q.Encode()
	data, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode list entries response: %w", err)
	}
	return out.Entries, nil
}

// isRetryable reports whether err warrants another attempt: network/transport
// errors, 408, 429 and 5xx are retried; other statuses (including 409 for
// external_id conflicts/deleted records), canceled contexts and local
// request-construction errors (malformed URL) are permanent.
func isRetryable(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusRequestTimeout ||
			apiErr.StatusCode == http.StatusTooManyRequests ||
			apiErr.StatusCode >= 500
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Op == "parse" {
		return false
	}
	return true
}

func (c *Client) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.cfg.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Actor", c.cfg.Actor)
	if c.cfg.Key != "" {
		req.Header.Set("X-API-Key", c.cfg.Key)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Body:       truncate(strings.TrimSpace(string(data)), maxErrorBodyChars),
		}
	}
	return data, nil
}

// truncate returns at most max bytes of s without splitting a UTF-8 rune,
// followed by "...".
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
