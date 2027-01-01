GO ?= go
DOCKER_COMPOSE ?= docker compose

BIN_DIR ?= bin
BINARY_NAME ?= holgut
IMAGE_NAME ?= holgut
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
	$(GO) test -race -count=100 ./...

.PHONY: bench
bench:
	$(GO) test -run '^$$' -bench 'History$$' -benchmem -p 1 ./internal/source ./internal/engine

.PHONY: test-integration
test-integration: integration-up
	HOLGUT_TEST_POSTGRES_DSN='$(POSTGRES_DSN)' $(GO) test -v ./test/integration -count=1

.PHONY: rehearse-recovery
rehearse-recovery:
	GO="$(GO)" bash scripts/rehearse-postgres-recovery.sh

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
	@if [ -x ./$(BIN_DIR)/golangci-lint ] && ./$(BIN_DIR)/golangci-lint version | grep -Eq 'version v?2\.'; then \
		./$(BIN_DIR)/golangci-lint run ./...; \
	elif command -v golangci-lint >/dev/null 2>&1 && golangci-lint version | grep -Eq 'version v?2\.'; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint v2 is not installed; installing latest into ./$(BIN_DIR)"; \
		mkdir -p ./$(BIN_DIR); \
		GOBIN="$$(pwd)/$(BIN_DIR)" $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest; \
		./$(BIN_DIR)/golangci-lint run ./...; \
	fi

.PHONY: docker-build
docker-build:
	docker build -t $(IMAGE_NAME):local .

.PHONY: ci
ci: lint test-race build docker-build

.PHONY: ci-integration
ci-integration: ci test-integration
