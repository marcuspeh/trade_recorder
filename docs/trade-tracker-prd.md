# Trade Tracker — Product Requirements Document

Status: Draft v1
Date: 2026-12-17
Owner: Marcus

## 1. Overview

A standalone, single-user trade journal for live (and backtest) trading algorithms.
Each strategy run owns one **tracker**: a cash + trade ledger that the framework
feeds automatically, valued daily from market-data-service, exposed through an API
and a mobile-friendly web UI over Tailscale.

The framework (both live and backtest) pushes tracker metadata, entry fills,
exit fills, and SL/TP changes. The user adds deposits, withdrawals, dividends,
and corrections from the UI. The tracker computes PnL, R-multiples, time-weighted
returns, and tearsheet-grade metrics per tracker and across all live trackers.

### Goals

- Living trade journal for every live algo, viewable from a phone browser over
  Tailscale while away from the laptop.
- One tracker per strategy run; multiple trackers run concurrently; an aggregate
  "all live algorithms" view.
- Automatic recording from the framework (live and backtest use the same push
  contract).
- Professional trade statistics: planned R:R, realized R-multiple, win rate,
  profit factor, expectancy, drawdown, time-weighted return.
- Accurate cash accounting for deposits/withdrawals/dividends with full edit
  history.

### Non-goals (v1)

- Placing, modifying, or cancelling orders. The tracker is record-only.
- Detecting or auto-closing when price touches SL/TP. Exits always come from the
  framework or manual entry.
- Multi-user, login, or RBAC. Single user; access is gated by Tailscale.
- Cash-sufficiency or risk checks. It journals fills that already happened; it
  never rejects a real fill for insufficient cash.
- Multi-currency / FX. US equities, USD base currency.
- Broker reconciliation or importing non-framework trades from IBKR.
- Tax-lot optimization beyond explicit lot matching and FIFO fallback.
- Stock splits (manual adjustment for v1).

## 2. Terminology

| Term | Meaning |
|---|---|
| **Tracker** | Ledger for one strategy run. `mode` is `live` or `backtest`. |
| **Entry (lot)** | One entry fill. Multiple entries/lots per symbol are allowed. |
| **Exit** | A fill that closes some or all of an entry's remaining quantity. Partial exits are allowed. |
| **Closed trade** | An entry with `remaining_quantity = 0` (aggregate of all its exits). |
| **External flow** | Deposit or withdrawal. Excluded from TWR by adjusting the period return. |
| **Internal cash flow** | Dividend, adjustment, fee. Affects return. |
| **Initial SL/TP** | Values at entry. Never changed by framework pushes; user correction allowed (audited). Define initial risk and planned R:R. |
| **Current SL/TP** | Mutable levels. Every change is recorded with a timestamp. |
| **Mark** | Latest available price for an open position (v1: latest daily close). |

## 3. Product flow

1. **Tracker upsert (framework, automatic).**
   The framework calls `PUT /api/v1/trackers/{key}` at startup and whenever
   metadata changes. Creates the tracker on first call; otherwise updates only
   framework-owned fields. The key is stable for the strategy run (for example
   `live:ibkr-account:momentum` or `backtest:run-<run-id>`). Each backtest run
   gets its own key (one tracker per run); there is no reset/replace endpoint
   in v1.

2. **Balances (user, UI/API).**
   The user records deposits, withdrawals, dividends, and adjustments whenever
   they happen — including mid-run. Starting deposit can be added before or
   after the first trade. The service does not require a deposit before
   recording trades.

3. **Order intent capture (framework, in memory).**
   When the framework submits an order it remembers:
   `order_ref → symbol, side, quantity, SL, TP, order type (bracket or plain)`.

4. **Entry fill (framework → API).**
   On entry fill: `POST /api/v1/trackers/{id}/entries` with symbol, side
   (`LONG`/`SHORT`), quantity, fill price, fill time, commission, initial SL/TP,
   `order_ref`, `external_id` (broker exec id, or synthetic id in backtest), and
   source (`live`/`backtest`). One fill creates one lot. Partial entry fills
   create one lot each; they share the same `order_ref`.

