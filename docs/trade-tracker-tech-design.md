# Trade Tracker — Technical Design

Status: Draft v1
Date: 2026-12-17
Companion to: [`trade-tracker-prd.md`](trade-tracker-prd.md)

**Purpose:** record filled trades (pushed by the trading framework, or entered
manually) and serve trade reports — positions, closed trades, cash ledger,
equity/TWR series, performance and trade statistics, audit history. It is a
record-and-report service: it never places or modifies orders.

> **Prerequisite — must be done before development of this service starts:**
> `market-data-service` currently serves split- and dividend-back-adjusted
> daily closes. It must expose a raw/unadjusted close option
> (`?adjusted=false` on `GET /market-data/{ticker}` and `POST /market-data/batch`,
> plus the Go SDK) and trade-tracker will use raw closes. This is a separate
> task in the `market-data-service` repo — **do not implement it as part of
> trade-tracker**. Milestone 2 (valuation) cannot be correct without it.
> See §14 item 1.

This document turns the PRD into buildable decisions: package layout (modelled
on `../config_store`), schema details, algorithms, integration contracts
against the *current* code in `market-data-service`, `trading_algo_framework`
and `mysql_docker`, and the places where the PRD needs a correction before
implementation.

**Section 14 lists the decisions** — read it first if you only read one
section.

---

## 1. Architecture

```text
                    ┌──────────────────────────────┐
  framework (Go) ──▶│  backend (Go, :8000)          │──▶ MySQL 8 (`trade_tracker`)
  live + backtest   │  /api/v1/*                    │
  via sdk/go        └──────────────┬───────────────┘
                                   │ marketdata SDK
                    ┌──────────────▼───────────────┐
  phone browser ──▶ │ frontend (nginx: SPA + /api)  │──▶ market-data-service :3556
  over Tailscale    └──────────────────────────────┘
```

- **`backend/`** — one Go binary. HTTP API, ledger/valuation/analytics,
  valuation scheduler, migrations-on-startup. Single process, no message
  broker, no auth.
- **`frontend/`** — Vite React static build served by nginx. nginx serves the
  SPA with history fallback and reverse-proxies `/api/` to `backend`.
- **`sdk/go/`** — standalone Go module (`github.com/marcuspeh/trade_recorder/sdk/go`),
  the HTTP client + async delivery worker the framework imports. Own module so
  the framework `go get`s it like `config_store/sdk/go`; it imports nothing
  from the framework (the framework-side adapter maps `order.Fill` → SDK calls).
- **MySQL** — existing shared container, new schema `trade_tracker`.

Single-user, single-writer load profile: every write is a short MySQL
transaction with a per-tracker row lock, and daily-series recomputation is
synchronous before the response returns (with a crash-safe dirty marker as
fallback). Nothing needs a queue.

## 2. Repository layout (mirrors `../config_store`)

```text
trade_recorder/
├── backend/                           # Go service (own Dockerfile + docker-compose.yml)
│   ├── app/
│   │   ├── main.go                    # entrypoint: wiring, scheduler, graceful shutdown
│   │   ├── logging_setup.go           # slog + optional logging SDK
│   │   ├── api/
│   │   │   └── routes.go              # /api/v1 handlers, DTOs, error envelope
│   │   ├── clients/
│   │   │   └── marketdata.go          # PriceSource iface + mds adapter + cache
│   │   ├── config/
│   │   │   └── settings.go            # env config
│   │   ├── core/                      # PURE domain (plain structs, no SQL/HTTP/clock)
│   │   │   ├── models.go
│   │   │   ├── money.go               # decimal helpers, rounding
│   │   │   ├── ledger.go              # validation, matching, allocation, PnL/R, reason
│   │   │   ├── valuation.go           # daily series builder, TWR
│   │   │   └── analytics.go           # §7 metrics
│   │   ├── database/
│   │   │   ├── session.go             # sql.DB setup, migrations on startup
│   │   │   ├── migrations/            # numbered SQL (go:embed)
│   │   │   ├── models/                # row structs / scan helpers
│   │   │   └── repositories/
│   │   │       ├── tracker.go
│   │   │       ├── entry.go
│   │   │       ├── exit.go
│   │   │       ├── cash_flow.go
│   │   │       ├── audit.go
│   │   │       └── daily.go
│   │   ├── middleware/
│   │   │   ├── correlation.go         # request id
│   │   │   └── idempotency.go         # Idempotency-Key, X-Actor
│   │   └── services/
│   │       ├── ledger_service.go      # tx orchestration: entries, exits, cash flows
│   │       ├── valuation_service.go   # recompute, backfill, dirty marker
│   │       ├── analytics_service.go   # stats/equity/overview reads
│   │       └── valuation_scheduler.go # daily job (mirrors config_store sync_scheduler.py)
│   ├── tests/                         # API integration tests (unit tests co-located in Go)
│   ├── Dockerfile
│   ├── docker-compose.yml
│   ├── .env.example
│   ├── go.mod                         # module github.com/marcuspeh/trade_recorder/backend
│   └── go.sum
├── frontend/                          # Vite React UI (own Dockerfile + docker-compose.yml)
│   ├── src/
│   │   ├── api/                       # client.ts, types.ts, <resource>.ts
│   │   ├── components/                # Layout, ErrorBanner, charts, ResponsiveTable
│   │   │   └── ui/                    # Button, Input, Modal
│   │   ├── hooks/                     # queries.ts, mutations.ts, queryKeys.ts
│   │   ├── lib/                       # utils.ts, formatters (NY time, money)
│   │   ├── pages/                     # OverviewPage, TrackerDetailPage
│   │   ├── styles/index.css
│   │   └── utils/validation.ts
│   ├── Dockerfile
│   ├── docker-compose.yml
│   ├── nginx.conf
│   ├── .env.development / .env.example
│   ├── index.html, vite.config.ts, tsconfig.json
│   ├── tailwind.config.ts, postcss.config.js
│   └── package.json
├── sdk/
│   └── go/                            # module github.com/marcuspeh/trade_recorder/sdk/go
│       ├── client.go                  # HTTP client for /api/v1 + async delivery worker
│       ├── README.md
│       ├── go.mod
│       └── go.sum
├── docs/
├── Makefile                           # help, dev-backend, dev-frontend, build, test, lint, clean
└── README.md
```

Notes on the mapping from `config_store`:

- Same top-level shape: `backend/`, `frontend/`, `sdk/`, `docs/`, `Makefile`,
  `README.md`; each of backend/frontend has its own Dockerfile and
  docker-compose.yml; nginx proxies `/api/` via a `BACKEND_UPSTREAM` envsubst
  template.
- Python packages map to Go packages with the same roles: `api/routes.py` →
  `app/api/routes.go`, `clients/mongo.py` → `app/clients/marketdata.go`,
  `config/settings.py` → `app/config/settings.go`, `core/models.py` →
  `app/core/*`, `database/{models,repositories,session.py}` →
  `app/database/...`, `services/config_service.py` → `app/services/ledger_service.go`
  (and the other services), `services/sync_scheduler.py` →
  `services/valuation_scheduler.go`,
  `middleware/correlation.py` → `app/middleware/`.
- Go tests are co-located (`ledger_test.go`) per Go convention; only the
  cross-cutting API integration tests live in `backend/tests/`.
- No `.venv`/`uv`; everything builds with `go`.
- `sdk/python/` is not needed in v1 (the only consumer is the Go framework);
  add it later if a Python tool needs to push trades.

The `core` package takes plain Go structs and returns plain Go structs — no
SQL, no HTTP, no clock. That is where the accounting correctness lives and
where table-driven unit tests give the most value.

## 3. Foundational choices

