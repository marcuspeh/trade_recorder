# Trade Tracker

A record-and-report service for filled trades: tracks entries (lots), exits,
cash flows, open positions, closed trades, daily equity/TWR series, performance
and trade statistics, and audit history. Fills are pushed by the trading
framework (via the Go SDK) or entered manually in the UI. It is a journal and
reporting tool — it **never places or modifies orders**.

## Architecture

```text
 framework (Go) ──▶ backend (Go, :8000) ──▶ MySQL 8 (`trade_tracker`)
 live + backtest    /api/v1/*, /healthz,   │
 via sdk/go         /readyz                └─▶ logging Kafka (optional)

 phone browser ──▶ frontend nginx ──/api proxy──▶ backend
 over Tailscale    (SPA + /api)

 backend ──▶ market-data-service :3556 (raw closes)
```

- **`backend/`** — one Go binary. HTTP API, ledger/valuation/analytics,
  in-process daily valuation scheduler, embedded migrations applied on startup.
  No message broker, no authentication.
- **`frontend/`** — Vite React + TypeScript + Tailwind static build served by
  nginx. nginx serves the SPA with history fallback and reverse-proxies `/api/`
  to the backend (`BACKEND_UPSTREAM`), so the browser uses a single origin.
- **`sdk/go/`** — standalone Go module
  (`github.com/marcuspeh/trade_recorder/sdk/go`): HTTP client + async delivery
  worker imported by the trading framework. See
  [`sdk/go/README.md`](sdk/go/README.md).
- **MySQL** — existing shared MySQL 8 instance; this service uses schema
  `trade_tracker`.

## Repository Layout

```text
trade_recorder/
├── backend/        # Go service (Dockerfile, docker-compose.yml, .env.example, tests/)
├── frontend/       # Vite React UI (Dockerfile, docker-compose.yml, nginx.conf, .env.example)
├── sdk/
│   └── go/         # Go client SDK + async delivery worker
├── docs/           # PRD and technical design
├── Makefile        # Convenience commands
└── README.md
```

See [`docs/trade-tracker-tech-design.md`](docs/trade-tracker-tech-design.md)
for the full design and [`docs/trade-tracker-prd.md`](docs/trade-tracker-prd.md)
for the product requirements.

## Prerequisites

- **Go 1.24+** (backend and SDK).
- **Node.js 20+ with npm** (frontend; this repo uses npm / `package-lock.json`,
  not pnpm).
