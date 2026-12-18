# Makefile for Frontol ETL Docker deployment

.PHONY: help build up down logs clean test dev fmt-check vet vulncheck check-go-version test-integration-db ci lint build-check

GOVULNCHECK_VERSION ?= v1.8.0
GOLANGCI_LINT_VERSION ?= v2.14.0
DEADCODE_VERSION ?= v0.54.0
GOLANGCI_LINT = go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

# Default target
help:
	@echo "Frontol ETL Docker Commands:"
	@echo ""
	@echo "🚀 ETL Pipeline:"
	@echo "  make etl-date DATE=...    - Run CLI load in the etl container"
	@echo "  make etl-webhook          - Trigger ETL via webhook (yesterday)"
	@echo "  make etl-webhook-date     - Trigger ETL via webhook (specific date)"
	@echo ""
	@echo "🐳 Docker Services:"
	@echo "  make dev                  - Start with compose.dev.yml"
	@echo "  make build                - Build the image"
	@echo "  make up                   - Build and start (compose.yml)"
	@echo "  make down                 - Stop all services"
	@echo "  make restart              - Restart services"
	@echo "  make status               - Show service status"
	@echo ""
	@echo "📋 Logs & Monitoring:"
	@echo "  make logs                 - View all logs"
	@echo "  make logs-webhook         - View webhook server logs"
	@echo "  make logs-ftp             - View FTP server logs"
	@echo "  make health               - Check service health"
	@echo ""
	@echo "🔧 Manual Operations:"
	@echo "  make loader-date DATE=... - Run loader for specific date"
	@echo "  make send-request         - Send request files"
	@echo "  make clear-requests       - Clear request/response folders"
	@echo ""
	@echo "🗄️ Database:"
	@echo "  make migrate-up           - Apply migrations"
	@echo "  make migrate-version      - Show migration version"
	@echo "  make backup-db            - Backup database"
	@echo ""
	@echo "🧪 Testing:"
	@echo "  make check                - Run fmt + lint + tests"
	@echo "  make ci                   - Full CI pipeline"
	@echo "  make test-go              - Run Go tests"
	@echo "  make test-coverage        - Tests with coverage"
	@echo ""
	@echo "🛠️ Development:"
	@echo "  make build-local          - Build binaries locally"
	@echo "  make clean-local          - Clean local binaries"
	@echo "  make shell                - Open shell in container"
	@echo ""

# Один compose.yml (его же собирает Arcane); dev-настройки и утилиты — compose.dev.yml
DC = docker compose
DC_DEV = docker compose -f compose.yml -f compose.dev.yml

# Build images
build:
	$(DC) build

# Start all services (migrations run inside etl on start)
up:
	$(DC) up -d --build

# Stop all services
down:
	$(DC) down

# View logs
logs:
	$(DC) logs -f

logs-webhook:
	$(DC) logs -f etl

logs-ftp:
	$(DC) logs -f ftp-server

# Remove containers, the FTP volume and locally built images
clean:
	$(DC) down --volumes --rmi local

# Parse the sample response file
test:
	$(DC_DEV) run --rm tools ./parser-test /app/data/response.txt

# Development mode
dev:
	$(DC_DEV) up -d --build

# Health check
health:
	@PORT=$${SERVER_PORT:-8080}; curl -fsS http://$${BIND_ADDRESS:-127.0.0.1}:$$PORT/api/health

# Open shell in etl container
shell:
	$(DC) exec etl sh

# ==========================================
# ETL Operations
# ==========================================

# Trigger ETL via webhook for yesterday (empty body = yesterday)
etl-webhook:
	curl -X POST http://$${BIND_ADDRESS:-127.0.0.1}:$${SERVER_PORT:-8080}/api/load \
		-H "Authorization: Bearer $${WEBHOOK_BEARER_TOKEN}" \
		-H 'Content-Type: application/json' \
		-d '{}' \
		-w '\n'