5. **Exit fill (framework → API).**
   On exit fill: `POST /api/v1/trackers/{id}/exits` with quantity, fill price,
   fill time, commission, `external_id`, `order_ref` and/or symbol, and optional
   explicit reason (`MANUAL` when the framework placed a non-bracket exit).
   Partial exits close part of a lot or span several lots FIFO.
   The tracker allocates PnL and R-multiple per allocation.

6. **SL/TP changes (framework → API).**
   When current SL/TP changes, the framework calls
   `PATCH /api/v1/trackers/{id}/entries/{entry_id}` with the new level(s).
   The tracker appends to SL/TP history. Initial values are never changed by
   framework pushes; the user may correct them via `PATCH /entries/{id}`
   (audited, see §5).

7. **Valuation (tracker, automatic).**
   A daily worker values every open lot at the latest daily close from
   market-data-service, computes cash and equity, and stores one row per NYSE
   trading date. For a live tracker it runs after the NYSE close; missing dates
   are backfilled from bar history. Backtest trackers are valued over their
   historical date range from daily bars. A deposit/withdrawal does not require
   an intraday snapshot (see TWR in §6).

8. **Dashboard (user, browser over Tailscale).**
   Per-tracker and aggregate dashboards show equity, TWR, metrics, open lots with
   marks and distance to SL/TP, trade log, cash ledger, and audit history.

### 3.1 Exit leg identification ("was it SL or TP?")

Findings from the current broker path:

- `BracketOrderResponse` returns only `ParentOrderId` and `ParentPermId`. Child
  leg order ids / perm ids are not returned.
- The fill webhook payload has `permId`, `execId`, `fillPrice`, `fillQty`,
  `orderRef`, `commission` — no order type or leg field.
- Exit legs match the entry by `orderRef` (opposite side); the framework cannot
  distinguish which child leg filled.

**Decision (v1):**

- Explicit reason always wins. The framework sends `reason: MANUAL` for fills
  from orders it placed without protective legs (plain market/limit exits).
- Otherwise the tracker infers the reason from the SL/TP levels **in effect
  for the matched entry at the exit's timestamp** (latest
  `entry_sl_tp_history` row with `changed_at <= exit_time` per field, else
  `initial_sl`/`initial_tp`):
  - LONG: `price >= tp_at_exit` → `TP`; `price <= sl_at_exit` → `SL`.
  - SHORT: `price <= tp_at_exit` → `TP`; `price >= sl_at_exit` → `SL`.
  - Neither condition (e.g. price between the levels) or no SL/TP → `UNKNOWN`.
- Inference is stored as `reason_source = INFERRED`. Later edits to current
  SL/TP (or initial levels) do not retroactively rewrite inferred reasons.
  The UI allows manual correction to `reason`, recorded in the audit log
  (`reason_source = MANUAL`).
- Partial exits are classified per exit fill.
- Future enhancement (out of scope): ibkr-proxy returns child leg ids or
  includes order type/leg in the fill report; the API already accepts an explicit
  `reason` with `reason_source = BROKER`.

## 4. Data model (MySQL)

Money, prices, quantities are `DECIMAL(20,6)`. Timestamps in `DATETIME(3)` UTC;
all NYSE-date logic uses `America/New_York`. IDs are UUID/ULID strings.
Schema is owned and migrated by the service; database name `trade_tracker`.

### trackers

| Column | Notes |
|---|---|
| id | PK |
| key | UNIQUE. Caller-supplied stable key used by upsert |
| mode | `live` \| `backtest` |
| name | framework-owned display name |
| strategy_name, run_id, broker_account | framework-owned metadata |
| base_currency | default `USD` |
| started_at | run start (framework-supplied) |
| ended_at | nullable; run end (framework-supplied: backtest range end or live stop) |
| meta | JSON, free-form framework metadata (config snapshot, params) |
| notes, tags, archived | user-owned fields preserved by upsert |
| created_at, updated_at, last_seen_at | |