- **Docker Engine + Compose v2** (container runbook and integration tests).
- **Existing MySQL 8** instance shared with other services (on Docker network
  `spending-tracker-net` in the container runbook). The `trade_tracker` schema
  and a dedicated user must exist — see [Database setup](#2-create-the-mysql-schema-and-user).
- Optional: **Tailscale** for phone access to the UI.
- **P0-1 prerequisite (separate repo):** `market-data-service` must expose
  raw/unadjusted closes (`?adjusted=false` on `GET /market-data/{ticker}` and
  `POST /market-data/batch`, plus the Go SDK). The backend requests raw closes
  so manual dividend cash flows are not double-counted. See tech design §14
  item 1. The backend's `/healthz` and `/readyz` do not depend on
  market-data-service, but valuation needs it.
- **Stock splits (v1):** there is no automatic split handling. A cash
  `ADJUSTMENT` flow adjusts cash, **not share counts** — to correct a split
  manually, edit the entry's quantity/price instead. See tech design §14
  operational notes.

## Quick Start (Docker)

The runbook below is the fresh-clone path for running both services in
containers on a host with the existing shared MySQL. Each service has its own
compose file and external networks.

### 1. Create / verify Docker networks

The backend joins three external networks: `spending-tracker-net` (where the
shared MySQL lives), `logging-net` (logging Kafka), and `trade-tracker-net`
(shared with the frontend). The frontend joins `trade-tracker-net`.

```bash
docker network create trade-tracker-net

# Check the shared networks exist:
docker network ls
```

None of these networks are created by the compose files in this repo — all
required external networks must be pre-created manually before starting the
stacks (`docker network create spending-tracker-net logging-net
trade-tracker-net` as needed). For `spending-tracker-net`, make sure the
external `mysql` container is attached to it; for `logging-net`, if you are
not running the logging stack, create an empty `logging-net` (compose requires
the external network) and set `LOG_DISABLED=1` in `backend/.env`.

### 2. Create the MySQL schema and user

Migrations run automatically on backend startup and create/upgrade the tables,
but **do not create the database itself**. Create the schema and a dedicated
user on the existing MySQL 8 instance (matching `MYSQL_USER` / `MYSQL_PASSWORD`
in `backend/.env`; replace the example password):

```sql
CREATE DATABASE IF NOT EXISTS trade_tracker
  CHARACTER SET utf8mb4
  COLLATE utf8mb4_0900_ai_ci;

CREATE USER IF NOT EXISTS 'trade_tracker'@'%' IDENTIFIED BY 'change-me';
GRANT ALL PRIVILEGES ON trade_tracker.* TO 'trade_tracker'@'%';
FLUSH PRIVILEGES;
```

With the shared `mysql` container from `mysql_docker`, for example:

```bash
docker exec -it mysql mysql -uroot -p
# paste the SQL above (use the same password in backend/.env)
```

### 3. Configure environment

```bash
cp backend/.env.example backend/.env
# edit backend/.env:
#   MYSQL_PASSWORD (match the password created above)
#   MYSQL_HOST=mysql, MYSQL_PORT=3306 (shared MySQL on spending-tracker-net)
#   MYSQL_USER / MYSQL_DATABASE as created above
#   MARKETDATA_URL (see the market-data caveat below)
#   LOG_DISABLED=1 if the logging Kafka broker is not available
```

`backend/.env` is loaded automatically by `docker compose` for interpolation;
the compose file requires `MYSQL_HOST`, `MYSQL_PORT`, `MYSQL_USER`,
`MYSQL_PASSWORD`, and `MYSQL_DATABASE` to be set (compose refuses to start
otherwise).

Frontend environment is optional for the default full-Docker setup:

```bash
cp frontend/.env.example frontend/.env   # optional; defaults work
```

`frontend/.env` is loaded automatically by `docker compose` from the
`frontend/` directory. See [Configuration](#configuration) for all variables.

**Market-data-service caveat:** `backend/.env.example` and the backend compose
file default to `MARKETDATA_URL=http://market-data-service:3556`. The deployed
`market-data-service` currently runs on `algo01-net` / `algo02-net` as
container/service `market-data` (internal port 8001, host port 3556), and the
`trade_tracker` container is **not** attached to those networks. If
`http://market-data-service:3556` does not resolve from inside the backend
container, override `MARKETDATA_URL` in `backend/.env` with an address
reachable from the container — for example `http://market-data:8001` after
attaching the `trade_tracker` backend container to `algo01-net`/`algo02-net`
via a local compose override (the `market-data` container is already on those
networks), or a host address reachable on port 3556. Backend startup/health does
not require market-data-service; valuation calls will fail until it is
reachable.

### 4. Start the backend

```bash
(cd backend && docker compose up -d --build)
```

The image compiles the Go binary (with embedded migrations and tzdata);
there is no source bind-mount, so rebuild after code changes. On startup the
backend pings MySQL and applies migrations, then listens on port 8000 inside
the container. Compose publishes it on
`${BACKEND_BIND:-127.0.0.1}:${TRADE_TRACKER_PORT:-8000}:8000` — loopback-only
by default because the API has no authentication.

### 5. Start the frontend

```bash
(cd frontend && docker compose up -d --build)
```

The container serves the SPA on port 80 and proxies `/api/` to
`${BACKEND_UPSTREAM:-http://trade_tracker:8000/}` over `trade-tracker-net`
(the backend container must be running on that network). Compose publishes it
on `${FRONTEND_BIND:-127.0.0.1}:${FRONTEND_PORT:-80}:80`.

### 6. Verify

```bash
curl -fsS http://127.0.0.1:8000/healthz   # {"status":"ok"}
curl -fsS http://127.0.0.1:8000/readyz    # {"status":"ready"} (pings MySQL)
```

Open `http://127.0.0.1/` in a browser (or `http://127.0.0.1:<FRONTEND_PORT>`
if you changed the port). Check container health/logs:

```bash
(cd backend && docker compose ps && docker compose logs -f trade_tracker)
(cd frontend && docker compose ps && docker compose logs -f trade_tracker_frontend)
```

### Troubleshooting

- **`network ... declared as external, but could not be found`** — create the
  missing network ([step 1](#1-create--verify-docker-networks)).
- **`MYSQL_HOST must be set in backend/.env`** — `backend/.env` is missing or
  incomplete ([step 3](#3-configure-environment)).
- **Backend exits with `database: ping ...` or `database: migrate`** — MySQL is
  not reachable on `spending-tracker-net` (check the `mysql` container and
  `MYSQL_HOST=mysql`), credentials are wrong, or the `trade_tracker` database
  was not created ([step 2](#2-create-the-mysql-schema-and-user)).
- **`/readyz` returns 503 `not_ready`** — the backend cannot ping MySQL; check
  the logs above. `/healthz` is liveness only and does not touch MySQL.
- **Frontend returns 502 for `/api/...`** — the backend is not running or is
  not on `trade-tracker-net`, or `BACKEND_UPSTREAM` points at the wrong host.
  `BACKEND_UPSTREAM` must be `scheme://host[:port]` with **no path** (trailing
  slash(es) are accepted and stripped); the container validates it at start
  and exits with an error otherwise.
- **Port already in use** — change `TRADE_TRACKER_PORT` (backend) or
  `FRONTEND_PORT` (frontend) in the respective `.env`.

## Tailscale Access

The app has **no authentication**. Both published ports default to
`127.0.0.1` (loopback only) for this reason — do not bind them to `0.0.0.0`.
The phone talks only to the frontend; the frontend's nginx proxies `/api/`
same-origin to the backend, which can stay loopback-only.

**Option A — bind the frontend directly to the Tailscale IP:**

```bash
cd frontend
FRONTEND_BIND=$(tailscale ip -4 | head -n1) docker compose up -d
```

Or persist `FRONTEND_BIND=100.x.y.z` in `frontend/.env` and run `docker
compose up -d`. Optionally set `FRONTEND_PORT=8080` (the example in
`frontend/docker-compose.yml` uses port 8080). From the phone on the same
tailnet, open `http://<tailscale-ip>` (or `http://<tailscale-ip>:8080` if you
set `FRONTEND_PORT`, or the MagicDNS name) — you land on the UI, and its
`/api` requests are proxied to the backend.

**Option B — keep `FRONTEND_BIND=127.0.0.1` and use `tailscale serve`:**

Run `tailscale serve` to proxy the local frontend port (default 80, or
`${FRONTEND_PORT}` if you changed it) onto the tailnet; for example
`tailscale serve --bg http://127.0.0.1:80` (check `tailscale serve --help` for
your Tailscale version's syntax). Verify the proxy with `tailscale serve
status`, then open the tailnet URL from your phone.

**Direct backend access (framework / API):** the backend port is also
loopback-only by default. Framework containers should reach it over Docker at
`http://trade_tracker:8000` (by joining `trade-tracker-net`). If you need the
API directly over Tailscale, set `BACKEND_BIND` to the host's Tailscale IP —
remember the API is unauthenticated.

## Local Development (without Docker)

### Backend

1. Make MySQL reachable from your host: run a local MySQL 8 instance or expose
   the shared one (the `mysql` container in `mysql_docker` does not publish a
   host port by default — add a port mapping or use a tunnel). Create the
   schema/user as in [step 2](#2-create-the-mysql-schema-and-user).
2. Configure:

   ```bash
   cp backend/.env.example backend/.env
   # edit backend/.env:
   #   MYSQL_HOST=127.0.0.1 (not mysql), MYSQL_PORT as exposed
   #   LOG_DISABLED=1 (no Kafka broker on the host)
   #   MARKETDATA_URL (e.g. http://localhost:3556 if mds is published on the host)
   ```

3. Run:

   ```bash
   make dev-backend
   ```

   `dev-backend` sources `backend/.env` when present and runs `go run ./app`
   from `backend/`. Migrations apply automatically on startup before the HTTP
   listener opens. If `backend/.env` is absent, the service uses its built-in
   defaults (localhost MySQL, logging enabled).

### Frontend

```bash
cd frontend
npm ci
cp .env.example .env   # optional; defaults are suitable
cd ..
make dev-frontend
```

Vite serves on `http://localhost:5173` and proxies `/api` to
`VITE_DEV_API_TARGET` (default `http://localhost:8000`), preserving the `/api`
prefix. If you changed `TRADE_TRACKER_PORT`, update `VITE_DEV_API_TARGET`.
Note the Vite dev server binds `0.0.0.0` (see `vite.config.ts`) and has no
auth — use it only on a trusted network.

To run the frontend container against a backend running directly on the host
instead of in Docker:

```bash
cd frontend
BACKEND_UPSTREAM=http://host.docker.internal:8000/ docker compose up -d --build
```

`host.docker.internal` works out of the box on Docker Desktop; on Linux it
works because `frontend/docker-compose.yml` maps it to the host gateway via
`extra_hosts: - "host.docker.internal:host-gateway"` (no host-level flag is
needed).

## Configuration

### Backend (`backend/.env.example`)

`docker compose` reads `backend/.env` automatically; `make dev-backend` sources
it for local runs.

| Variable | Description | Example / default |
| --- | --- | --- |
| `TRADE_TRACKER_PORT` | Backend HTTP port. In compose this is the **host** published port (the container always listens on 8000); in local dev it is the listen port. | `8000` |
| `BACKEND_BIND` | Compose-only: host IP the published backend port binds to. Keep loopback unless direct Tailscale access is intended. | `127.0.0.1` (commented in example) |
| `MYSQL_HOST` | MySQL host | `mysql` |
| `MYSQL_PORT` | MySQL port | `3306` |
| `MYSQL_USER` | MySQL user | `trade_tracker` |
| `MYSQL_PASSWORD` | MySQL password | `trade_tracker_password` (example — change) |
| `MYSQL_DATABASE` | MySQL database name | `trade_tracker` |
| `MARKETDATA_URL` | market-data-service base URL | `http://market-data-service:3556` |
| `VALUATION_TIME` | Daily valuation run time (America/New_York, `HH:MM`) | `16:30` |
| `RETRY_INTERVAL` | Dirty-tracker retry drain interval (Go duration) | `15m` |
| `LOG_KAFKA_BROKERS` | Logging SDK Kafka bootstrap broker, single `host:port` (comma-separated lists are rejected) | `logging-kafka:9092` |
| `LOG_TOPIC` | Logging topic (kept for parity; the Go SDK publishes to the fixed `logs` topic and warns on other values) | `logs` |
| `LOG_PROJECT` | Logging project name | `trade-tracker` |
| `LOG_ASYNC_CAPACITY` | Async log buffer size (`0` sends synchronously) | `4096` |
| `LOG_FLUSH_INTERVAL` | Max log flush delay in seconds | `1.0` |
| `LOG_LEVEL` | Log level (`DEBUG`, `INFO`, `WARN`, `ERROR`) | `INFO` |
| `LOG_DISABLED` | Set to `1` to disable the logging SDK (e.g. local dev without Kafka) | `0` |

When an environment variable is unset, the service's built-in defaults apply
(notably `MYSQL_HOST=localhost`, `MARKETDATA_URL=http://localhost:3556`). The
backend compose file force-requires the `MYSQL_*` variables from
`backend/.env`.

### Frontend (`frontend/.env.example`)

`docker compose` reads `frontend/.env` automatically from the `frontend/`
directory; Vite also loads `.env` files in dev.

| Variable | Description | Default |
| --- | --- | --- |
| `VITE_API_URL` | Build-time API base URL baked into the SPA. Relative `/api` works in prod via nginx and in dev via the Vite proxy. | `/api` |
| `VITE_DEV_API_TARGET` | Dev-server-only proxy target for `/api` (must be absolute). | `http://localhost:8000` |
| `BACKEND_UPSTREAM` | Compose/container runtime backend address for nginx. Must be `scheme://host[:port]` with **no path** (trailing slash(es) accepted and stripped); invalid values stop the container at start. | `http://trade_tracker:8000/` |
| `FRONTEND_BIND` | Compose-only: host IP the published frontend port binds to. Keep `127.0.0.1` or set to the host's Tailscale IP; do not use `0.0.0.0`. | `127.0.0.1` |
| `FRONTEND_PORT` | Compose-only: published host port for the UI. | `80` |

## Make Targets

Local setup: run `cd frontend && npm ci` once before using `make build`,
`make test`, or `make dev-frontend` (it installs the frontend dependencies).

Run `make help` for the summary.

| Target | Description |
| --- | --- |
| `help` | Print available targets. |
| `dev-backend` | Run the backend locally with `go run ./app` from `backend/` (sources `backend/.env` when present). |
| `dev-frontend` | Run the Vite dev server (`npm run dev`) in `frontend/`. Requires `npm ci` first. |
| `build` | Build the backend binary (`backend/bin/trade_tracker`) and the frontend production bundle (`frontend/dist`). Requires frontend dependencies installed (`cd frontend && npm ci`). Docker images are built separately by `docker compose up -d --build` in each service directory. |
| `test` | Run backend unit tests (`go test ./...`), SDK unit tests (`go test ./...`), and frontend tests (`npm test`, Vitest). DB integration tests skip without a test database. Requires frontend dependencies installed. |
| `test-integration` | Start the compose `mysql-test` database, run integration tests, tear it down. Requires Docker. See [Testing](#testing). |
| `lint` | `go vet ./...` and `gofmt -l` checks for `backend/` and `sdk/go/`. |
| `clean` | Remove `backend/bin`, `frontend/node_modules`, `frontend/dist`, and `frontend/tsconfig.tsbuildinfo`. |

## Testing

### Unit tests and lint

```bash
make test
make lint
```

`make test` runs the backend Go tests, the SDK Go tests, and the frontend
Vitest suite. Tests that need MySQL skip cleanly when no test database is
reachable. The frontend test script is `vitest run --passWithNoTests`; install
dependencies first with `cd frontend && npm ci`.

### Integration tests (MySQL)

Integration tests in `backend/tests/` (names starting with `TestIntegration`)
run against a real MySQL 8 database for migrations, schema constraints, and
full HTTP acceptance/concurrency scenarios. They skip cleanly when no test
database is reachable, so `make test` still passes without Docker/MySQL.

A dedicated test database is provided on port 3307 (never point it at real
data — the tests truncate ledger tables between runs):

```bash
docker compose -f backend/docker-compose.test.yml up -d --wait
(cd backend && TEST_MYSQL_DSN='trade_tracker:trade_tracker_password@tcp(127.0.0.1:3307)/trade_tracker_test?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27' \
  go test -count=1 -run Integration -v ./tests/)
docker compose -f backend/docker-compose.test.yml down -v
```

Or use the wrapper target, which starts the database, runs the integration
tests, and tears it down:

```bash
make test-integration
```

`TEST_MYSQL_DSN` defaults to that same compose DSN. Any DSN you set must
include the database name; the harness rebuilds the connection through
`config.Settings.DSN()`, which pins `parseTime=true`, `loc=UTC`,
`charset=utf8mb4` and `time_zone='+00:00'`.

## Framework Integration (Go SDK)

The trading framework imports
`github.com/marcuspeh/trade_recorder/sdk/go`. It provides an HTTP client plus
an async FIFO delivery worker (retries with exponential backoff, best-effort
log-and-drop; `external_id` dedupe on entries/exits). See
[`sdk/go/README.md`](sdk/go/README.md) for methods, types, retry semantics and
the framework-side adapter design in tech design §9.

Environment variables read by `tracker.NewClientFromEnv()` (and by the
framework adapter):

| Variable | Default | Description |
|----------|---------|-------------|
| `TRACKER_URL` | empty (disabled) | Tracker service root, e.g. `http://trade_tracker:8000` for a framework container on `trade-tracker-net`. Empty disables the client (no-op). |
| `TRACKER_KEY` | empty | Optional key sent as `X-API-Key`. The current API has no authentication and ignores it; reserved for future use. |
| `TRACKER_TIMEOUT` | `5s` | Per-request HTTP timeout (Go duration syntax, e.g. `2s`, `500ms`). |

## API Overview

All business API routes live under `/api/v1` on the backend; `/healthz` and
`/readyz` live at the root (not under `/api/v1`). The frontend's nginx proxies
`/api/` to the backend unchanged.

| Area | Endpoints |
| --- | --- |
| Trackers | `PUT /api/v1/trackers/{key}`, `GET /api/v1/trackers`, `GET /api/v1/trackers/{id}`, `PATCH /api/v1/trackers/{id}` |
| Entries | `POST /api/v1/trackers/{id}/entries`, `GET /api/v1/trackers/{id}/entries`, `GET /api/v1/entries/{id}`, `PATCH /api/v1/entries/{id}`, `DELETE /api/v1/entries/{id}` |
| Exits | `POST /api/v1/trackers/{id}/exits`, `GET /api/v1/exits/{id}`, `PATCH /api/v1/exits/{id}`, `DELETE /api/v1/exits/{id}` |
| Cash flows | `POST /api/v1/trackers/{id}/cash-flows`, `GET /api/v1/trackers/{id}/cash-flows`, `PATCH /api/v1/cash-flows/{id}`, `DELETE /api/v1/cash-flows/{id}` |
| Analytics | `GET /api/v1/trackers/{id}/positions`, `/trades`, `/equity`, `/stats`; `GET /api/v1/overview` |
| Audit | `GET /api/v1/audit` |
| Health | `GET /healthz` (liveness), `GET /readyz` (DB readiness ping) |

`POST`/`PUT` requests support the `Idempotency-Key` header (same key + same
body replays the stored response; different body returns 409). The `X-Actor`
header (`api`, `ui`, `framework`; default `api`) records audit provenance.
Errors use the JSON envelope `{"error": "...", "message": "...", "details": {...}}`.
See tech design §8 and the PRD §5 for full request/response details.

## Operational Notes

- **Backend rebuilds:** the Go binary is compiled into the image; rebuild
  (`docker compose up -d --build`) after code changes.
- **No authentication:** keep the backend and frontend bind addresses loopback
  or Tailscale-only.
- **Valuation scheduler:** runs in-process against `America/New_York` at
  `VALUATION_TIME`; dirty trackers retry every `RETRY_INTERVAL`. No cron
  dependency.
- **Observability:** structured logs on stdout (`LOG_LEVEL`), optional
  forwarding through the logging Kafka SDK (`LOG_DISABLED=1` to turn off),
  `/healthz` and `/readyz`.
- **P0-1 / raw closes:** see [Prerequisites](#prerequisites).
- **Stock splits:** not handled automatically in v1; edit the entry to correct
  share counts (a cash `ADJUSTMENT` does not change shares).
- **Market-data network:** see the caveat in [step 3](#3-configure-environment).

## Docs

- [`docs/trade-tracker-prd.md`](docs/trade-tracker-prd.md) — product
  requirements and acceptance criteria.
- [`docs/trade-tracker-tech-design.md`](docs/trade-tracker-tech-design.md) —
  technical design, API conventions, deployment, testing, milestones and
  decisions.
- [`sdk/go/README.md`](sdk/go/README.md) — Go SDK usage and delivery semantics.
