.DEFAULT_GOAL := help

SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c

GO ?= go
BASH ?= bash
DOCKER ?= docker

BIN_DIR ?= bin
BINARY ?= $(BIN_DIR)/lambdad
DEV_DIR ?= .dev
DEV_PID_FILE ?= $(DEV_DIR)/lambdad.pid
DEV_LOG_FILE ?= $(DEV_DIR)/lambdad.log

AWS_ACCESS_KEY_ID ?= test
AWS_SECRET_ACCESS_KEY ?= test
AWS_SESSION_TOKEN ?=
AWS_REGION ?= us-east-1

LAMBDA_HOST ?= 127.0.0.1
LAMBDA_PORT ?= 3002
LAMBDA_ENDPOINT ?= http://$(LAMBDA_HOST):$(LAMBDA_PORT)
LAMBDA_DB_PATH ?= lambda.db
LAMBDA_SQLITE_DSN ?= file:$(LAMBDA_DB_PATH)?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)
LAMBDA_SAM_ENDPOINT ?= http://127.0.0.1:3001
LAMBDA_SQS_ENDPOINT ?= http://127.0.0.1:9324
LAMBDA_STATIC_CONFIG ?=
LAMBDA_SAM_TEMPLATE ?=

DOCKER_IMAGE ?= emulator-aws-lambda:local
DOCKER_CONTAINER ?= emulator-aws-lambda
DOCKER_VOLUME ?= emulator-aws-lambda-data
DOCKER_COMPOSE_FILE ?= compose.yaml
DOCKER_HOST_PORT ?= 3002
DOCKER_ENDPOINT ?= http://127.0.0.1:$(DOCKER_HOST_PORT)
COMPOSE ?= $(DOCKER) compose -f $(DOCKER_COMPOSE_FILE)

GOFMT_DIRS := cmd internal tests

.PHONY: help build run test test-integration test-cli fmt lint tidy clean ci dev-up dev-down docker-build docker-run docker-stop docker-logs docker-compose-up docker-compose-down docker-compose-logs docker-clean fmt-check tidy-check

help: ## Show available targets
	@awk 'BEGIN {FS = ":.*## "; print "Targets:"} /^[a-zA-Z0-9_.-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build ./bin/lambdad
	@mkdir -p "$(BIN_DIR)"
	$(GO) build -o "$(BINARY)" ./cmd/lambdad

run: ## Run lambdad locally in the foreground
	LAMBDA_LISTEN_ADDR="$(LAMBDA_HOST):$(LAMBDA_PORT)" \
	LAMBDA_PUBLIC_BASE_URL="$(LAMBDA_ENDPOINT)" \
	LAMBDA_REGION="$(AWS_REGION)" \
	LAMBDA_ALLOWED_REGIONS="$(AWS_REGION)" \
	LAMBDA_SQLITE_DSN="$(LAMBDA_SQLITE_DSN)" \
	LAMBDA_DEFAULT_ACCESS_KEY_ID="$(AWS_ACCESS_KEY_ID)" \
	LAMBDA_DEFAULT_SECRET_ACCESS_KEY="$(AWS_SECRET_ACCESS_KEY)" \
	LAMBDA_DEFAULT_SESSION_TOKEN="$(AWS_SESSION_TOKEN)" \
	LAMBDA_SAM_ENDPOINT="$(LAMBDA_SAM_ENDPOINT)" \
	LAMBDA_SQS_ENDPOINT="$(LAMBDA_SQS_ENDPOINT)" \
	LAMBDA_STATIC_CONFIG="$(LAMBDA_STATIC_CONFIG)" \
	LAMBDA_SAM_TEMPLATE="$(LAMBDA_SAM_TEMPLATE)" \
	$(GO) run ./cmd/lambdad

test: ## Run all Go tests
	$(GO) test ./...

test-integration: ## Run process-level integration tests
	$(GO) test ./internal/tests

test-cli: ## Run the AWS CLI smoke workflow against a running lambdad + sqsd
	AWS_ACCESS_KEY_ID="$(AWS_ACCESS_KEY_ID)" \
	AWS_SECRET_ACCESS_KEY="$(AWS_SECRET_ACCESS_KEY)" \
	AWS_SESSION_TOKEN="$(AWS_SESSION_TOKEN)" \
	AWS_REGION="$(AWS_REGION)" \
	LAMBDA_ENDPOINT="$(LAMBDA_ENDPOINT)" \
	SQS_ENDPOINT="$(LAMBDA_SQS_ENDPOINT)" \
	./tests/aws_cli_integration.sh

fmt: ## Format Go sources with gofmt
	@find $(GOFMT_DIRS) -type f -name '*.go' -print0 | xargs -0 gofmt -w