### entries (lots)

| Column | Notes |
|---|---|
| id | PK |
| tracker_id | FK |
| external_id | broker exec id or synthetic backtest id; UNIQUE `(tracker_id, external_id)` when non-null |
| order_ref | strategy order correlation id |
| symbol | uppercase |
| side | `LONG` \| `SHORT` |
| quantity | original filled quantity > 0 |
| remaining_quantity | updated by exits |
| entry_price, entry_time | fill price/time |
| commission | entry fee |
| initial_sl, initial_tp | nullable; framework never changes them; user correction allowed (audited, appends history); missing levels are flagged in warnings/UI, never rejected |
| current_sl, current_tp | nullable; mutable |
| status | `OPEN` \| `PARTIALLY_CLOSED` \| `CLOSED` (derived from remaining qty) |
| source | `live` \| `backtest` \| `manual` |
| notes, tags | user-owned |
| deleted_at | nullable; soft delete |
| created_at, updated_at | |

Validation: quantity > 0, prices > 0. For framework bracket entries SL/TP
orientation is expected (LONG: SL < entry < TP; SHORT: TP < entry < SL); a
mis-oriented level is accepted but flagged in the UI rather than rejecting a
real fill.

### exits

One row per `(exit fill, entry)` allocation. A single fill spanning multiple
lots creates multiple rows sharing `external_id`.

| Column | Notes |
|---|---|
| id | PK |
| tracker_id, entry_id | FK |
| external_id | broker exec id / synthetic id; UNIQUE `(tracker_id, external_id, entry_id)` |
| quantity, price, exit_time | fill fields, allocated quantity |
| commission | allocated share of the fill's total commission (pro-rata by quantity; last allocation absorbs rounding) |
| reason | `SL` \| `TP` \| `MANUAL` \| `UNKNOWN` |
| reason_source | `INFERRED` \| `EXPLICIT` \| `BROKER` \| `MANUAL` |
| source | `live` \| `backtest` \| `manual` |
| realized_pnl, realized_r | computed at write, recalculated on edit |
| notes | user-owned |
| deleted_at | nullable; soft delete |
| created_at, updated_at | |

### entry_sl_tp_history

`entry_id`, `field` (`SL` \| `TP`), `old_price`, `new_price`, `changed_at`,
`source` (`framework` \| `user`).

### cash_flows

| Column | Notes |
|---|---|
| id | PK |
| tracker_id | FK |
| type | `DEPOSIT` \| `WITHDRAWAL` \| `DIVIDEND` \| `ADJUSTMENT` |
| amount | signed; positive = cash in |
| occurred_at | UTC |
| symbol | nullable; for dividends |
| external | derived: true for DEPOSIT/WITHDRAWAL, false for DIVIDEND/ADJUSTMENT |
| external_id | optional idempotency key, UNIQUE `(tracker_id, external_id)` when non-null |
| note | |
| deleted_at | soft delete |
| created_at, updated_at | |

### audit_log

`id`, `tracker_id`, `entity_type`, `entity_id`, `action`
(`CREATE`/`UPDATE`/`DELETE`), `before` JSON, `after` JSON, `at`, `actor`
(`api`/`ui`/`framework`).

### daily_closes

Cached market data: `symbol`, `trade_date` (NYSE date), `close`, `fetched_at`.
PK `(symbol, trade_date)`. Source: market-data-service daily bars.

### tracker_daily

One row per tracker per NYSE trading date.

`tracker_id, trade_date` PK; `cash`, `positions_value`, `equity`,
`external_flow`, `daily_return`, `computed_at`, `flags` (JSON; e.g. carried-forward marks).

### market_days