| Topic | Decision | Rationale |
|---|---|---|
| Money | `DECIMAL(20,6)` in MySQL; `github.com/shopspring/decimal` in Go; scan as `string` | Exact arithmetic; no float drift in PnL/R/TWR chains |
| Returns | `DECIMAL(20,12)` in `tracker_daily` | Enough precision to chain TWR over years |
| Wire format | JSON numbers, money rounded half-up to 6 dp, returns to 12 dp | JS reads numbers directly; 6 dp × realistic account sizes is far inside IEEE-754 safety; server-side math stays exact |
| IDs | ULID strings (`github.com/oklog/ulid/v2`) | Sortable, no auto-increment leakage, matches PRD |
| HTTP | Go 1.24 stdlib `net/http` `ServeMux` (method+pattern routing) | No router dependency; consistent with the framework's minimal-dep style |
| DB access | `database/sql` + `go-sql-driver/mysql`, hand-written SQL | The queries are few and mostly joins; an ORM adds noise |
| Migrations | Embedded numbered `NNN_name.sql`, `schema_migrations(version, checksum, applied_at)`, forward-only | Same pattern as `spending_tracker/migrations`; refuse to start if an applied checksum changed |
| Logging | `log/slog` to stdout + request-id middleware; optional `logging` Go Kafka SDK when `LOG_KAFKA_BROKERS` is set (same `LOG_*` env shape and `logging-net` as `config_store`, `LOG_DISABLED=1` for local dev) | Mirrors `config_store`; no dependency when disabled |
| Time | Store UTC `DATETIME(3)`; all date logic via `America/New_York` loaded with `time.LoadLocation` | Matches PRD; no `TZ` env dependence |

Money rounding rule: compute at full decimal precision, round half-up to 6 dp
on persist to `realized_pnl` and `tracker_daily` money columns; round to 12 dp
on persist to `daily_return`. Stats are computed from the stored rows and
rounded at serialization.

## 4. Data model — schema details beyond the PRD

Everything in PRD §4 is kept, with these additions:

**All ledger tables get `deleted_at DATETIME(3) NULL`** (`entries`, `exits`,
`cash_flows`). PRD names soft delete for cash flows and exits and mentions it
for entries; making it uniform keeps every read query honest
(`WHERE deleted_at IS NULL`) and every audit `DELETE` reversible.

**`trackers`**
- Add `ended_at DATETIME(3) NULL` (framework-owned): backtest range end, or
  live run stop. **The PRD has no end time for backtest trackers** — it says
  "over their historical date range" but the table only has `started_at`.
  Either add the column or read `meta.backtest.end`; a column is cleaner and
  the valuation job needs it.
- Add `valuation_dirty_from DATE NULL` (see §6.4).

**`entries`**
- Indexes: `(tracker_id, symbol, status)`, `(tracker_id, order_ref)`,
  `(tracker_id, entry_time)`, unique `(tracker_id, external_id)`.
- `status` is derived (`OPEN`/`PARTIALLY_CLOSED`/`CLOSED`) and persisted for
  filtering; every remaining-quantity write updates it in the same statement.

**`exits`**
- Add `source ENUM('live','backtest','manual')` — the PRD gives `source` to
  entries only, but a manual correction added from the UI needs its
  provenance after the fact.
- Unique `(tracker_id, external_id, entry_id)`; index `(tracker_id, entry_id)`,
  `(tracker_id, exit_time)`.
- `commission` is the **allocated share** of the fill's commission (see §5.3).

**`entry_sl_tp_history`**
- Add `id` PK, index `(entry_id, changed_at)`.

**`cash_flows`**
- `external` is derived in code (`type IN (DEPOSIT, WITHDRAWAL)`), not stored.
- Unique `(tracker_id, external_id)`; index `(tracker_id, occurred_at)`.

**`audit_log`**
- `before`/`after` JSON NULL; index `(tracker_id, at)`, `(entity_type, entity_id, at)`.
- Written in the **same transaction** as the mutation it records.

**`tracker_daily`**
- Add `flags JSON NULL` — e.g. `["MISSING_MARK:AAPL"]` when a symbol carried
  forward (PRD §6.2 asks for the row to be flagged).
- PK `(tracker_id, trade_date)`.

**New tables**

| Table | Purpose |
|---|---|
| `market_days(trade_date PK, status, is_trading_day, session_close_utc DATETIME(3), fetched_at)` | Cache of `GetMarketCalendar` answers; the SDK only answers one date at a time |
| `idempotency_keys(key PK, method, path, request_hash CHAR(64), status_code, response_body JSON, created_at)` | `Idempotency-Key` replay store (PRD §5) |

**Idempotency with soft-deleted records.** The DB unique constraints are
plain (they include soft-deleted rows deliberately). On a `POST` whose
`external_id` resolves to a *soft-deleted* row, respond `409` with
`{"error":"external_id belongs to a deleted record"}` rather than silently
returning the deleted record — a deleted fill should not be able to silently
resurrect on a framework retry, and the user should see the conflict.

## 5. Core domain (`backend/app/core/ledger.go`, orchestrated by `services/ledger_service.go`)

### 5.1 Validation

- `quantity > 0`, `price > 0`, `commission >= 0`; timestamps required,
  parse RFC 3339, reject zero/absurd-future.
- `symbol` trimmed + uppercased; `side` ∈ `LONG|SHORT`.
- Mis-oriented SL/TP (LONG: not `SL < entry < TP`; SHORT inverted) is accepted
  and flagged in the response (`warnings: ["SL_ABOVE_ENTRY"]`) and UI — never
  rejected (PRD §4).
- SL/TP can be set without the other; both nullable. Missing SL/TP is accepted
  for any entry (never rejected) and flagged in the response warnings/UI.
- `cash_flows`: `DEPOSIT` amount must be positive (negative rejected `400`);
  `WITHDRAWAL` accepts either sign and is normalized to negative; `ADJUSTMENT`
  may be signed.

### 5.2 Entry creation

1. Begin tx. Lock tracker row: `SELECT ... FROM trackers WHERE id=? FOR UPDATE`
   — this serializes all ledger writes per tracker.
2. If `external_id` given and an active entry exists → return it with `200`
   (idempotent replay; compare request fingerprint, `409` on mismatch).
3. Insert entry (`status = OPEN`, `remaining_quantity = quantity`,
   `current_sl/tp = initial = input`). Audit `CREATE`.
4. Mark dirty: `valuation_dirty_from = LEAST(COALESCE(valuation_dirty_from, d), d)`
   where `d` is the entry's effective trade date (§6.1).
5. Commit; run recompute (§6.4); return `201` with `planned_rr`.

### 5.3 Exit creation — matching, allocation, fees, reason

1. Begin tx; lock tracker row.
2. If `external_id` and active exit rows exist for this tracker → return those
   allocations `200` (a single fill spanning lots is one `external_id` group).
3. Resolve candidate entries (active, `remaining_quantity > 0`), **first
   non-empty rule wins**:
   1. `entry_id` → that entry, must belong to tracker;
   2. `order_ref` → entries with that ref, ordered `(entry_time, created_at, id)` ASC;
   3. `symbol` → entries with that symbol, ordered the same way (FIFO).
4. `available = Σ remaining`. If `quantity > available` → `422` with
   `{"error":"over-closing","available_quantity":"…","entries":[…]}` and roll
   back — no partial allocation.
5. Greedy FIFO allocation across candidates.
6. **Commission allocation:** the POST carries the fill's total commission.
   `allocated_exit_commission_i = round(commission × qty_i / total_qty, 6)`;
   the last allocation absorbs the rounding remainder so the sum is exact.
   (The PRD formula `− exit.commission` reads as if each row had the full
   fill fee; it must be the allocated share or a spanning fill double-counts
   the fee.) Entry-side fees are allocated pro-rata by quantity across an
   entry's exit allocations (`entry.commission × q / Q`); the last active exit
   allocation of that entry absorbs the rounding remainder so allocations sum
   exactly to `entry.commission`.
