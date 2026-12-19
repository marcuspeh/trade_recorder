.PHONY: help dev-backend dev-frontend build test lint clean

help:
	@echo "Targets:"
	@echo "  dev-backend   - Run backend service locally"
	@echo "  dev-frontend  - Run frontend dev server (once scaffolded)"
	@echo "  build         - Build backend binary"
	@echo "  test          - Run backend tests"
	@echo "  lint          - Vet and check formatting of backend"
	@echo "  clean         - Remove build/cache artifacts"

dev-backend:
	cd backend && go run ./app

dev-frontend:
	cd frontend && npm run dev

build:
	cd backend && mkdir -p bin && go build -o bin/trade_tracker ./app

test:
	cd backend && go test ./...

lint:
	cd backend && go vet ./...
	@cd backend && test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

clean:
	rm -rf backend/bin
	rm -rf frontend/node_modules frontend/dist