Cached market-calendar answers: `trade_date` PK, `status`, `is_trading_day`,
`session_close_utc`, `fetched_at`. Filled from market-data-service
`GetMarketCalendar` (single-date endpoint).

### idempotency_keys

`key` PK, `method`, `path`, `request_hash`, `status_code`, `response_body`,
`created_at`. Supports the optional `Idempotency-Key` header on POST/PUT.

Rebuilt for the affected date range whenever historical entries, exits, or cash
flows are edited/deleted, and backfilled on startup.

## 5. API

Base path `/api/v1`. JSON; timestamps RFC 3339 (UTC accepted, stored UTC).
All creation endpoints accept `Idempotency-Key` or an `external_id`; repeating
the same request returns the existing record (200) rather than duplicating.
An `external_id` that belongs to a soft-deleted record returns 409 (retries
must not silently resurrect deleted fills). No authentication
(Tailscale/network boundary). The `X-Actor` header (`api|ui|framework`,
default `api`) records the actor in the audit log. Errors use conventional
status codes with `{ "error": "..." }`; over-closing returns 422 with the
remaining available quantity.

### Trackers

- `PUT /trackers/{key}` — upsert tracker metadata. Body: `mode`, `name`,
  `strategy_name`, `run_id`, `broker_account`, `base_currency`, `started_at`,
  `ended_at` (optional), `meta`. Creates if missing; overwrites only
  framework-owned fields, preserves `notes`, `tags`, `archived`.
- `GET /trackers?mode=&archived=` — list with summary (equity, TWR, open lots,
  realized PnL).
- `GET /trackers/{id}` — detail with metadata and current cash/equity.
- `PATCH /trackers/{id}` — user-owned fields (`notes`, `tags`, `archived`).

### Cash ledger

- `POST /trackers/{id}/cash-flows` — `{type, amount, occurred_at, note,
  symbol?, external_id?}`. `DEPOSIT` must be positive (negative rejected with
  400); `WITHDRAWAL` accepts either sign and is stored negative; `ADJUSTMENT`
  may be signed.
- `GET /trackers/{id}/cash-flows?from=&to=`
- `PATCH /cash-flows/{id}` — edit any field; audited; recompute daily series.
- `DELETE /cash-flows/{id}` — soft delete; audited; recompute daily series.

### Entries / lots

- `POST /trackers/{id}/entries` — `{symbol, side, quantity, price, executed_at,
  commission?, stop_loss?, take_profit?, order_ref?, external_id?, source?,
  notes?, tags?}`. Returns the entry with computed `planned_rr`.
- `GET /trackers/{id}/entries?status=&symbol=&from=&to=`
- `GET /entries/{id}` — entry, exits, SL/TP history, realized totals.
- `PATCH /entries/{id}` — change current `stop_loss`/`take_profit` (appends
  SL/TP history), correct mistyped `initial_sl`/`initial_tp` (audited,
  appends SL/TP history with `source=user`; also moves the matching current
  level if it was never changed since entry; recalculates realized R), or
  correct user-facing fields/notes. Edits to economic fields are audited and
  trigger recomputation. Existing `INFERRED` exit reasons are not rewritten
  by level edits.
- `DELETE /entries/{id}` — soft delete only when it has no exits (audited).

### Exits

- `POST /trackers/{id}/exits` — `{quantity, price, executed_at, commission?,
  external_id?, entry_id?, order_ref?, symbol?, reason?, notes?}`.
  `commission` is the fill's total commission and is allocated pro-rata across
  the touched lots. Matching order:
  1. explicit `entry_id`;
  2. `order_ref`: open/partially-closed entries with that ref, oldest first;
  3. `symbol`: open entries for that symbol, oldest first (FIFO).
  If quantity exceeds available quantity across matched entries → 422.
  A fill may allocate across multiple entries, returning the allocation list.
- `PATCH /exits/{id}` — correct price, quantity, commission, time, reason,
  notes; audited; recompute.
- `DELETE /exits/{id}` — soft delete; audited; restore remaining quantity and
  recompute.