7. Per allocation compute (§6.4 of PRD):
   `realized_pnl`, `realized_r` (null when `initial_sl` is null or
   `|entry−initial_sl| = 0`), and `reason`/`reason_source`:
   - explicit `reason` from caller → `reason_source = EXPLICIT` (or `BROKER`
     when a future broker path sends it);
   - otherwise infer from the levels **in effect for this matched entry at the
     exit's `executed_at`** (per entry, because a spanning fill can match
     entries with different levels): latest `entry_sl_tp_history` row with
     `changed_at <= executed_at` per field, else `initial_sl`/`initial_tp`:
     - LONG: `price <= sl_at_exit` → `SL`; `price >= tp_at_exit` → `TP`;
     - SHORT: `price >= sl_at_exit` → `SL`; `price <= tp_at_exit` → `TP`;
     - SL is tested first so a mis-oriented pair resolves conservatively;
     - otherwise `UNKNOWN`. `reason_source = INFERRED`.
     Inferred reasons are fixed at write time; later edits to current or
     initial SL/TP do not re-infer them (only an explicit reason correction
     changes the stored reason).
8. Insert one `exits` row per allocation; update each entry's
   `remaining_quantity` and derived `status`; audit `CREATE` per row.
9. Dirty from `min(effective date of each allocation)` (normally one date).
10. Commit; recompute; return allocations with per-row PnL/R.

### 5.4 Exit edit / delete

- `PATCH /exits/{id}`: any of price, quantity, commission, executed_at,
  reason, notes. New quantity must keep
  `Σ active exits of entry ≤ entry.quantity`. If `reason` is supplied →
  `reason_source = MANUAL`; otherwise the stored reason is unchanged (no
  automatic re-inference on price/time edits). Recompute
  `realized_pnl/realized_r`, entry status, dirty from
  `min(old effective date, new effective date)`.
- `DELETE /exits/{id}`: soft delete; restore `remaining_quantity`; re-derive
  status; audit `DELETE`; dirty from the exit's effective date.

### 5.5 Entry edit / delete

- `PATCH /entries/{id}`:
  - `stop_loss` / `take_profit` write `current_sl` / `current_tp` and append
    `entry_sl_tp_history` (`source = user`) **only when the value actually
    changes** — this makes framework retries idempotent for PATCH too.
  - `initial_sl` / `initial_tp` correction (decided): user may correct a
    mistyped initial level. Writes `initial_*`, appends history
    (`source = user`), and — if the matching `current_*` still equals the old
    initial value (never moved since entry) — moves `current_*` to the new
    value too and appends its history row; if `current_*` was moved, it is
    left alone. Recalculates `realized_r` (not PnL) on active exits,
    recomputes daily rows. Existing `INFERRED` exit reasons are not rewritten.
    The framework never sends `initial_*`. Audited.
  - Economic corrections allowed: `price`, `quantity` (must be
    `>= Σ active exit quantities`), `commission`, `executed_at`, `symbol`,
    `side`, `notes`, `tags`. Any economic change recalculates all active exit
    rows of the entry (`realized_pnl`, `realized_r`; existing `INFERRED`
    reasons are left unchanged) and sets dirty from
    `min(old, new effective date)`.
  - `notes`/`tags` only → no recompute.
- `DELETE /entries/{id}`: allowed only with no active exits; soft delete;
  audit; dirty from entry effective date. SL/TP history rows are kept.

### 5.6 Audit

Every mutating handler builds `before`/`after` snapshots (the API DTO of the
row) and writes `audit_log` inside the same tx. `actor` comes from an
`X-Actor` request header (`api|ui|framework`, default `api`); the framework
client sets `X-Actor: framework` and the web app sets `X-Actor: ui`. Without
the header the server cannot tell a curl request from the UI.

## 6. Valuation, TWR, and recomputation

### 6.1 Effective trade date (the one date rule)

Every ledger event (entry fill, exit fill, cash flow) is assigned an
**effective trade date**:

```text
local = ts.In(America/New_York)
d     = local calendar date
if d is a trading day and ts <= session_close_utc(d):  effective = d
else:                                                   effective = next trading day after d
```

This is exactly the PRD's `CF_t over (prev_close, close_t]` rule and extends
it to trades uniformly: weekend/holiday/after-hours events land on the next
session; an early close is honoured via `session_close_utc`.

Not-yet-assigned dates (e.g. today before the close) are not yet valuated;
the last completed session is the live horizon.

### 6.2 Trading calendar

`market_days` caches `GetMarketCalendar` per date (the SDK is single-date).
Lookups: check cache → fetch missing dates from mds → upsert. First
backfill of a multi-year backtest is a few hundred small HTTP calls, cached
forever after. If mds is down for an uncached date the recompute fails and
the dirty marker stays set.

### 6.3 Daily row computation (pure `app/core/valuation.go`)

Inputs: tracker, ordered trade dates `[first, last]`, entries (with effective
date, side, qty, price, commission, symbol), exit allocations (effective
date, qty, price, commission), cash flows (effective date, signed amount,
external flag), marks `mark(symbol, date) → (close, carried bool)`.

The PRD §6.1 formulas are implemented as incremental scans over the sorted
dates:

```text
cash(t)          = Σ_flows≤t amount
                   + Σ_exits≤t   (d · price·qty − comm)
                   + Σ_entries≤t (−d · price·qty − comm)
                   where d = +1 LONG, −1 SHORT
positions(t)     = Σ_lots (d · remaining(t) · mark(symbol, t))
equity(t)        = cash(t) + positions(t)
external_flow(t) = Σ external flows with effective date == t
r_t              = (V_t − CF_t) / V_{t-1} − 1   if V_{t-1} > 0
                 = 0                             if V_{t-1} <= 0
```

**Correction to PRD §6.1:** both `positions(t)` and trade cash flows must be
**signed by direction**. The PRD writes `remaining_quantity × mark` for
positions and subtracts entry notional / adds exit notional regardless of
side; for a SHORT that adds the liability instead of subtracting it and
debiting the purchase cost instead of crediting short-sale proceeds. With the
signed form (entry `−d·price·qty − comm`, exit `+d·price·qty − comm`),
short entry equity is `0` (not `−2·price·qty`) and
`equity = cash + positions` equals `realized + unrealized` for both sides.

Marks: from `daily_closes`; a missing bar carries forward the latest prior
close and adds `MISSING_MARK:<SYMBOL>` to `flags`. If no prior close exists
(position entered before first available bar), mark at cost and flag
`NO_MARK:<SYMBOL>`.

First valuation date = earliest effective date among `started_at` and all
ledger events/flows. Last valuation date = live: latest completed session;
backtest: `min(ended_at, last event date)` (or `ended_at` if set). Rows are
written for every trading date in between, including flat/no-activity days.

### 6.4 Recompute flow (crash-safe, synchronous)

- Any ledger/cash-flow mutation sets `trackers.valuation_dirty_from` in the
  same transaction (`LEAST(existing, earliest affected date)`).
- After commit, the service calls `valuation.Recompute(trackerID)`:
  - first ensure the required calendar days (`market_days`) and marks
    (`daily_closes`) are fetched/cached **before** taking the tracker row
    lock, so a slow or unavailable mds never holds the per-tracker write lock;
  - then lock the tracker row, read `dirty_from`, rebuild `tracker_daily` rows
    from `dirty_from` to the current horizon, delete any rows beyond the new
    horizon, clear `dirty_from`, commit.
  - On success, clear `dirty_from` in the same tx; on failure the marker
    remains and the background worker retries (backoff, 15 min cap).
- Startup: rerun recompute for every tracker with non-null `dirty_from` and
  for every tracker whose last `tracker_daily` date is behind the expected
  horizon (backfill).
