# Trade Tracker

A record-and-report service for filled trades: tracks entries, exits, cash flows,
positions, closed trades, daily equity/TWR series, performance and trade
statistics, and audit history. It never places or modifies orders.

## Prerequisites

- Go 1.24+
- MySQL 8 with a `trade_tracker` schema (shared instance, see tech design §11)
- Node.js + pnpm (for the frontend, not yet scaffolded)
- **P0-1 (separate repo):** `market-data-service` must expose raw/unadjusted
  closes (`?adjusted=false` and SDK support) before valuation (milestone 2)
  can be implemented. See `docs/trade-tracker-tech-design.md` §14 item 1.

## Repository Layout

```
trade_recorder/
├── backend/        # Go service: HTTP API, ledger, valuation, analytics
├── frontend/       # Vite React UI (not yet scaffolded)
├── sdk/
│   └── go/         # Go client SDK + async delivery worker
├── docs/           # PRD and technical design
├── Makefile        # Convenience commands
└── README.md
```

See [`docs/trade-tracker-tech-design.md`](docs/trade-tracker-tech-design.md) for
the full design.

## Quick Start

Placeholder — Dockerfiles and compose files land in milestone 5; the frontend
scaffold lands in milestone 4. Until then:

```bash
cd backend
cp .env.example .env       # then edit
go run ./app
```

Common commands:

```bash
make test    # go test ./... (unit + integration; integration skips without a test DB)
make lint    # go vet ./... + gofmt check
make build   # build backend binary
```

## Integration Tests (MySQL)

Integration tests in `backend/tests/` (names starting with `TestIntegration`)
run against a real MySQL 8 database for migrations, schema constraints, and
full HTTP acceptance/concurrency scenarios. They skip cleanly when no test
database is reachable, so `make test` still passes without Docker/MySQL.

A dedicated test database is provided on port 3307 (never point it at real
data — the tests truncate ledger tables between runs):

```bash
docker compose -f backend/docker-compose.test.yml up -d --wait
cd backend && TEST_MYSQL_DSN='trade_tracker:trade_tracker_password@tcp(127.0.0.1:3307)/trade_tracker_test?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27' \
  go test -count=1 -run Integration -v ./tests/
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

## Configuration

Copy `backend/.env.example` to `backend/.env` and configure:

| Variable | Description | Default |
|----------|-------------|---------|
| `TRADE_TRACKER_PORT` | Backend HTTP port | `8000` |
| `MYSQL_HOST` | MySQL host | `mysql` |
| `MYSQL_PORT` | MySQL port | `3306` |
| `MYSQL_USER` | MySQL user | - |
| `MYSQL_PASSWORD` | MySQL password | - |
| `MYSQL_DATABASE` | MySQL database name | `trade_tracker` |
| `MARKETDATA_URL` | market-data-service base URL | - |
| `VALUATION_TIME` | Daily valuation run time (America/New_York) | `16:30` |
| `RETRY_INTERVAL` | Retry drain interval | `15m` |
| `LOG_KAFKA_BROKERS` | Logging Kafka brokers | - |
| `LOG_TOPIC` | Logging topic | - |
| `LOG_PROJECT` | Logging project name | `trade-tracker` |
| `LOG_LEVEL` | Log level | `INFO` |
| `LOG_DISABLED` | Set to `1` to disable the logging SDK | `0` |