### Reads / analytics

- `GET /trackers/{id}/positions` — open and partially closed lots with current
  mark, unrealized PnL, unrealized R, distances to SL/TP (%, price), current
  planned R:R, as-of timestamp.
- `GET /trackers/{id}/trades` — closed trades (entry aggregated across exits)
  plus open trades; filters.
- `GET /trackers/{id}/equity?from=&to=` — daily series: date, cash,
  positions_value, equity, external_flow, daily_return, cumulative TWR, drawdown.
- `GET /trackers/{id}/stats?from=&to=` — metrics in §7.
- `GET /overview?mode=live` — aggregate across live, non-archived trackers:
  combined daily equity, combined TWR, combined stats, total open lots, cash
  balances, and per-tracker summary rows.
- `GET /audit?entity_type=&entity_id=` — audit history.

### Readiness

- `GET /healthz`, `GET /readyz`.

## 6. Accounting, valuation, and TWR

### 6.1 Cash and equity (as of any time t)

```
d = +1 for LONG, −1 for SHORT

trade_cash(t) = Σ exits(d × price × quantity − commission) where exit_time ≤ t
              + Σ entries(−d × price × quantity − commission) where entry_time ≤ t
cash(t)       = Σ cash_flows(amount) where occurred_at ≤ t and not deleted
                + trade_cash(t)
positions(t)  = Σ open lots signed_remaining × mark(symbol, t)
                (signed = +remaining for LONG, −remaining for SHORT)
equity(t)     = cash(t) + positions(t)
```

Cash may go negative (margin / late deposit) — allowed and displayed.

### 6.2 Valuation and market data

- Source: market-data-service SDK (`GetBars`, `GetBarsBatch`) for daily OHLCV
  bars and `GetMarketCalendar` for NYSE sessions. v1 marks use the latest daily
  close; **the current SDK exposes no intraday quote endpoint**, so "current
  price" means the latest available daily close, clearly labelled with its
  as-of date/time.
- **Prerequisite:** market-data-service must expose **raw/unadjusted** closes
  (`?adjusted=false` on the bars endpoints + Go SDK) before development of this
  service starts. That is a separate change in the `market-data-service` repo.
  Trade-tracker uses raw closes; dividends are entered manually as cash flows.
  (The service currently serves back-adjusted closes, which would double-count
  dividends and break marks across splits.)
- A `PriceSource` interface isolates the source so an intraday quote endpoint
  can be added later without changing accounting code.
- Live tracker: daily job after NYSE close (16:00 America/New_York) computes
  the day's row. On startup, missing trading dates since `started_at` are
  backfilled from daily bars. Days with no positions and no market activity
  still get a row so deposits/withdrawals on non-trading days are represented.
- Backtest tracker: daily rows computed over the backtest date range entirely
  from daily bars and ledger timestamps.
- `positions_value` uses daily close. If a tracked symbol has no bar for a date
  (holiday, halted, newly listed), carry forward the last known close; flag the
  row.

### 6.3 Time-weighted return (TWR)

Deposits and withdrawals are external flows and must not change return.
Dividends, fees, and trade PnL are internal and do affect return.

For each NYSE trading date `t`:

```
CF_t   = Σ deposit/withdrawal amounts with occurred_at in (prev_close, close_t]
V_t    = equity at close of t
V_{t-1} = equity at previous close (0 before the tracker's first date)

r_t = (V_t − CF_t) / V_{t-1} − 1      if V_{t-1} > 0
r_t = 0                                if V_{t-1} = 0
```

