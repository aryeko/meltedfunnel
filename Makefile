DB_URL = postgres://meltedfunnel:meltedfunnel@127.0.0.1:5433/meltedfunnel

EVENTS ?= 1000000
SEED ?= 1

.PHONY: up observe down load verify test check

up: ## Start the server and Postgres
	docker compose up -d --build

observe: ## Start them with Prometheus and Grafana
	docker compose --profile observability up -d --build

down: ## Stop everything, keeping the data
	docker compose --profile observability down

load: up ## Load EVENTS benchmark events and check the answers. REPLACE=1 deletes all events first
	docker compose build bench
	docker compose run --rm bench load -events $(EVENTS) -seed $(SEED) $(if $(filter 1,$(REPLACE)),-replace)
	docker compose restart server
	$(MAKE) verify

verify: ## Check the server's answers for the loaded data
	docker compose run --rm bench verify

test: ## Run the tests, each in its own temporary database
	docker compose up -d --wait postgres
	TEST_DATABASE_URL=$(DB_URL) go test -race ./...

check: ## Check formatting and run vet
	test -z "$$(gofmt -l .)"
	go vet ./...