- The API response is returned after a successful recompute, so the UI never
  reads a stale series after an edit. If mds is unavailable, the write still
  succeeds and the tracker detail shows the stale-data indicator
  (`last_valued_date` vs expected last session).

**Performance:** rebuilding one tracker's full history is O(days + events);
a 10-year backtest is ~2,500 rows and a few thousand events — single-digit
milliseconds in memory, one batched upsert. No incremental cleverness
needed; always rebuild from `dirty_from`.

### 6.5 Market data (`app/clients/marketdata.go`)

```go
type PriceSource interface {
    DailyBars(ctx context.Context, symbols []string, from, to time.Time) (map[string][]Bar, map[string]error, error)
    Session(ctx context.Context, date time.Time) (Session, error)
}
```

- `mdsSource` wraps `github.com/marcuspeh/market-data-service/sdk/go`
  (`GetBarsBatch`, `GetMarketCalendar`). Symbols chunked (e.g. 100/batch);
  per-symbol batch errors surface as `MISSING_MARK` + log, not a failed
  recompute (except calendar failures).
- `daily_closes` cache: a bar for a date ≤ the last completed session is
  final; only missing date ranges are fetched, then upserted.
- Live horizon uses the completed session only — today's forming bar
  (`source: longbridge`) is never used as a valuation mark.
- `Bar.Timestamp` is NY-midnight epoch ms → trade date is
  `time.UnixMilli(ts).In(NY).Format("2006-01-02")`.
- `BarsResponse.Truncated` (symbol-era boundary) is logged; v1 does not
  handle it specially (tickers held across a symbol reuse are out of scope).

### 6.6 Daily job

- In-process ticker in `America/New_York` at `VALUATION_TIME` (default
  `16:30`, after regular and early closes). Each run: for every non-archived
  tracker, ensure calendar/marks and recompute from the first missing date.
- Backtest trackers are valued on first recompute and whenever their data
  changes — not by the daily job (unless dirty).
- On failure: log, leave dirty, retry next tick; a dedicated retry tick
  (every 15 min) also drains any dirty tracker.

## 7. Analytics (`app/core/analytics.go`, exposed by `services/analytics_service.go`)

All pure functions over `[]DailyRow`, `[]ClosedTrade`, `[]OpenLot`.

### 7.1 Performance metrics

From the `tracker_daily` range `[from, to]` (default: full history):

- starting value = equity at first row; ending value = equity at last row;
  net deposits = Σ external flows in range.
- **total return** = chained `Π(1 + r_t) − 1` over the range's daily returns
  (the range's first day return is excluded from chaining when `from` cuts
  mid-history, since it is relative to the day before `from`; document this
  in the API `range_return_basis`).
- CAGR = `(1 + TWR)^(252/N) − 1`, N = number of days with a computed return;
  edge cases like `tearsheet/metrics.go`: lost-everything → −1, started at 0
  or N = 0 → null.
- volatility = sample stdev of `r_t` × √252; Sharpe = mean×252 / vol (rf=0);
  Sortino = mean×252 / (downside deviation × √252), downside deviation against
  the mean — **same formulas as `trading_algo_framework/tearsheet/metrics.go`**
  so the numbers match the tearsheet where the inputs match.
