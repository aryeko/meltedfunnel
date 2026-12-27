DB_URL = postgres://meltedfunnel:meltedfunnel@127.0.0.1:5433/meltedfunnel
CLICKHOUSE_URL = clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001/meltedfunnel

EVENTS ?= 1000000
SEED ?= 1
export BENCH_USER := $(shell id -u):$(shell id -g)

.PHONY: up observe down bench load verify test check

up: ## Start the server and both databases
	docker compose up -d --build

observe: ## Start them with Prometheus and Grafana
	docker compose --profile observability up -d --build

down: ## Stop everything, keeping the data
	docker compose --profile observability down

bench: ## Run a benchmark: RUN=ingest, batch, queries, mixed or outage. See bench/README.md
	EVENTS=$(EVENTS) SEED=$(SEED) REPLACE=$(REPLACE) bench/run.sh $(RUN)

load: up ## Load EVENTS benchmark events and check the answers. REPLACE=1 deletes all events first
	docker compose build bench
	mkdir -p bench/out
	docker compose stop server
	docker compose run --rm bench load -events $(EVENTS) -seed $(SEED) $(if $(filter 1,$(REPLACE)),-replace)
	docker compose up -d server
	$(MAKE) verify

verify: ## Check the server's answers for the loaded data
	docker compose run --rm bench verify

test: ## Run the tests, each in its own temporary database
	docker compose up -d --wait postgres clickhouse
	TEST_DATABASE_URL=$(DB_URL) TEST_CLICKHOUSE_URL=$(CLICKHOUSE_URL) go test -count=1 -race ./...

check: ## Check formatting and run vet
	test -z "$$(gofmt -l .)"
	go vet ./...
