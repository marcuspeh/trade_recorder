.PHONY: help dev-backend dev-frontend build test test-integration lint clean

# Default DSN for the compose test database (backend/docker-compose.test.yml).
TEST_MYSQL_DSN ?= trade_tracker:trade_tracker_password@tcp(127.0.0.1:3307)/trade_tracker_test?parseTime=true&loc=UTC&charset=utf8mb4&time_zone=%27%2B00%3A00%27

help:
	@echo "Targets:"
	@echo "  dev-backend       - Run backend service locally"
	@echo "  dev-frontend      - Run frontend dev server (once scaffolded)"
	@echo "  build             - Build backend binary"
	@echo "  test              - Run backend and SDK unit tests (integration skips without a test DB)"
	@echo "  test-integration  - Start compose mysql-test, run integration tests, tear it down"
	@echo "  lint              - Vet and check formatting of backend and SDK"
	@echo "  clean             - Remove build/cache artifacts"

dev-backend:
	cd backend && go run ./app

dev-frontend:
	cd frontend && npm run dev

build:
	cd backend && mkdir -p bin && go build -o bin/trade_tracker ./app

test:
	cd backend && go test ./...
	cd sdk/go && go test ./...

test-integration:
	docker compose -f backend/docker-compose.test.yml up -d --wait
	@status=0; \
	(cd backend && TEST_MYSQL_DSN='$(TEST_MYSQL_DSN)' go test -count=1 -run Integration -v ./tests/) || status=$$?; \
	docker compose -f backend/docker-compose.test.yml down -v; \
	exit $$status

lint:
	cd backend && go vet ./...
	@cd backend && test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	cd sdk/go && go vet ./...
	@cd sdk/go && test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

clean:
	rm -rf backend/bin
	rm -rf frontend/node_modules frontend/dist
