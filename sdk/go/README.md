# trade_tracker Go SDK

Plain HTTP client for the `trade_tracker` API, used by the trading framework
adapter. Standard library only — it defines its own wire types and imports
nothing from the framework.

## Install

```bash
go get github.com/marcuspeh/trade_recorder/sdk/go
```

## Quick start

```go
package main

import (
    "context"
    "log"
    "time"

    tracker "github.com/marcuspeh/trade_recorder/sdk/go"
)

func main() {
    client := tracker.NewClientFromEnv()
    defer client.Close()

    // PUT /api/v1/trackers/{key}
    client.UpsertTracker("live-my-strategy", tracker.TrackerUpsertRequest{
        Mode:      "live",
        Name:      "My Strategy",
        StartedAt: time.Now().UTC(),
        Meta:      map[string]any{"symbols": []string{"AAPL", "MSFT"}},
    }, nil)

    // Seed open positions at startup (synchronous).
    open, err := client.ListOpenEntries(context.Background(), "tracker-id")
    if err != nil {
        log.Printf("seed entries: %v", err)
    }
    _ = open

    // POST /api/v1/trackers/{id}/entries — captures the server entry id.
    sl, tp := 120.25, 140.0
    client.CreateEntry("tracker-id", tracker.EntryRequest{
        Symbol:     "AAPL",
        Side:       "LONG",
        Quantity:   10,
        Price:      123.45,
        ExecutedAt: time.Now().UTC(),
        StopLoss:   &sl,
        TakeProfit: &tp,
        OrderRef:   "order-1",
        ExternalID: "fill-1",
    }, func(resp tracker.EntryResponse, err error) {
        if err != nil {
            return
        }
        log.Printf("entry %s created (warnings=%v)", resp.ID, resp.Warnings)
        // remember order_ref -> resp.ID for later UpdateLevels
    })

    // POST /api/v1/trackers/{id}/exits
    client.CreateExit("tracker-id", tracker.ExitRequest{
        Quantity:   10,
        Price:      130,
        ExecutedAt: time.Now().UTC(),
        OrderRef:   "order-1",
        Symbol:     "AAPL",
        ExternalID: "fill-2",
        // Reason omitted for bracket exit legs; send "MANUAL" for plain exits.
    }, nil)

    // PATCH /api/v1/entries/{id} — set current levels (nil clears that level).
    client.UpdateLevels("entry-id", &sl, &tp, nil)
}
```

## Configuration

Environment variables (read by `NewClientFromEnv`):

| Variable | Default | Meaning |
|---|---|---|
| `TRACKER_URL` | empty (disabled) | Tracker service root, e.g. `http://trade_tracker:8000`. Empty disables the client. |
| `TRACKER_KEY` | empty | Optional key sent as `X-API-Key` on every request. The current API has no authentication and ignores it; reserved for future use. |
| `TRACKER_TIMEOUT` | `5s` | Per-HTTP-request timeout (Go duration syntax, e.g. `2s`, `500ms`). |

`NewClient(Config{...})` accepts the same settings plus test/operational knobs
(zero values select the defaults):

| Config field | Default | Meaning |
|---|---|---|
| `BaseURL` | empty (disabled) | Tracker service root. Empty = disabled no-op client; no worker is started. |
| `Key` | empty | Sent as `X-API-Key` when non-empty. |
| `Timeout` | `5s` | Per-request timeout (applied via context to every attempt and to `ListOpenEntries`). |
| `Actor` | `framework` | Sent as `X-Actor` (`api`, `ui` or `framework`). |
| `QueueSize` | `1024` | Async queue buffer capacity. |
| `MaxAttempts` | `10` | Total attempts per event, including the first. |
| `RetryBase` | `1s` | Delay before the first retry; doubles each retry. |
| `RetryMax` | `60s` | Cap on retry delay. |
| `Logger` | `slog.Default()` | Receives queue-full, retry and drop logs. |
| `HTTPClient` | `&http.Client{}` | Optional custom HTTP client; the per-request timeout still applies. |

Every request sends `Content-Type: application/json`, `Accept:
application/json`, and `X-Actor` (plus `X-API-Key` when `Key` is set).

## Async delivery semantics

`UpsertTracker`, `CreateEntry`, `CreateExit` and `UpdateLevels` enqueue an event
and return without blocking the caller. A single worker goroutine processes
events in FIFO submit order (entry → exits → level updates), retrying the same
event head-of-line before moving on so submit order is preserved.

- **Retries:** exponential backoff `RetryBase` doubling up to `RetryMax`
  (default 1s → 60s), up to `MaxAttempts` attempts (default 10).
- **Retryable:** network/transport errors, HTTP 408, 429 and 5xx.
- **Not retried:** other 4xx (including 409 `external_id` mismatch or
  soft-deleted record) and non-2xx statuses outside 408/429/5xx; dropped after
  one attempt. Malformed 2xx response bodies, local request-construction errors
  (e.g. malformed `TRACKER_URL`) and request JSON-marshal errors are also
  dropped. Redirects are followed by the default `http.Client`; only the final
  non-2xx status is classified (a custom `HTTPClient` with redirect handling
  changes this).
- **Failure handling:** after a permanent failure or exhausted retries the
  event is logged at error level (including the `external_id`, or tracker key /
  entry id for events without one) and dropped. Errors are never propagated to
  the caller and never block trading.