lint: ## Run minimal lint checks
	$(GO) vet ./...
	$(BASH) -n ./tests/aws_cli_integration.sh

tidy: ## Run go mod tidy
	$(GO) mod tidy

clean: ## Remove built artifacts and local dev state
	-@$(MAKE) dev-down >/dev/null 2>&1 || true
	rm -rf "$(BIN_DIR)" "$(DEV_DIR)"
	rm -f lambda.db lambda.db-shm lambda.db-wal

ci: ## Run formatting checks, lint, and tests
	$(MAKE) fmt-check
	$(MAKE) tidy-check
	$(MAKE) lint
	$(MAKE) test

dev-up: build ## Start lambdad in the background for local development
	@mkdir -p "$(DEV_DIR)"
	@if [[ -f "$(DEV_PID_FILE)" ]] && kill -0 "$$(cat "$(DEV_PID_FILE)")" 2>/dev/null; then \
		echo "lambdad already running with pid $$(cat "$(DEV_PID_FILE)")"; \
		exit 0; \
	fi
	@env \
		LAMBDA_LISTEN_ADDR="$(LAMBDA_HOST):$(LAMBDA_PORT)" \
		LAMBDA_PUBLIC_BASE_URL="$(LAMBDA_ENDPOINT)" \
		LAMBDA_REGION="$(AWS_REGION)" \
		LAMBDA_ALLOWED_REGIONS="$(AWS_REGION)" \
		LAMBDA_SQLITE_DSN="$(LAMBDA_SQLITE_DSN)" \
		LAMBDA_DEFAULT_ACCESS_KEY_ID="$(AWS_ACCESS_KEY_ID)" \
		LAMBDA_DEFAULT_SECRET_ACCESS_KEY="$(AWS_SECRET_ACCESS_KEY)" \
		LAMBDA_DEFAULT_SESSION_TOKEN="$(AWS_SESSION_TOKEN)" \
		LAMBDA_SAM_ENDPOINT="$(LAMBDA_SAM_ENDPOINT)" \
		LAMBDA_SQS_ENDPOINT="$(LAMBDA_SQS_ENDPOINT)" \
		LAMBDA_STATIC_CONFIG="$(LAMBDA_STATIC_CONFIG)" \
		LAMBDA_SAM_TEMPLATE="$(LAMBDA_SAM_TEMPLATE)" \
		"$(abspath $(BINARY))" >"$(DEV_LOG_FILE)" 2>&1 < /dev/null & \
		echo "$$!" >"$(DEV_PID_FILE)"
	@sleep 1
	@if ! kill -0 "$$(cat "$(DEV_PID_FILE)")" 2>/dev/null; then \
		echo "lambdad failed to start; see $(DEV_LOG_FILE)"; \
		rm -f "$(DEV_PID_FILE)"; \
		exit 1; \
	fi
	@echo "lambdad started on $(LAMBDA_ENDPOINT) with pid $$(cat "$(DEV_PID_FILE)")"
	@echo "logs: $(DEV_LOG_FILE)"

dev-down: ## Stop the background dev server started by make dev-up
	@if [[ -f "$(DEV_PID_FILE)" ]] && kill -0 "$$(cat "$(DEV_PID_FILE)")" 2>/dev/null; then \
		kill "$$(cat "$(DEV_PID_FILE)")"; \
		wait "$$(cat "$(DEV_PID_FILE)")" 2>/dev/null || true; \
		rm -f "$(DEV_PID_FILE)"; \
		echo "lambdad stopped"; \
	else \
		rm -f "$(DEV_PID_FILE)"; \
		echo "lambdad is not running"; \
	fi

docker-build: ## Build the container image
	$(DOCKER) build -t "$(DOCKER_IMAGE)" .

docker-run: docker-build ## Run the containerized lambdad service in the background
	-@$(DOCKER) rm -f "$(DOCKER_CONTAINER)" >/dev/null 2>&1 || true
	@$(DOCKER) volume create "$(DOCKER_VOLUME)" >/dev/null
	$(DOCKER) run -d --name "$(DOCKER_CONTAINER)" \
		-p "$(DOCKER_HOST_PORT):3002" \
		-v "$(DOCKER_VOLUME)":/var/lib/lambdad \
		-e LAMBDA_LISTEN_ADDR="0.0.0.0:3002" \
		-e LAMBDA_PUBLIC_BASE_URL="$(DOCKER_ENDPOINT)" \
		-e LAMBDA_REGION="$(AWS_REGION)" \
		-e LAMBDA_ALLOWED_REGIONS="$(AWS_REGION)" \
		-e LAMBDA_ACCOUNT_ID="000000000000" \
		-e LAMBDA_SQLITE_PATH="/var/lib/lambdad/lambda.db" \
		-e LAMBDA_AUTH_MODE="strict" \
		-e LAMBDA_DEFAULT_ACCESS_KEY_ID="$(AWS_ACCESS_KEY_ID)" \
		-e LAMBDA_DEFAULT_SECRET_ACCESS_KEY="$(AWS_SECRET_ACCESS_KEY)" \
		-e LAMBDA_DEFAULT_SESSION_TOKEN="$(AWS_SESSION_TOKEN)" \
		-e LAMBDA_SAM_ENDPOINT="$(LAMBDA_SAM_ENDPOINT)" \
		-e LAMBDA_SQS_ENDPOINT="$(LAMBDA_SQS_ENDPOINT)" \
		-e LAMBDA_STATIC_CONFIG="$(LAMBDA_STATIC_CONFIG)" \
		-e LAMBDA_SAM_TEMPLATE="$(LAMBDA_SAM_TEMPLATE)" \
		"$(DOCKER_IMAGE)" >/dev/null
	@echo "lambdad container started at $(DOCKER_ENDPOINT)"

