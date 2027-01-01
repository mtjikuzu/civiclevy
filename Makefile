.PHONY: build test cover lint demo demo-down

build:
	go build -o civiclevy ./cmd/civiclevy

# A test may open several module, worker and reporting pools. Bound both
# layers of Go concurrency on a stock 100-connection PostgreSQL server.
TEST_PARALLELISM = -p 1 -parallel 2

test:
	go test $(TEST_PARALLELISM) ./...

cover:
	go test $(TEST_PARALLELISM) -coverprofile=coverage.out ./...

lint:
	golangci-lint run

# One-command local demo: PostgreSQL and the service in Docker with synthetic
# principals, then a guided walkthrough of the real HTTP API. For local
# evaluation only. Needs Docker with the compose plugin; nothing else.
DEMO_COMPOSE = docker compose -f demo/compose.yaml
CIVICLEVY_DEMO_PORT ?= 8080
export CIVICLEVY_DEMO_PORT

demo:
	$(DEMO_COMPOSE) down --volumes --remove-orphans
	$(DEMO_COMPOSE) up --build --detach --wait
	$(DEMO_COMPOSE) exec -T civiclevy civiclevy-demo walkthrough || { $(DEMO_COMPOSE) logs --tail=60 civiclevy; exit 1; }
	@echo
	@echo "The demo service is still running at http://localhost:$(CIVICLEVY_DEMO_PORT) with its demo clock at 5 January 2027."
	@echo "Try: curl -H 'X-Synthetic-Principal: applicant-1' http://localhost:$(CIVICLEVY_DEMO_PORT)/api/v1/profile"
	@echo "Stop and delete it with: make demo-down"

demo-down:
	$(DEMO_COMPOSE) down --volumes --remove-orphans