- max drawdown on the **cumulative TWR index** (not raw equity, so flows
  don't create phantom drawdowns), with peak/trough dates; monthly returns
  from the chained TWR index grouped by NY calendar month.
- exposure: **tearsheet parity** = share of trading days with ≥1 open lot,
  plus `avg_fraction_invested = mean(positions_value / equity)`. (PRD §7's
  "avg open lots / value" is ambiguous — see open decision 6.)

### 7.2 Trade statistics

Closed trades = entries with `remaining_quantity = 0`, aggregated over their
exit allocations. Date filter applies to the **close date** (last exit
time); trades still open appear only in open-position views.

Per PRD §7: counts/wins/losses/scratches (win: net PnL > 0; loss: < 0;
scratch: = 0), win rate = wins / all closed trades, gross profit/loss, net
realized PnL, profit factor = gross profit / gross loss (null when no
losses), average win/loss, payoff ratio = avg win / |avg loss|, expectancy
= net PnL / trades (currency) and = mean realized R over trades with non-null
R, average realized R, average planned R:R, R buckets
`(-∞,-2), [-2,-1), [-1,0), [0,1), [1,2), [2,3), [3,∞)`, max consecutive
wins/losses (ordered by close time; scratches break streaks), average holding
duration (`last_exit − entry_time`), long/short breakdown (count, win rate,
net PnL), exit-reason breakdown (count and net PnL per reason).

### 7.3 Open positions

Per open/partially-closed lot with latest mark from `daily_closes`:
remaining qty, entry price/time, initial/current SL/TP, mark and as-of,
distance to SL/TP in price and %, unrealized PnL
`d·(mark−entry)·remaining`, unrealized R, planned R:R, current R:R
`|current_tp − mark| / |mark − current_sl|` (null if no current levels),
plus `warnings` for mis-oriented levels.

### 7.4 Aggregate overview

For `mode=live`, non-archived trackers: take `tracker_daily` rows on the
union of dates; for each date sum `cash`, `positions_value`, `equity`,
`external_flow` across trackers (a tracker absent on a date contributes 0),
then run the same daily-return/TWR formula on the summed columns. Combined
stats pool all closed trades; open lots sum; per-tracker summary rows reuse
the same per-tracker computation. Cash balances per tracker included.

## 8. API design (`app/api/routes.go`)

Endpoints exactly as PRD §5. Implementation conventions:

- Handlers: decode → validate → call service → encode. Service layer owns
  transactions, domain calls, audit, dirty marking, recompute.
- Error envelope: `{"error":"machine_code","message":"…", "details":{…}}`.
  `400` malformed/validation, `404` unknown id, `409` idempotency fingerprint
  mismatch or `external_id` owned by a deleted row, `422` over-closing
  (with `available_quantity`) and business-rule violations.
- `Idempotency-Key` middleware: hash method+path+body; if key exists →
  same hash returns stored status/body, different hash → `409`. Applies to all
  `POST`/`PUT`. Separate from `external_id` dedupe, which is the framework's
  primary mechanism; both are supported.
- `POST` returns `201` on create, `200` on idempotent replay.
- Tracker list summaries read `tracker_daily` last row + open lot count +
  realized PnL aggregate — one query per tracker or a lateral join; fine at
  single-user scale.
- `GET /trackers/{id}/equity`: returns rows plus derived
  `cumulative_twr` and `drawdown` computed on read from the range start.
- `GET /overview` implements §7.4.
- `X-Actor` header recorded in audit; default `api`.
- No pagination v1 (volumes are tiny); list filters only as listed in PRD.
- Readiness: `/readyz` pings MySQL; migrations run before the listener opens,
  so ready implies schema is current. mds reachability is not a readiness
  condition.

## 9. Framework integration (`trading_algo_framework`)

This section describes changes in the framework repo — the current code has
three concrete gaps against PRD §8.

### 9.1 Gap 1 — fills don't carry identity

Today `order.Fill` has `{Symbol, Side, Quantity, Price, Time, Commission}` and
`fills.Registry.forward` (`fills/fills.go`) drops `Fill.ExecID` and
`Fill.OrderRef`; `broker/mock.bookFill` (`broker/mock/mock.go`) also emits no
ids.

Changes (all additive, zero-value compatible):

- `order.Fill`: add `OrderRef string` and `ExternalID string`.
- `fills.Registry.forward`: set `OrderRef: f.OrderRef`, `ExternalID: f.ExecID`.
  For `RefMatch` (bracket exit legs) `OrderRef` is already the fill's ref.
- `broker/mock.bookFill`: set `OrderRef = o.order.ID` (fallback: synthetic id
  from the order id) and `ExternalID = fmt.Sprintf("bt:%s:%d", ref, m.fillSeq)`
  where `fillSeq` is a per-mock sequence. Deterministic, so replaying a
  backtest against the same tracker key is safe.

### 9.2 Gap 2 — no order intents exposure

The framework adapter (over `sdk/go`) needs
`order_ref → {symbol, side, qty, SL, TP, bracket}` at submission time.

- Add optional `order.OrderSink interface { OnOrder(o order.Order) }` to the
  `order` package.
- `execution.Broker` gets `WithOrderSink(sink)` and calls `OnOrder(o)` in
  `Submit` **before** the broker call (a fill can race the acknowledgement; a
  stale intent is harmless). Because both live and backtest use
  `execution.Broker`, one hook covers both modes.
- The framework adapter keeps the intent map keyed by `OrderRef` and evicts
  entries after the first fill/exit beyond a TTL.

### 9.3 Gap 3 — entry vs exit classification for plain orders

Bracket fills are unambiguous (`PermIDMatch` on a bracket intent = entry,
`RefMatch` = exit leg). Plain market/limit orders placed by a strategy can be
either entries or exits, and `order.Fill` has no role field.

Proposed rule in the framework adapter (no strategy API change required):

- maintain per-symbol open quantity for the run, seeded from the tracker's
  open lots (`GET /trackers/{id}/entries?status=OPEN,PARTIALLY_CLOSED`) at
  startup;
- bracket entry intent fill → entry (`LONG` if BUY, `SHORT` if SELL);
- `OrderRef` ref-match (bracket child leg) → exit, reason omitted;
- plain fill: opposite side of the symbol's open position (or reducing it) →
  exit (`reason: MANUAL`); otherwise → entry (no initial SL/TP). If the
  opposite-side quantity exceeds the tracked open quantity (close-and-reverse),
  split the fill into an exit for the open quantity (`reason: MANUAL`) plus an
  entry for the remainder. Assumes one net position per symbol (no
  simultaneous long and short lots).

If that proves ambiguous in practice, the fallback is an explicit
`Role` field on `order.Order` that strategies set (`Entry`/`Exit`) — rejected
for v1 because it changes the strategy-facing API.

### 9.4 Client SDK (`sdk/go/` in this repo) and framework adapter

The client lives in `trade_recorder/sdk/go` as its own module
(`github.com/marcuspeh/trade_recorder/sdk/go`) — same pattern as
`config_store/sdk/go`. It is a plain HTTP client over its own types and
imports **nothing** from the framework, so there is no module cycle:
framework → sdk, never sdk → framework.

**SDK contents (`sdk/go/client.go`)**

- `Client` with `BaseURL` (env `TRACKER_URL`, empty = disabled/no-op),
  `Key` (`TRACKER_KEY`), timeout (`TRACKER_TIMEOUT`, default 5s),
  `Actor: framework`.
- Methods mirroring the API: `UpsertTracker`, `CreateEntry`, `CreateExit`,
  `UpdateLevels(entryID, sl, tp)`, `ListOpenEntries`.
- Delivery: in-memory channel (e.g. 1024) + single worker goroutine; public
  methods enqueue and return without blocking the caller; retries with
  exponential backoff (1s→60s, cap ~10 attempts then log-and-drop, never
  propagate); entry/exit carry `external_id` from the fill (idempotent),
  `UpsertTracker` is naturally idempotent, `UpdateLevels` is idempotent
  because the server only appends history on change.
- API responses from `CreateEntry` are captured so the adapter can remember
  `order_ref → entry_id` for later `UpdateLevels`.
- On full buffer: log error with the `external_id` and drop (documented
  trade-off; the tracker is a journal, not the system of record).

**Framework-side adapter (small, in `trading_algo_framework`)**

- Config from env is read by the adapter (`TRACKER_URL`, `TRACKER_KEY`) and
  wired with an explicit `app.WithTracker(...)` option — keeps `app.NewApp`
  pure and testable like the other `With*` options. Empty `TRACKER_URL` =
  option is a no-op.
- Implements `order.FillSink` + `order.OrderSink` by translating
  `order.Fill`/`order.Order` into SDK calls; holds the intent map
  (`order_ref → {symbol, side, qty, SL, TP, bracket}`) and the
  `order_ref → entry_id` map.
- Uses the §9.3 classification rule, seeded from
  `sdk.ListOpenEntries(trackerID)` at startup.
- Sends `PUT /api/v1/trackers/{key}` on run start (mode, name, strategy, run,
  broker account, started_at, ended_at, meta containing backtest range and
  config snapshot).
- Fan-out: the framework currently has one fill sink per path (tearsheet
  observer, fills registry sink). Add `order.MultiSink` (panic-safe fan-out)
  and wire the tracker adapter alongside existing sinks in `app.go` (live
  `Fills` registry and backtest mock).
- SL/TP changes: `UpdateLevels` is exposed through the adapter and SDK.
  **The framework has no modify-bracket-leg capability today**
  (`Executor.Update` changes a resting limit price only), so there is no
  existing call site to hook; the method is ready for when strategies can
  move stops/targets (flagged in §14).

## 10. Frontend (`frontend/`)

Mirrors `config_store/frontend` conventions: Vite + React 18 + TypeScript,
`react-router-dom` v6, `@tanstack/react-query` v5, `axios`, Tailwind v3
(`tailwind.config.ts` / `postcss.config.js`), `clsx` + `tailwind-merge`,
`lucide-react`, `sonner`; add `recharts` for the equity and drawdown charts and
`date-fns-tz` for NY display.

- **Layout:** `src/{api,components,components/ui,hooks,lib,pages,styles,utils}`
  as in `config_store/frontend`.
- **Routes:** `/` overview; `/trackers/:id` detail with tabs
  (`positions`, `trades`, `ledger`, `audit`) so phone navigation stays
  shallow. Trade detail is a slide-over; forms are modal/sheet (`components/ui/Modal`,
  `Button`, `Input`).
- **Data layer:** typed axios client (`src/api/client.ts` reading
  `VITE_API_URL`, default `/api`) + `src/api/types.ts` mirroring the Go DTOs;
  one module per resource (`trackers.ts`, `entries.ts`, `exits.ts`,
  `cashFlows.ts`, `analytics.ts`); `hooks/queries.ts`, `mutations.ts`,
  `queryKeys.ts` per `config_store`.
- **Display rules:** all timestamps are UTC on the wire; a single `formatNY`
  helper in `lib/` renders `America/New_York` with an explicit `ET` label, and
  date-only values (`trade_date`) are shown as-is (they are already NY dates).
  Money formatted with `Intl.NumberFormat('en-US', {style:'currency', currency:'USD'})`.
- **Tables on mobile:** responsive table → stacked cards under 640px using a
  shared `<ResponsiveTable>` component; touch targets ≥ 40px.
- **Charts:** equity curve (TWR-indexed line with deposit/withdrawal markers
  from `external_flow`), drawdown area, monthly returns grid. Empty/error/
  stale states: a stale-data banner when `last_valued_date` is behind the
  expected session or `recompute_pending` is true.
- **Forms:** manual entry, partial/full exit (lot picker or FIFO), SL/TP
  update, cash-flow CRUD, exit-reason correction, edits, delete with
  confirmation. Client-side validation duplicates server rules; server
  validation errors (incl. 422 over-close with available qty) are surfaced
  inline. Each form submission sends a generated `Idempotency-Key` ULID.
- **Build:** `frontend/Dockerfile` — `node:20-alpine` build stage → `nginx:1.27-alpine`,
  `nginx.conf` template with `BACKEND_UPSTREAM` envsubst (default
  `http://trade_tracker:8000/`), SPA fallback, `/api/` proxy, hashed-asset
  caching — exactly the `config_store/frontend` pattern. `frontend/docker-compose.yml`
  publishes port 80 (host port / Tailscale bind configurable) and sets
  `BACKEND_UPSTREAM`.

## 11. Deployment & operations

Mirrors `config_store`: each service has its own Dockerfile and
`docker-compose.yml`; a root `Makefile` wraps the common commands.

- **`backend/Dockerfile`:** multi-stage `golang:1.24` build →
  `gcr.io/distroless/static` (or `alpine`), non-root, binary + embedded
  migrations, healthcheck against `/healthz`. Unlike `config_store`'s Python
  bind-mount, Go compiles into the image — rebuild to pick up edits.
- **`backend/docker-compose.yml`:** one service (`trade_tracker`), env from
  `backend/.env`, published port 8000, networks: `spending-tracker-net` (where
  the shared MySQL lives — same as `config_store`), `logging-net` (optional
  logging SDK), plus `trade-tracker-net` for the frontend to reach it.
- **`frontend/docker-compose.yml`:** one service (`trade_tracker_frontend`),
  published on the Tailscale bind address, `BACKEND_UPSTREAM` default
  `http://trade_tracker:8000/`, network `trade-tracker-net`.
- **Networking runbook:** `docker network create trade-tracker-net`; MySQL is
  already on `spending-tracker-net`, so the backend joins that network rather
  than changing `mysql_docker` (alternative: add `trade-tracker-net` to
  `mysql_docker/docker-compose.yml`; either works — joining the existing
  network matches `config_store`). Create schema `trade_tracker` and a
  dedicated user on the existing MySQL instance (migrations do not create
  databases).
- **Tailscale:** bind the published frontend port to the host's Tailscale IP
  or bind `127.0.0.1` and use `tailscale serve`; no auth in the app either way.
- **Backend env (`backend/.env.example`):** `TRADE_TRACKER_PORT` (8000, like
  `CONFIG_STORE_PORT`), `MYSQL_HOST/PORT/USER/PASSWORD/DATABASE` (matching
  `config_store`'s discrete vars; DSN assembled in `app/config/settings.go`),
  `MARKETDATA_URL`, `VALUATION_TIME` (default `16:30`), `RETRY_INTERVAL`
  (default `15m`), `LOG_*` (`LOG_KAFKA_BROKERS`, `LOG_TOPIC`, `LOG_PROJECT=trade-tracker`,
  `LOG_LEVEL`, `LOG_DISABLED=1` for local dev) — same keys as `config_store`.
- **Config for the framework:** `TRACKER_URL`, `TRACKER_KEY`,
  `TRACKER_TIMEOUT` read by the framework adapter.
- **Scheduler:** in-process time.Ticker against `America/New_York`; no cron
  dependency. Graceful shutdown: stop ticker, drain in-flight HTTP requests
  (10s), close DB.
- **Observability:** slog (request-id, route, status, latency; valuation job
  start/end/rows/failed symbols; recompute dirty ranges); optional logging SDK
  ship; `/healthz` and `/readyz` (DB ping) as in the PRD;
  stale-data indicator in `GET /trackers/{id}` and the UI.
- **Root `Makefile`:** `dev-backend`, `dev-frontend`, `build`, `test`, `lint`,
  `clean` — same targets as `config_store/Makefile`, with `go test ./...` /
  `go vet ./...` / `gofmt` and `npm run build` in place of uv/ruff.

## 12. Testing strategy

| Layer | Approach |
|---|---|
| `app/core` ledger (co-located `ledger_test.go`) | Table-driven unit tests: matching precedence, FIFO spanning lots, partial exits, over-close 422, commission allocation exactness (shares sum to fill fee), PnL/R formulas LONG+SHORT, reason inference matrix incl. mis-oriented SL/TP, idempotent replays |
| `app/core` valuation (`valuation_test.go`) | Pure tests with fake calendar/marks: weekend/after-hours effective dates, deposit mid-run leaves TWR unchanged (invariant), withdrawal unchanged, dividend raises return, fees reduce return, carry-forward flags, first-day V=0 rule, backtest range end |
| `app/core` analytics (`analytics_test.go`) | Hand-computed fixtures + parity vectors from `tearsheet/metrics_test.go`; edge cases (no trades, all wins, no losses → PF null, drawdown peak/trough, monthly chaining, aggregate summing) |
| `app/database` + `backend/tests/` | Integration tests against MySQL (`testcontainers-go` or a compose `mysql-test` service): migrations up, full acceptance-criteria scenarios over HTTP, concurrent exit POSTs serialize (FOR UPDATE), dirty-marker crash recovery |
| `app/clients/marketdata_test.go` | `httptest` server mimicking the mds wire shapes; missing/failed symbols; cache fill logic |
| Framework + `sdk/go` | Extend `fills`/`mock` tests for new `Fill` fields; `sdk/go` tests with `httptest`: retry/backoff, dedupe by external_id, non-blocking under full buffer; framework adapter tests: classification rules, intent map |
| `frontend/` | Vitest + Testing Library for formatters, API hooks, form validation; manual pass for the phone layout over Tailscale |

Acceptance criteria from PRD §12 map one-to-one onto API integration tests in
milestone 2/3.

## 13. Milestones → concrete work

Detailed, dependency-ordered task list with IDs and "done when" in §15.

1. **Core ledger:** repo scaffold per §2 (`backend/`, `frontend/`, `sdk/`,
   `Makefile`), backend module, migrations 001–006, `app/core/{models,money,ledger}`,
   `app/database` repositories, `app/api` handlers for trackers/entries/exits/
   cash-flows/audit/idempotency, recompute dirty marker (recompute can be a
   no-op stub if valuation is milestone 2 — better to land the marker now).
   Verify: API integration tests for PRD §12 items 1–3, 5.
2. **Valuation & analytics:** `app/clients/marketdata.go` + cache +
   `market_days`, `app/core/{valuation,analytics}`, `services/valuation_scheduler.go`
   with backfill, `/positions`, `/trades`, `/equity`, `/stats`, `/overview`,
   recompute on edits. Verify: PRD §12 items 4, 6, 7, 8.
3. **Framework integration:** `sdk/go` client + delivery worker, framework
   changes (`order.Fill` fields, `OrderSink`, mock ids, `app.WithTracker` +
   fan-out adapter), both test suites. Verify: live-webhook simulation +
   backtest run against a test tracker produce the same shapes and dedupe on
   replay.
4. **Frontend:** scaffold mirroring `config_store/frontend`, API client, all
   routes/tabs, forms, charts, mobile layout. Verify: PRD §12 item 9 + full
   walkthrough against a seeded tracker.
5. **Deployment:** `backend/` + `frontend/` Dockerfiles and compose files,
   nginx proxy, env samples, README/runbook (networks, schema creation,
   Tailscale bind), `Makefile`. Verify: fresh `docker compose up` on the host
   reachable from a phone over Tailscale.

## 14. Decisions & corrections to the PRD

**Decided (2026-12-17):**

- **Market-data basis — use raw closes; prerequisite in `market-data-service`.**
  `market-data-service` currently back-adjusts every close for splits *and*
  cash dividends on read (`app/services/adjustments.py`), which double-counts
  manual dividends and breaks historical marks across splits. Decision: add a
  raw/unadjusted query option (`?adjusted=false` on `GET /market-data/{ticker}`
  and `POST /market-data/batch`, plus the Go SDK — raw parquet already exists)
  and have trade-tracker request raw closes. **This must be done before
  development of trade-tracker starts, as a separate task in the
  `market-data-service` repo — do not implement it in this repo.** Milestone 2
  depends on it.
- **PRD §6.1 formulas omit short sign.** Both positions
  (`positions(t) = Σ d · remaining × mark`) and trade cash flows (entry
  `−d·price·qty − comm`, exit `+d·price·qty − comm`) are signed by direction
  (§6.3 above). Corrected in the PRD.
- **Backtest end date** — `trackers.ended_at` added (framework-owned, sent by
  `PUT /trackers/{key}`; backtest range end, live run stop if known).
  Reflected in the PRD.
- **Exit commission across a multi-lot fill** — allocated pro-rata by quantity
  (last row absorbs rounding remainder) so allocated fees sum to the fill's
  fee. Reflected in the PRD.
- **Exposure** — return both: tearsheet-parity share of days with an open lot,
  plus average fraction invested (`positions_value / equity`). Reflected in
  the PRD.
- **Plain fill entry-vs-exit classification** — framework-adapter heuristic
  (opposite side of tracked open position = exit with `reason: MANUAL`;
  otherwise entry). A flip larger than the open position is split into
  exit(open qty, `MANUAL`) + entry(remainder); one net position per symbol is
  assumed. No `Role` field on `order.Order`.
- **SL/TP auto-push** — v1 gap accepted: the PATCH endpoint and SDK
  `UpdateLevels` exist, but the framework pushes changes automatically only
  once the broker interface gains modify-bracket support. UI manual SL/TP
  edits cover v1.
- **Initial SL/TP correction** — user correction allowed on
  `PATCH /entries/{id}` (audited, history `source=user`; also updates the
  matching current level if it was never moved; recalculates realized R).
  Existing INFERRED exit reasons are not rewritten. Framework still never
  changes initial levels. Reflected in the PRD.
- **Transport — HTTP API calls, not an ordered MQ.** The SDK's single-worker
  FIFO queue per tracker preserves submit order (entry → exits → SL/TP
  patches); retries head-of-line rather than reordering; server-side per-tracker
  `FOR UPDATE` + `external_id` idempotency handle duplicates/concurrency.
  Delivery is best-effort (log-and-drop after retry exhaustion), consistent
  with the tracker being a journal, not the system of record. If durable
  delivery is needed later, add a local outbox file in the framework first;
  an MQ would require a topic keyed by tracker key with one consumer per
  partition. No broker dependency in v1.
- **Actor header `X-Actor`** (`api|ui|framework`, default `api`) for audit
  provenance — added in the PRD.
- **Market-data calendar API is single-date** — cached in `market_days` per
  date. Optional future mds range endpoint (`sessions_in_range` already
  exists internally) would speed first backfill; not required for v1.
- **Idempotency without `external_id` or `Idempotency-Key`** — UI generates a
  ULID `Idempotency-Key` per form submission.

**Decided (2026-12-18):**

- **Exit-reason inference basis** — resolve the matched entry's SL/TP levels
  as of the exit's `executed_at` from `entry_sl_tp_history` (fallback to
  initial levels). Inferred reasons are fixed at write time and never
  retroactively rewritten by later level edits or exit price/time edits; only
  an explicit manual reason correction changes them.
- **Backtest tracker keys** — unique per run (include a unique run id); one
  tracker per backtest run; no reset/replace endpoint in v1.
- **Close-and-reverse plain fills** — framework adapter splits into exit for
  the open quantity (`MANUAL`) plus entry for the remainder; one net position
  per symbol assumed.
- **Entry-commission remainder** — allocated pro-rata across exit allocations
  (`q/Q`), with the last active exit allocation absorbing rounding remainder
  so allocations sum to `entry.commission`.
- **Recompute lock ordering** — fetch/cache required calendar days and daily
  closes before taking the per-tracker row lock, then lock + rebuild + clear
  dirty marker in one tx.
- **Missing initial SL/TP** — accepted and flagged for any entry, never
  rejected (PRD "required for bracket entries" wording dropped).
- **Cash-flow sign rules** — `DEPOSIT` must be positive (negative rejected
  400); `WITHDRAWAL` accepts either sign and stores negative; `ADJUSTMENT`
  may be signed.

**Operational notes (no decision needed):**

- **Stock splits** are a PRD non-goal ("manual adjustment"). Note a cash
  `ADJUSTMENT` flow cannot fix a split (it changes share count, not cash);
  the only manual workaround is editing the entry quantity/price. Acceptable
  for v1, but the runbook should say so.

## 15. Task breakdown

Ordered implementation tasks derived from §13. Each task is small enough to be
one commit/PR and has a concrete "done when". IDs are referenced for
dependencies.

### P0 — Prerequisite (separate repo: `market-data-service`, do NOT do here)

| ID | Task | Depends | Done when |
|---|---|---|---|
| P0-1 | Add raw/unadjusted close option: `?adjusted=false` (or `adjusted` param) on `GET /market-data/{ticker}` and `POST /market-data/batch`; add to Go SDK (`GetBars*` / `GetBarsBatch*` variants); tests | — | trade-tracker can fetch raw closes for a symbol/window; adjusted default behaviour unchanged |

Blocking: M2-01 onward. Do not start M2 without P0-1 merged.

### M1 — Core ledger (backend)

| ID | Task | Depends | Done when |
|---|---|---|---|
| M1-01 | Repo scaffold per §2: `backend/`, `frontend/`, `sdk/`, `docs/`, `Makefile`, `README.md`, `.gitignore`; backend `go.mod`; `app/` package dirs; `backend/.env.example` | — | `go build ./...` and `go vet ./...` pass; dirs match §2 |
| M1-02 | `app/config/settings.go`: parse `MYSQL_*`, `TRADE_TRACKER_PORT` (8000), `MARKETDATA_URL`, `VALUATION_TIME`, `RETRY_INTERVAL`, `LOG_*`; DSN assembly | M1-01 | unit tests for defaults/overrides |
| M1-03 | `app/logging_setup.go`: slog handler, request-id context, optional logging Kafka SDK when `LOG_KAFKA_BROKERS` set, `LOG_DISABLED` | M1-02 | logs structured; disabled path no-op |
| M1-04 | Migrations `001`–`00N` in `app/database/migrations/`: all §4 tables + §4 additions (`deleted_at`, `ended_at`, `source` on exits, `tracker_daily.flags`, `market_days`, `idempotency_keys`, `schema_migrations`), indexes, unique constraints | M1-01 | migration runner applies from empty DB, checksum-guarded; re-run is no-op |
| M1-05 | `app/database/session.go`: `sql.DB` open/ping, embedded migration runner on startup | M1-04 | app refuses to boot on bad DSN or changed checksum |
| M1-06 | `app/core/money.go` + `models.go`: decimal helpers, rounding rules (6dp money, 12dp returns), domain structs | M1-01 | unit tests for rounding half-up and precision |
| M1-07 | `app/core/ledger.go`: validation (incl. SL/TP orientation warnings), PnL/R formulas, pro-rata commission allocation (remainder on last row), reason inference matrix, exit matching precedence + FIFO allocation, entry status derivation, planned R:R | M1-06 | table-driven unit tests green (matching, spanning lots, over-close, LONG/SHORT, inference incl. mis-oriented levels) |
| M1-08 | `app/database/repositories/`: tracker, entry, exit, cash_flow, audit, idempotency, daily/calendar row structs + queries; tx helper with per-tracker `SELECT … FOR UPDATE` | M1-05, M1-06 | repository tests against MySQL pass |
| M1-09 | `app/services/ledger_service.go`: tracker upsert (preserve user-owned fields); entries create/get/patch/delete (incl. initial SL/TP correction rule §5.5); exits create/get/patch/delete (external_id replay, 409 on deleted, allocation, restore remaining on delete); cash flows CRUD; audit snapshots in same tx; set `valuation_dirty_from` on mutations | M1-07, M1-08 | integration tests cover each path incl. audit rows and dirty marker |
| M1-10 | `app/middleware/`: request-id, `X-Actor` (default `api`), `Idempotency-Key` store (hash match → replay; mismatch → 409) | M1-03, M1-08 | middleware tests for replay/conflict |
| M1-11 | `app/api/routes.go`: `/api/v1` routes for trackers, entries, exits, cash flows, audit, `/healthz`, `/readyz`; error envelope `{error,message,details}`; 400/404/409/422 mapping | M1-09, M1-10 | API integration tests green for PRD §12 items 1–3, 5 (valuation deferred) |
| M1-12 | `backend/tests/`: MySQL integration harness (testcontainers or compose test DB); acceptance scenarios for M1 | M1-11 | `make test` runs unit + integration |

### M2 — Valuation & analytics

| ID | Task | Depends | Done when |
|---|---|---|---|
| M2-01 | `app/clients/marketdata.go`: `PriceSource` interface; mds adapter using Go SDK **raw closes** (P0-1); symbol chunking; per-symbol errors | P0-1, M1-02 | `httptest` adapter tests incl. batch errors |
| M2-02 | Daily closes cache + `market_days`: fetch only missing ranges, upsert `daily_closes`; calendar lookup caches `market_days`; only completed sessions used | M2-01, M1-08 | cache tests: no refetch of final bars; missing date fetch |
| M2-03 | `app/core/valuation.go`: effective-trade-date rule (NY close / early close), incremental daily builder (signed positions, cash, equity, external flow, daily return), carry-forward + `flags`, horizon rules (live vs backtest `ended_at`) | M1-06, M1-07 | unit tests for TWR invariants (deposit/withdrawal neutral, dividend raises, fees reduce), weekend/after-hours dates, V=0, carry-forward flags |
| M2-04 | `app/services/valuation_service.go`: `Recompute(trackerID)` from dirty date, clear dirty in same tx, retry-on-failure leaves marker; startup backfill for dirty trackers and trackers behind horizon; stale indicator fields in tracker detail | M2-02, M2-03, M1-08 | integration tests: edit/delete recompute; crash between commit and recompute recovered on startup |
| M2-05 | `app/services/valuation_scheduler.go`: 16:30 America/New_York ticker + 15m retry drain; graceful stop | M2-04 | scheduler tests with fake clock; no tick on non-trading days |
| M2-06 | `app/core/analytics.go`: performance metrics (TWR chain, CAGR, vol, Sharpe, Sortino, drawdown, monthly, exposure both definitions), trade stats (§7.2), open positions (§7.3), aggregate overview (§7.4) | M2-03 | unit tests + parity vectors vs framework tearsheet metrics; aggregate sums to combined TWR |
| M2-07 | `app/services/analytics_service.go` + read routes: `GET /positions`, `/trades`, `/equity`, `/stats`, `/overview`, tracker list/detail summaries, `GET /trackers/{id}/entries` filters, `GET /entries/{id}` | M2-04, M2-06, M1-11 | integration tests for PRD §12 items 4, 6, 7, 8 |
| M2-08 | Wire recompute into every ledger/cash-flow mutation (synchronous after commit) and delete stale rows beyond new horizon | M2-04, M1-09 | edits immediately reflected in daily series/stats |

### M3 — Framework integration

| ID | Task | Depends | Done when |
|---|---|---|---|
| M3-01 | `sdk/go/`: `go.mod` (module `github.com/marcuspeh/trade_recorder/sdk/go`), plain types, `Client` (BaseURL/Key/timeout/Actor), methods UpsertTracker, CreateEntry, CreateExit, UpdateLevels, ListOpenEntries; async channel + worker, retry/backoff, non-blocking drop with log | M1-11, M2-07 | `httptest` tests: retry, dedupe via external_id, buffer-full non-blocking, README |
| M3-02 | Framework: `order.Fill` add `OrderRef`/`ExternalID`; `fills.Registry.forward` populates them; `broker/mock.bookFill` deterministic synthetic external_id + order ref | M3-01 | framework unit tests updated/green |
| M3-03 | Framework: `order.OrderSink`; `execution.Broker.WithOrderSink` calling `OnOrder` before submit; `order.MultiSink` fan-out | M3-02 | tests show both live executor and backtest mock invoke sink |
| M3-04 | Framework adapter package + `app.WithTracker`: implements FillSink/OrderSink over SDK; intent map; classification rule (§9.3) seeded from ListOpenEntries; `order_ref → entry_id`; meta upsert on run start; fan-out wiring in `app.go`; no-op when `TRACKER_URL` empty | M3-03 | adapter tests: bracket entry/leg/plain classification, intent eviction, meta upsert, no-op path |
| M3-05 | End-to-end parity test (framework side): live-webhook simulation and backtest run push the same entry/exit shapes to a test server; replay produces no duplicates | M3-04 | test green; live + backtest payloads identical shape |

### M4 — Frontend

| ID | Task | Depends | Done when |
|---|---|---|---|
| M4-01 | Scaffold `frontend/` mirroring `config_store/frontend`: package.json (React 18, TS, Vite, Tailwind, react-query, axios, react-router-dom, recharts, lucide-react, sonner, date-fns-tz), vite/tailwind/postcss/tsconfig, `index.html`, `src/main.tsx`, `App.tsx` router, styles | M1-01 | `npm run build` passes; dev server proxies `/api` |
| M4-02 | `src/api/` typed client + resource modules + `src/hooks/` queries/mutations/queryKeys; ULID Idempotency-Key per submission; `X-Actor: ui` | M2-07, M4-01 | hooks compile; dev fetch against backend works |
| M4-03 | `components/`: Layout/nav, ErrorBanner, Modal, Button, Input, ResponsiveTable, chart components; `lib/` formatters (`formatNY` with ET label, currency, returns) + validation | M4-01 | formatter/validation unit tests |
| M4-04 | OverviewPage: aggregate cards, equity curve with flow markers, per-tracker table + live/backtest/archived filters | M4-02, M4-03 | renders seeded data; PRD §9 overview |
| M4-05 | TrackerDetailPage: header + meta/notes/tags/archive toggle, positions tab, equity + drawdown + metrics tiles + monthly returns | M4-02, M4-03 | renders seeded tracker; stale-data banner |
| M4-06 | Trades tab: closed/open table, filters, detail drawer (entry, SL/TP history, exits, fee breakdown) | M4-05 | filters/drawer work |
| M4-07 | Cash ledger tab: running balance; add/edit/delete deposit/withdrawal/dividend/adjustment forms | M4-05 | CRUD round-trips; errors inline |
| M4-08 | Manual actions: add entry, add exit (lot picker/FIFO), update SL/TP (current + initial correction), correct exit reason, edit entry/exit, soft delete confirmation | M4-05 | all forms validate + surface 422 details |
| M4-09 | Audit tab | M4-05 | lists audit with before/after diff |
| M4-10 | `frontend/Dockerfile` + `nginx.conf` template (`BACKEND_UPSTREAM`) + `docker-compose.yml` + `.env.*` | M4-01 | container serves SPA and proxies `/api` |

### M5 — Deployment & docs

| ID | Task | Depends | Done when |
|---|---|---|---|
| M5-01 | `backend/Dockerfile` (multi-stage, non-root, healthcheck `/healthz`), `backend/docker-compose.yml` (networks `spending-tracker-net`, `logging-net`, `trade-tracker-net`), env plumbing | M1-11 | image builds; compose up connects to MySQL |
| M5-02 | `Makefile` targets (`dev-backend`, `dev-frontend`, `build`, `test`, `lint`, `clean`) + `README.md` runbook (networks, schema/user creation, env, Tailscale bind, stock-split note, prerequisite P0-1) | M5-01, M4-10 | fresh clone can follow README |
| M5-03 | Tailscale binding for frontend port; end-to-end acceptance pass against PRD §12 checklist | M5-01, M5-02 | all §12 items verified from phone over Tailscale |

**Dependency summary:** P0-1 → M2-01. M1 is sequential (M1-01 → … → M1-12) with
M1-04/05/06 parallelizable. M2-01/02 and M2-03 can run in parallel after M1
basics. M3 and M4 can start once their backend API tasks land (M3 after
M1-11/M2-07; M4 after M2-07 and M4-01 scaffold).