# Trigger ETL via webhook for specific date
etl-webhook-date:
	@if [ -z "$(DATE)" ]; then echo "Usage: make etl-webhook-date DATE=YYYY-MM-DD"; exit 1; fi
	curl -X POST http://$${BIND_ADDRESS:-127.0.0.1}:$${SERVER_PORT:-8080}/api/load \
		-H "Authorization: Bearer $${WEBHOOK_BEARER_TOKEN}" \
		-H 'Content-Type: application/json' \
		-d '{"date": "$(DATE)"}' \
		-w '\n'

# Synchronous CLI load inside the running etl container (same env, no extra container)
etl-date loader-date:
	@if [ -z "$(DATE)" ]; then echo "Usage: make etl-date DATE=YYYY-MM-DD"; exit 1; fi
	$(DC) exec etl ./frontol-loader $(DATE)

# Send requests to kassas
send-request:
	$(DC_DEV) run --rm tools ./send-request

# Clear request/response folders
clear-requests:
	$(DC_DEV) run --rm tools ./clear-requests

# Clear database (delete all transaction data)
clear-db:
	@echo "WARNING: This will delete all transaction data from the database!"
	@read -p "Are you sure? Type 'yes' to confirm: " confirm && [ "$$confirm" = "yes" ] || exit 1
	$(DC_DEV) run --rm tools ./clear-db --confirm

# Show status (one-shot containers included)
status:
	$(DC) ps -a

# Restart services
restart:
	$(DC) restart

# Backup database
backup-db:
	@if [ -z "$$DB_HOST" ] || [ -z "$$DB_USER" ] || [ -z "$$DB_PASSWORD" ]; then echo "Set DB_HOST, DB_USER, and DB_PASSWORD in your environment or .env"; exit 1; fi
	PGPASSWORD="$$DB_PASSWORD" pg_dump -h "$$DB_HOST" -p "$${DB_PORT:-5432}" -U "$$DB_USER" "$${DB_NAME:-kassa_db}" > backup_$(shell date +%Y%m%d_%H%M%S).sql

# Restore database
restore-db:
	@if [ -z "$(FILE)" ]; then echo "Usage: make restore-db FILE=backup.sql"; exit 1; fi
	@if [ -z "$$DB_HOST" ] || [ -z "$$DB_USER" ] || [ -z "$$DB_PASSWORD" ]; then echo "Set DB_HOST, DB_USER, and DB_PASSWORD in your environment or .env"; exit 1; fi
	PGPASSWORD="$$DB_PASSWORD" psql -h "$$DB_HOST" -p "$${DB_PORT:-5432}" -U "$$DB_USER" "$${DB_NAME:-kassa_db}" < "$(FILE)"

# Show resource usage
stats:
	docker stats

# Run webhook server locally (for development)
run-local:
	go run ./cmd/webhook-server

# Run loader locally (for development)
run-loader-local:
	go run ./cmd/loader

# Format code
fmt:
	go fmt ./...

# Линтеры и мёртвый код. deadcode без -test: код, который вызывают только тесты,
# тоже мёртвый. Моки исключены: их вызывают тесты других пакетов.
lint:
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run
	@out=$$(go run golang.org/x/tools/cmd/deadcode@$(DEADCODE_VERSION) ./...) || exit 1; \
	if echo "$$out" | grep -v '/mocks.go:' | grep .; then echo "deadcode: unreachable functions above"; exit 1; fi

# Run tests
test-go:
	go test ./...

# Run focused reliability regression suite
test-reliability:
	go test ./pkg/config ./pkg/models ./pkg/parser ./pkg/pipeline ./pkg/repository ./cmd/webhook-server ./tests/e2e

# Run tests with verbose output
test-verbose:
	go test -v ./...

# Run tests with coverage
test-coverage:
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# Test FTP structure init container
# Run tests with race detection
test-race:
	go test -race ./...

# Run race detection on critical reliability packages
test-race-critical:
	go test -race ./pkg/config ./pkg/parser ./pkg/pipeline ./pkg/repository ./cmd/webhook-server

# Run benchmarks
test-bench:
	go test -bench=. -benchmem ./...

