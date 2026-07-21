GO ?= go
DOCKER_COMPOSE ?= docker compose

BIN_DIR ?= bin
BINARY_NAME ?= holgut
POSTGRES_DSN ?= postgres://holgut:holgut@localhost:15432/holgut?sslmode=disable

INTEGRATION_COMPOSE := test/integration/compose.yaml

.PHONY: build
build:
	$(GO) build -trimpath -o ./$(BIN_DIR)/$(BINARY_NAME) ./cmd/holgut

.PHONY: clean
clean:
	rm -rf ./$(BIN_DIR)

.PHONY: test
test:
	$(GO) test ./...

.PHONY: test-race
test-race:
	$(GO) test -race ./...

.PHONY: test-integration
test-integration: integration-up
	HOLGUT_TEST_POSTGRES_DSN='$(POSTGRES_DSN)' $(GO) test -v ./test/integration -count=1

.PHONY: integration-up
integration-up:
	$(DOCKER_COMPOSE) -f $(INTEGRATION_COMPOSE) up -d
	@for i in $$(seq 1 30); do \
		if $(DOCKER_COMPOSE) -f $(INTEGRATION_COMPOSE) exec -T postgres \
			pg_isready -U holgut -d holgut >/dev/null 2>&1; then \
			exit 0; \
		fi; \
		sleep 1; \
	done; \
	$(DOCKER_COMPOSE) -f $(INTEGRATION_COMPOSE) logs postgres; \
	echo "PostgreSQL did not become ready in time"; \
	exit 1

.PHONY: integration-down
integration-down:
	$(DOCKER_COMPOSE) -f $(INTEGRATION_COMPOSE) down -v

.PHONY: lint
lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint is not installed; skipping lint"; \
	fi

.PHONY: ci
ci: test build

.PHONY: ci-integration
ci-integration: test build test-integration