- **Full buffer:** if the queue is full the event is logged at error level with
  its `external_id` and dropped immediately; the caller never blocks. This is
  an accepted trade-off — the tracker is a journal, not the system of record.
- **Callbacks:** the optional `onDone` callback is invoked exactly once with
  either the parsed response (`err == nil`) or an error (`*APIError` for HTTP
  failures, `ErrQueueFull`, `ErrClosed`, `context.Canceled` when shut down).
  When the event completes it runs on the worker goroutine; when the event is
  dropped before queueing (queue full, client closed, JSON-marshal failure) it
  runs synchronously on the calling goroutine. On a disabled client callbacks
  are never invoked. Keep callbacks fast and non-blocking, and never call
  `Shutdown`/`Close` from a callback running on the worker goroutine (it would
  deadlock waiting on itself).
- **Disabled client** (`BaseURL`/`TRACKER_URL` empty): all async methods are
  no-ops and `ListOpenEntries` returns `nil, nil`; no worker goroutine is
  started and no network calls are made.

### Idempotency and dedupe

The SDK never changes an event's payload between retry attempts. Callers should
set `external_id` from the fill identity (`order.Fill.ExternalID`) on entries
and exits:

- `CreateEntry` / `CreateExit`: the server deduplicates by
  `(tracker, external_id)`. If a request was committed but the response was
  lost, the retry gets the existing record back (`200`, same entry id) rather
  than creating a duplicate. Reusing an `external_id` with different economic
  fields, or one belonging to a soft-deleted record, returns `409` — the SDK
  logs and drops it without retrying.
- `UpsertTracker` is naturally idempotent, but `PUT /trackers/{key}`
  overwrites all framework-owned fields with the payload (only user-owned
  `notes`, `tags`, `archived` are preserved). Always send the complete
  `TrackerUpsertRequest`: omitted optional fields — including nil pointer
  fields and `Meta` — are absent from the JSON and get cleared/defaulted
  server-side.
- `UpdateLevels` always sends both `stop_loss` and `take_profit`; `nil` encodes
  as JSON `null` (clears that level) so the PATCH sets the current levels
  explicitly. The server only appends SL/TP history when a level changes, so
  retries are idempotent.

`CreateEntry`'s response (via `onDone`) includes the entry `ID` and
`Warnings`, so the framework adapter can remember `order_ref → entry_id` for
later `UpdateLevels` calls.

### Shutdown

- `Shutdown(ctx)` stops accepting new events, drains the queued events with
  normal retry behavior, and waits for the worker to finish. If `ctx` expires
  first, in-flight requests and pending retry waits are canceled, remaining
  queued events are dropped (logged and reported to callbacks with an error),
  and `ctx.Err()` is returned.
- `Close()` calls `Shutdown` with a 5 second timeout.
- On a disabled client both are no-ops.
- `Shutdown` is intended to be called once. Concurrent calls are safe, but the
  worker context is shared: if one caller's `ctx` expires it cancels the worker
  and aborts the other caller's drain as well. Callbacks and custom HTTP
  transports are expected to be fast/bounded so draining can complete within
  the caller's deadline. Never call `Shutdown`/`Close` from a worker callback.

Events submitted after `Shutdown`/`Close` are dropped and reported to their
callbacks with `ErrClosed`.

## Methods

| Method | Request | Delivery | API |
|---|---|---|---|
| `UpsertTracker(key, req, onDone)` | `TrackerUpsertRequest` | async | `PUT /api/v1/trackers/{key}` |
| `CreateEntry(trackerID, req, onDone)` | `EntryRequest` | async | `POST /api/v1/trackers/{id}/entries` |
| `CreateExit(trackerID, req, onDone)` | `ExitRequest` | async | `POST /api/v1/trackers/{id}/exits` |
| `UpdateLevels(entryID, stopLoss, takeProfit, onDone)` | `*float64` levels | async | `PATCH /api/v1/entries/{id}` |
| `ListOpenEntries(ctx, trackerID)` | — | sync | `GET /api/v1/trackers/{id}/entries?status=OPEN,PARTIALLY_CLOSED` |
| `Enabled()` | — | — | reports whether the client is enabled and not shut down |

`ListOpenEntries` returns `[]Entry` (its `CurrentSL`/`CurrentTP`/`InitialSL`/
`InitialTP` pointers and `RemainingQuantity` are directly usable for
classification and `UpdateLevels`).

### Types and decimals

All types are plain structs matching the API wire field names. Decimal fields
(`quantity`, `price`, `commission`, `stop_loss`, `take_profit`, `*_sl`, `*_tp`,
`planned_rr`, etc.) are `float64` in the SDK: requests encode them as JSON
numbers via Go's shortest round-trip decimal form (e.g. `123.45` → `123.45`;
the API also accepts numeric strings), and responses decode the server's JSON
numbers (emitted at 6 decimal places for money and 12 for returns). Note that
`float64` is binary floating point: typical prices/quantities round-trip
exactly, but values needing more than ~15 significant digits of decimal
precision cannot be represented exactly — if arbitrary precision matters, use
the API directly (it accepts numeric strings). Nullable levels and returns are
pointers (`nil` = unset/null). Timestamps are `time.Time` (RFC3339 UTC on the
wire).

API error responses are returned to callbacks as `*APIError` with `StatusCode`
and a truncated response `Body`.