- Flows are treated as occurring at end of day. With daily-only marks, intraday
  sub-period TWR is not computable; this is the standard daily approximation and
  is exact for flows outside market hours (including weekend/holiday flows,
  which are included in the next trading day's `CF_t`).
- Cumulative TWR = `Π(1 + r_t) − 1`.
- Annualized TWR = `(1 + cumulative TWR)^(252 / N) − 1`, where N is the number
  of trading days with a return.
- Aggregate (all live trackers): sum equity and sum external flows across
  trackers per date, then apply the same formula.
- Dividends: add as `DIVIDEND` cash flow (not an external flow), so the cash
  credit raises equity and return. Requires raw (unadjusted) closes from
  market-data-service (see §6.2 prerequisite).

### 6.4 PnL, fees, and R-multiples

Direction `d = +1` for LONG, `−1` for SHORT.

Per exit allocation closing `q` of an entry with original quantity `Q`:

```
allocated_entry_fee = entry.commission × q / Q
realized_pnl        = d × (exit.price − entry.price) × q
                      − allocated_entry_fee − exit.commission
initial_risk_qty    = |entry.price − initial_sl| × q      (if initial_sl set)
realized_r          = realized_pnl / initial_risk_qty      (null if no SL)
```

- Closed trade: sum of its exit allocations. `trade_r = total realized PnL /
  (|entry − initial_sl| × entry.quantity)`. Entry commission is allocated
  pro-rata by quantity across the entry's exit allocations; the last active
  exit allocation absorbs any rounding remainder so allocations sum exactly
  to `entry.commission`.
- `planned_rr = |initial_tp − entry.price| / |entry.price − initial_sl|`
  (null unless both set).
- Unrealized: `d × (mark − entry.price) × remaining`, `unrealized_r =
  d × (mark − entry.price) / |entry.price − initial_sl|`.
- A trade is a win if total net realized PnL > 0, loss if < 0, scratch if 0.

## 7. Metrics

Per tracker and for the aggregate live view; optional date range filter.
Parity with the existing tearsheet metrics where applicable.

**Performance (from daily TWR series):**
starting value, ending value, net deposits,
total return (TWR), annualized TWR (CAGR), volatility, Sharpe (rf = 0),
Sortino, max drawdown + peak/trough dates, monthly return table, exposure
(share of trading days with an open lot, matching the tearsheet; plus average
fraction invested = mean `positions_value / equity`), count of trading days.

**Trade statistics (closed trades):**
number of trades, wins/losses/scratches, win rate, gross profit, gross loss,
net realized PnL, profit factor, average win, average loss, payoff ratio,
expectancy (currency and R), average realized R, average planned R:R,
R distribution buckets, max consecutive wins/losses, average holding duration,
long vs short breakdown, exit reason breakdown (SL/TP/MANUAL/UNKNOWN).

**Open positions:**
ticker, side, remaining qty, entry price/time, initial and current SL/TP,
last price and as-of, distance to SL/TP in price and %, unrealized PnL,
unrealized R, planned R:R and current R:R.

## 8. Framework integration

The client SDK lives in this repo as a standalone Go module
(`sdk/go/`, `github.com/marcuspeh/trade_recorder/sdk/go`), configured by
`TRACKER_URL` (empty = disabled) and `TRACKER_KEY`; same client for live and
backtest; calls are asynchronous and must never block or fail trading. The
framework (`trading_algo_framework`) adds a thin adapter over the SDK
(`app.WithTracker`), with these plumbing changes:

- **Fill identity:** `order.Fill` gains `OrderRef` and `ExternalID`; the live
  `fills.Registry` forwards `execId` and `orderRef`, and the backtest mock
  emits a deterministic synthetic `external_id` (order ref + fill seq) and the
  same order ref. `order.Fill` reaches the tracker adapter via a fan-out sink
  (`order.MultiSink`) alongside the existing tearsheet/registry sinks.
- **Order intents:** `order.OrderSink` hook called by `execution.Broker` at
  submit; the adapter remembers
  `order_ref → {symbol, side, qty, SL, TP, bracket}` at submission.
- **Fill role:** bracket entry fills → entry; bracket-leg fills (`orderRef`
  match) → exit with `reason` omitted (tracker infers); plain fills →
  classified by the adapter against the tracked open position per symbol
  (opposite side = exit with `reason: MANUAL`, otherwise entry). A plain
  opposite-side fill larger than the tracked open quantity (close-and-reverse)
  is split into an exit for the open quantity (`reason: MANUAL`) plus an entry
  for the remainder; one net position per symbol is assumed.
- **Meta upsert:** at run start and on metadata change:
  `PUT /api/v1/trackers/{key}`. For live: strategy name, run id, broker account,
  started_at, config meta. For backtest: strategy name, run id, backtest range
  (`started_at`/`ended_at`), symbols/params meta.
- **Entry fill:** POST entry using intent SL/TP + fill price/qty/commission/
  time (live fills are stamped on receipt; a broker timestamp can be used if
  later exposed) with `external_id` for idempotency.
- **Exit fill:** POST exit with `order_ref` + symbol + qty + price + commission.
  Omit `reason` for bracket exit legs (tracker infers). Send `MANUAL` for
  plain exits the framework placed itself.
- **SL/TP change:** the SDK exposes `UpdateLevels` → PATCH entry (resolved via
  `order_ref → entry_id`). **v1 gap:** the framework has no modify-bracket-leg
  capability today (`Executor.Update` changes limit price only), so automatic
  pushes wait until the broker interface supports it; manual SL/TP edits from
  the UI cover v1.
- **Delivery:** buffered async worker with retries/backoff; failures logged,
  never propagated to strategy execution. Idempotency keys derived from fill
  identity (`external_id`) make replays safe. Tearsheet remains independent.

## 9. UI (Vite React app)

Responsive, phone-first-checkable, simple functional dashboard. Vite React +
TypeScript + Tailwind app served by nginx behind the API origin (Docker:
`frontend` container / reverse proxy). UTC on the wire, displayed in
America/New_York with clear timezone label.

**Overview (`/`)**
- Cards: aggregate live equity, TWR, net PnL, open positions, win rate, profit
  factor, max drawdown.
- Aggregate equity curve with external flow markers.
- Per-tracker table (name, mode, status, equity, TWR, open lots, realized PnL,
  win rate, last update) linking to detail. Filters for live/backtest/archived.

**Tracker detail (`/trackers/:id`)**
- Header: name, mode, strategy/run metadata, broker account, started, status,
  framework meta JSON, user notes/tags, archive toggle.
- Equity curve (TWR), drawdown chart, metrics tiles, monthly returns table.
- Open positions table with mark, as-of, distances to SL/TP, unrealized PnL/R.
- Trades tab: closed and open, filters (symbol, side, date, reason, status),
  columns including planned R:R and realized R; detail drawer with entry,
  SL/TP history, exits, fee breakdown.
- Cash ledger tab with running balance; add/edit/delete deposit, withdrawal,
  dividend, adjustment.
- Manual actions: add entry (symbol, side, qty, price, time, fees, SL/TP,
  notes), add partial/full exit (choose lot or FIFO), update SL/TP, correct
  exit reason, edit entry/exit fields, soft delete with confirmation.
- Audit history tab.

## 10. Architecture & deployment

Repo layout mirrors `../config_store`:

```text
trade_recorder/
├── backend/     # Go service (own Dockerfile + docker-compose.yml, .env.example, tests/)
├── frontend/    # Vite React app (own Dockerfile + docker-compose.yml + nginx.conf)
├── sdk/go/      # standalone Go client module the framework imports
├── docs/
├── Makefile
└── README.md
```

- **Service (backend/):** Go service, port 8000; MySQL schema `trade_tracker`
  on the existing MySQL instance; migrations run on startup. Packages:
  `app/api`, `app/clients` (market data), `app/config`, `app/core` (pure
  domain), `app/database` (+ `migrations/`, `repositories/`), `app/middleware`,
  `app/services` (+ valuation scheduler).
- **Frontend (frontend/):** Vite React + TypeScript + Tailwind; built static
  assets served by nginx, which reverse-proxies `/api/` to the backend
  (`BACKEND_UPSTREAM`). React Query, axios, react-router-dom, Recharts.
- **SDK (sdk/go/):** plain HTTP client over its own types, importing nothing
  from the framework; framework adds the adapter (§8).
- **Network:** each service has its own compose file; backend joins the
  `spending-tracker-net` network where the shared MySQL lives (plus
  `logging-net` for the optional logging SDK); frontend + backend share a
  `trade-tracker-net` network. Covers framework containers calling via the
  Docker network.
- **Remote access:** frontend port bound to Tailscale only; no auth in the app.
- **Config:** discrete `MYSQL_*` env vars + `TRADE_TRACKER_PORT`,
  `MARKETDATA_URL`, valuation schedule, `LOG_*` (same style as config_store).
- **Observability:** structured logs (stdlib slog, optional logging Kafka SDK);
  `/healthz`, `/readyz`; failed valuation backfill surfaced in logs and a UI
  stale-data indicator (last successful valuation date).

## 11. Milestones

0. **Prerequisite (separate repo):** market-data-service raw/unadjusted closes
   option (`?adjusted=false` + Go SDK). Must land before milestone 2.
1. **Core ledger:** MySQL schema/migrations; trackers upsert, entries, exits
   (partial, matching rules), cash flows, corrections, audit; idempotency;
   PnL/R calculations; unit + API tests.
2. **Valuation & analytics:** market-data-service integration, daily closes and
   tracker_daily snapshots, backfill, TWR and all §7 metrics, aggregate view,
   recompute on edits.
3. **Framework integration:** `sdk/go` client, framework adapter + fill
   identity/intent plumbing, meta upsert, live + backtest parity, non-blocking
   delivery.
4. **Frontend:** overview, tracker detail, trades/positions/ledger/audit tabs,
   manual forms and corrections, mobile layout, charts.
5. **Deployment:** per-service Dockerfiles/compose, Tailscale access,
   README/runbook, Makefile.

## 12. Acceptance criteria

- Framework pushes a live bracket entry fill + partial exit fills + final exit;
  tracker shows lot, partial exits, realized PnL/R, closed trade, correct TWR.
- Exit reason is inferred correctly for clear SL/TP fills, `MANUAL` for
  framework plain exits, `UNKNOWN` otherwise; user can correct with audit.
- Deposit mid-run does not change TWR; withdrawal does not change TWR;
  dividend increases return; fees reduce realized PnL and return.
- Editing/deleting a historical cash flow, entry, or exit rebuilds affected
  daily rows and stats.
- Retrying the same entry/exit/cash-flow request does not duplicate records.
- Live tracker backfills missing daily closes after downtime.
- Aggregate live dashboard equals the sum of tracker equities/flows and
  computes combined TWR.
- All views usable on a phone browser over Tailscale.

## 13. Assumptions & open items

- **Market-data-service raw closes:** today it serves back-adjusted closes;
  exposing raw/unadjusted closes (`?adjusted=false`) is a prerequisite in the
  market-data-service repo before milestone 2. See §6.2.
- Existing MySQL instance is reachable from the Docker network
  (`spending-tracker-net`); database credentials provided via env.
- Live fills are stamped when received by the framework; exact broker execution
  timestamps are not in the current webhook payload (a future ibkr-proxy
  enhancement).
- Intraday "current price" requires a quote endpoint on market-data-service;
  v1 shows latest daily close.
- Tracker key naming convention and registry of live trackers live in framework
  config.
- Framework cannot modify bracket legs yet (`Executor.Update` changes limit
  price only), so automatic SL/TP pushes are deferred; the API and SDK method
  exist, and UI manual edits cover v1.
- Plain (non-bracket) fills are classified as entry vs exit by the framework
  adapter against tracked open positions per symbol.
- No stock-split handling in v1 (manual adjustment; note a cash `ADJUSTMENT`
  does not adjust share counts — edit the entry instead).
