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
make test    # go test ./...
make lint    # go vet ./... + gofmt check
make build   # build backend binary
```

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
