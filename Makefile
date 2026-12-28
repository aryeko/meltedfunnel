DB_URL = postgres://meltedfunnel:meltedfunnel@127.0.0.1:5433/meltedfunnel
CLICKHOUSE_URL = clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001/meltedfunnel

COPIES = docker compose -f compose.yaml -f compose.copies.yaml
COPIES_URL = clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001,127.0.0.1:9002/meltedfunnel

EVENTS ?= 1000000
SEED ?= 1
export BENCH_USER := $(shell id -u):$(shell id -g)

.PHONY: up observe down web bench load verify test test-copies e2e check

up: ## Start the server and both databases
	docker compose up -d --build

observe: ## Start them with Prometheus and Grafana
	docker compose --profile observability up -d --build

down: ## Stop everything, keeping the data
	docker compose --profile observability down

web: ## Build the dashboard's pages into web/dist, for a server that runs without Docker
	cd web && npm ci && npm run build

bench: ## Run a benchmark: RUN=ingest, batch, queries, mixed, outage or failover. See bench/README.md
	EVENTS=$(EVENTS) SEED=$(SEED) REPLACE=$(REPLACE) LOGINS=$(LOGINS) bench/run.sh $(RUN)

# The events are months old, so by default the server would drop them from Postgres.
load: export KEEP_WEEKS = 0
load: up ## Load EVENTS benchmark events and check the answers. REPLACE=1 deletes all events first, LOGINS=1 adds logins
	docker compose build bench
	mkdir -p bench/out
	docker compose stop server
	docker compose run --rm bench load -events $(EVENTS) -seed $(SEED) $(if $(filter 1,$(LOGINS)),-logins) $(if $(filter 1,$(REPLACE)),-replace)
	docker compose up -d server
	$(MAKE) verify

verify: ## Check the server's answers for the loaded data. Needs KEEP_WEEKS=0, as load sets it
	docker compose run --rm bench verify

test: ## Run the tests, each in its own temporary database
	docker compose up -d --wait postgres clickhouse
	TEST_DATABASE_URL=$(DB_URL) TEST_CLICKHOUSE_URL=$(CLICKHOUSE_URL) go test -count=1 -race ./...

test-copies: ## Run the tests with two ClickHouse servers. Stops the server first
	$(COPIES) stop server
	$(COPIES) up -d --wait postgres clickhouse clickhouse-2
	TEST_DATABASE_URL=$(DB_URL) TEST_CLICKHOUSE_URL=$(COPIES_URL) go test -count=1 ./internal/clickhouse ./internal/copier ./internal/query ./internal/bench

e2e: ## Test the dashboard in a browser. Needs a server with DEMO_DATA=1 and the same ADMIN_PASSWORD
	cd web && npm run e2e

check: ## Check formatting and types, and run the dashboard's unit tests. Needs npm ci in web/
	test -z "$$(gofmt -l .)"
	go vet ./...
	cd web && npm run check && npm test
