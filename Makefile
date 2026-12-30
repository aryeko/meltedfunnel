DB_URL = postgres://meltedfunnel:meltedfunnel@127.0.0.1:5433/meltedfunnel
CLICKHOUSE_URL = clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001/meltedfunnel

COPIES = docker compose -f compose.yaml -f compose.copies.yaml
COPIES_URL = clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001,127.0.0.1:9002/meltedfunnel

EVENTS ?= 1000000
SEED ?= 1
export BENCH_USER := $(shell id -u):$(shell id -g)

.DEFAULT_GOAL := help
.PHONY: help demo up observe down web bench lab lab-compare lab-down load verify test cover test-copies e2e sdk check

help: ## List these commands
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / { printf "  make %-12s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

demo: export DEMO_DATA = 1
demo: export ADMIN_PASSWORD ?= melted-funnel
demo: up ## Start with a project of made-up data. The password is melted-funnel
	@echo "Open http://localhost:8000 and log in with: $$ADMIN_PASSWORD"

up: ## Start the server and both databases
	docker compose up -d --build

observe: ## Start them with Prometheus and Grafana
	docker compose --profile observability up -d --build

down: ## Stop everything, keeping the data
	docker compose --profile observability down

web: ## Build the dashboard's pages and the browser SDK, for a server that runs without Docker
	cd web && npm ci && npm run build
	cd sdk && npm ci && npm run build

bench: ## Run a benchmark: RUN=ingest, batch, queries, mixed, outage or failover. See bench/README.md
	EVENTS=$(EVENTS) SEED=$(SEED) REPLACE=$(REPLACE) LOGINS=$(LOGINS) bench/run.sh $(RUN)

lab: ## Replay a step on this machine: STEP=0 to 5. See docs/lab.md
	bench/lab.sh $(STEP)

lab-compare: ## Show the replayed steps side by side
	bench/lab.sh compare

lab-down: ## Remove the containers and data of the lab
	bench/lab.sh down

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

test: ## Run the tests, each in its own temporary database. ARGS goes to go test
	docker compose up -d --wait postgres clickhouse
	TEST_DATABASE_URL=$(DB_URL) TEST_CLICKHOUSE_URL=$(CLICKHOUSE_URL) go test -count=1 -race $(ARGS) ./...

COVER_MIN = 80
cover: ## Run test and test-copies, and fail if they run less than COVER_MIN % of the server's code
	$(MAKE) test ARGS="-coverpkg=./... -coverprofile=cover.out"
	$(MAKE) test-copies ARGS="-coverpkg=./... -covermode=atomic -coverprofile=cover-copies.out"
	@(cat cover.out; tail -n +2 cover-copies.out) | grep -vE '/bench/|test/' > cover-server.out
	@go tool cover -func=cover-server.out | awk '/^total:/ { print "The tests run " $$3 " of the server'"'"'s code. At least $(COVER_MIN)% is needed."; exit $$3 + 0 < $(COVER_MIN) }'

test-copies: ## Run the tests of ClickHouse with two servers. Stops meltedfunnel's server first. ARGS as for test
	$(COPIES) stop server
	$(COPIES) up -d --wait postgres clickhouse clickhouse-2
	TEST_DATABASE_URL=$(DB_URL) TEST_CLICKHOUSE_URL=$(COPIES_URL) go test -count=1 $(ARGS) ./internal/clickhouse ./internal/copier ./internal/query ./internal/bench

e2e: ## Test the dashboard in a browser. Needs a server with DEMO_DATA=1 and the same ADMIN_PASSWORD
	cd web && npm run e2e

sdk: ## Build the browser SDK and test it in Chromium, Firefox and WebKit. Needs npm ci in sdk/
	cd sdk && npm test

check: ## Check formatting, types and common mistakes, and run the dashboard's unit tests. Needs npm ci in web/ and sdk/
	test -z "$$(gofmt -l .)"
	go mod tidy -diff
	go vet ./...
	go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
	cd web && npm run check && npm test
	cd sdk && npm run check