# Run integration tests (requires running services)
test-integration:
	INTEGRATION_TEST=true go test -tags=integration -v ./tests/integration/...

# Run all tests
test-all: test-go test-race test-bench

# Quick check (fmt + lint + test)
check: fmt lint test-go
	@echo "All checks passed!"

# CI pipeline
# Check formatting without modifying files
fmt-check:
	@unformatted=$$(gofmt -l .) || exit 1; \
	if [ -n "$$unformatted" ]; then echo "Unformatted files:"; echo "$$unformatted"; exit 1; fi

# Compile and link every package and cmd/* binary
build-check:
	go build ./...

# Vet regular and integration-tagged code
vet:
	go vet ./...
	go vet -tags=integration ./...

# Scan for known vulnerabilities in reachable code
vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Dockerfile golang image must match go.mod toolchain
check-go-version:
	./scripts/check-go-version.sh

# Integration tests against PostgreSQL from TEST_DB_* env (see docker-compose.test.yml).
# Fails if any test was skipped, so a missing DB never passes silently.
test-integration-db:
	@status=0; \
	go test -count=1 -v -tags=integration ./pkg/... ./tests/integration/... > integration-test.log 2>&1 || status=$$?; \
	cat integration-test.log; \
	if [ $$status -ne 0 ]; then exit $$status; fi; \
	if grep -q -- '--- SKIP' integration-test.log; then echo "Integration tests were skipped:"; grep -- '--- SKIP' integration-test.log; exit 1; fi

ci: fmt-check vet build-check check-go-version lint test-race vulncheck
	@echo "CI pipeline completed!"

# Build binaries locally
build-local:
	go build -o webhook-server ./cmd/webhook-server
	go build -o frontol-loader ./cmd/loader
	go build -o frontol-loader-local ./cmd/loader-local
	go build -o parser-test ./cmd/parser-test
	go build -o send-request ./cmd/send-request
	go build -o clear-requests ./cmd/clear-requests
	go build -o migrate ./cmd/migrate

# Clean local binaries
clean-local:
	rm -f webhook-server frontol-loader frontol-loader-local parser-test send-request clear-requests migrate

# ==========================================
# Database Migrations (golang-migrate)
# ==========================================

# Run all pending migrations
migrate-up:
	go run ./cmd/migrate up

# Rollback all migrations
migrate-down:
	go run ./cmd/migrate down

# Run N migrations (usage: make migrate-step N=1)
migrate-step:
	go run ./cmd/migrate step $(N)

# Show current migration version
migrate-version:
	go run ./cmd/migrate version

# Force migration version (usage: make migrate-force V=1)
migrate-force:
	go run ./cmd/migrate force $(V)

# Drop all tables (DANGEROUS!)
migrate-drop:
	go run ./cmd/migrate drop

# Create new migration (usage: make migrate-create NAME=add_users_table)
migrate-create:
	@if [ -z "$(NAME)" ]; then echo "Usage: make migrate-create NAME=migration_name"; exit 1; fi
	@VERSION=$$(ls -1 pkg/migrate/migrations/*.up.sql 2>/dev/null | wc -l | xargs printf "%06d"); \
	NEXT_VERSION=$$(printf "%06d" $$((10#$$VERSION + 1))); \
	touch pkg/migrate/migrations/$${NEXT_VERSION}_$(NAME).up.sql; \
	touch pkg/migrate/migrations/$${NEXT_VERSION}_$(NAME).down.sql; \
	echo "Created migrations:"; \
	echo "  pkg/migrate/migrations/$${NEXT_VERSION}_$(NAME).up.sql"; \
	echo "  pkg/migrate/migrations/$${NEXT_VERSION}_$(NAME).down.sql"

# Setup development environment
setup-dev:
	cp .env.example .env
	@echo "Please edit .env file with your configuration"
	@echo "Then run: make dev"

# Quick start
quick-start: setup-dev build up
	@echo "Services started! Webhook server available at http://localhost:8080"
	@echo "Run 'make logs' to view logs"
	@echo "Run 'make health' to check service health"