docker-stop: ## Stop and remove the container started by make docker-run
	-@$(DOCKER) rm -f "$(DOCKER_CONTAINER)" >/dev/null 2>&1 || true
	@echo "container removed: $(DOCKER_CONTAINER)"

docker-logs: ## Tail logs from the container started by make docker-run
	$(DOCKER) logs -f "$(DOCKER_CONTAINER)"

docker-compose-up: ## Build and start the compose stack in the background
	@$(DOCKER) volume create "$(DOCKER_VOLUME)" >/dev/null
	LAMBDA_PORT="$(DOCKER_HOST_PORT)" \
	DOCKER_IMAGE="$(DOCKER_IMAGE)" \
	DOCKER_VOLUME="$(DOCKER_VOLUME)" \
	AWS_REGION="$(AWS_REGION)" \
	AWS_ACCESS_KEY_ID="$(AWS_ACCESS_KEY_ID)" \
	AWS_SECRET_ACCESS_KEY="$(AWS_SECRET_ACCESS_KEY)" \
	AWS_SESSION_TOKEN="$(AWS_SESSION_TOKEN)" \
	LAMBDA_SAM_ENDPOINT="$(LAMBDA_SAM_ENDPOINT)" \
	LAMBDA_SQS_ENDPOINT="$(LAMBDA_SQS_ENDPOINT)" \
	LAMBDA_STATIC_CONFIG="$(LAMBDA_STATIC_CONFIG)" \
	LAMBDA_SAM_TEMPLATE="$(LAMBDA_SAM_TEMPLATE)" \
	$(COMPOSE) up -d --build

docker-compose-down: ## Stop and remove the compose stack
	LAMBDA_PORT="$(DOCKER_HOST_PORT)" DOCKER_IMAGE="$(DOCKER_IMAGE)" DOCKER_VOLUME="$(DOCKER_VOLUME)" $(COMPOSE) down --remove-orphans

docker-compose-logs: ## Tail logs from the compose-managed service
	LAMBDA_PORT="$(DOCKER_HOST_PORT)" DOCKER_IMAGE="$(DOCKER_IMAGE)" DOCKER_VOLUME="$(DOCKER_VOLUME)" $(COMPOSE) logs -f lambdad

docker-clean: ## Remove Docker artifacts and persisted volume
	-@$(MAKE) docker-stop >/dev/null 2>&1 || true
	-@LAMBDA_PORT="$(DOCKER_HOST_PORT)" DOCKER_IMAGE="$(DOCKER_IMAGE)" DOCKER_VOLUME="$(DOCKER_VOLUME)" $(COMPOSE) down -v --remove-orphans >/dev/null 2>&1 || true
	-@$(DOCKER) image rm "$(DOCKER_IMAGE)" >/dev/null 2>&1 || true
	-@$(DOCKER) volume rm "$(DOCKER_VOLUME)" >/dev/null 2>&1 || true
	@echo "docker artifacts cleaned"

fmt-check: ## Check that Go sources are formatted
	@unformatted="$$(find $(GOFMT_DIRS) -type f -name '*.go' -print0 | xargs -0 gofmt -l)"; \
	if [[ -n "$$unformatted" ]]; then \
		echo "The following files need gofmt:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

tidy-check: ## Check go.mod/go.sum are tidy
	@tmpdir="$$(mktemp -d)"; \
	cp go.mod go.sum "$$tmpdir"/; \
	$(GO) mod tidy >/dev/null 2>&1; \
	if ! cmp -s go.mod "$$tmpdir/go.mod" || ! cmp -s go.sum "$$tmpdir/go.sum"; then \
		echo "go.mod/go.sum are not tidy"; \
		rm -rf "$$tmpdir"; \
		exit 1; \
	fi; \
	rm -rf "$$tmpdir"
