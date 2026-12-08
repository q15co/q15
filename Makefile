SHELL := bash

GO ?= go
PODMAN_COMPOSE ?= podman-compose
PODMAN ?= podman
BIN_DIR ?= bin
COMPOSE_FILE ?= compose.yaml
COMPOSE_PROJECT_NAME ?= q15-local
COMPOSE_WAIT_TIMEOUT ?= 180
AGENT_MOD_DIR ?= systems/agent
Q15_BUILD_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || printf unknown)
Q15_BUILD_MODIFIED ?= $(shell if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then if test -n "$$(git status --porcelain)"; then printf true; else printf false; fi; else printf unknown; fi)
EXEC_MOD_DIR ?= systems/exec
PROXY_MOD_DIR ?= systems/proxy
WEB_MOD_DIR ?= systems/web
UI_DIR := $(WEB_MOD_DIR)/ui
PNPM = $(TOOLS_BIN_DIR)/pnpm
EXEC_CONTRACT_MOD_DIR ?= libs/exec-contract
PROXY_CONTRACT_MOD_DIR ?= libs/proxy-contract
CHAT_CONTRACT_MOD_DIR ?= libs/chat-contract
DECISION_MOD_DIR ?= libs/decision

TOOLS_BIN_DIR := $(CURDIR)/.tools/bin

export PATH := $(TOOLS_BIN_DIR):$(PATH)

LOCAL_COMPOSE = $(PODMAN_COMPOSE) -p $(COMPOSE_PROJECT_NAME) -f $(COMPOSE_FILE)

.DEFAULT_GOAL := build

.PHONY: all build build-agent build-q15 build-exec build-proxy build-web build-web-image test-web test-chat test-agent project-setup fmt lint lint-changed vulncheck test verify verify-ci hooks-install hooks-uninstall compose-secrets-init compose-up compose-down compose-logs compose-ps clean help protos protos-check ui-install ui-dev ui-build ui-lint ui-fix ui-test ui-test-coverage ui-e2e ui-clean ui-fixtures-check compose-check

all: build

build: build-agent build-q15 build-exec build-proxy build-web

build-agent:
	@mkdir -p $(BIN_DIR)
	cd $(AGENT_MOD_DIR) && $(GO) build -ldflags '-X github.com/q15co/q15/systems/agent/internal/buildinfo.commit=$(Q15_BUILD_COMMIT) -X github.com/q15co/q15/systems/agent/internal/buildinfo.modified=$(Q15_BUILD_MODIFIED)' -o ../../$(BIN_DIR)/q15-agent .

build-q15:
	@mkdir -p $(BIN_DIR)
	cd $(AGENT_MOD_DIR) && $(GO) build -o ../../$(BIN_DIR)/q15 ./cmd/q15

build-exec:
	@mkdir -p $(BIN_DIR)
	cd $(EXEC_MOD_DIR) && $(GO) build -o ../../$(BIN_DIR)/q15-exec .

build-proxy:
	@mkdir -p $(BIN_DIR)
	cd $(PROXY_MOD_DIR) && $(GO) build -o ../../$(BIN_DIR)/q15-proxy .

build-web: ui-build
	@mkdir -p $(BIN_DIR)
	cd $(WEB_MOD_DIR) && $(GO) build -o ../../$(BIN_DIR)/q15-web .

build-web-image:
	$(PODMAN) build -f containers/web.Containerfile -t q15-web:local .

test-web: project-setup
	cd $(WEB_MOD_DIR) && CGO_ENABLED=0 $(GO) test $(TEST_FLAGS) ./...

test-agent: project-setup
	cd $(AGENT_MOD_DIR) && CGO_ENABLED=0 $(GO) test $(TEST_FLAGS) ./...

test-chat: project-setup
	cd $(CHAT_CONTRACT_MOD_DIR) && CGO_ENABLED=0 $(GO) test $(TEST_FLAGS) ./...

.PHONY: ui-auth-test-server
ui-auth-test-server:
	cd $(WEB_MOD_DIR) && $(GO) run ./internal/auth/testserver

project-setup:
	./scripts/project-setup.sh

.PHONY: memory-generate memory-check
memory-generate: project-setup
	$(TOOLS_BIN_DIR)/sqlc generate

memory-check: project-setup
	$(TOOLS_BIN_DIR)/sqlc diff

.PHONY: test-history
test-history: project-setup
	cd $(AGENT_MOD_DIR) && CGO_ENABLED=0 $(GO) test $(TEST_FLAGS) ./internal/history/...

.PHONY: test-history-runtime
test-history-runtime: project-setup
	cd $(AGENT_MOD_DIR) && CGO_ENABLED=0 $(GO) test $(TEST_FLAGS) ./internal/app/...

.PHONY: test-history-postgres
test-history-postgres: project-setup
	PODMAN="$(PODMAN)" ./scripts/test-history-postgres.sh

.PHONY: test-sql
test-sql: project-setup
	./scripts/sql-tools-test.sh

fmt: project-setup
	FILES="$(FILES)" ./scripts/fmt.sh

test:
	./scripts/image-build-impact-test.sh
	$(MAKE) test-sql
	./scripts/check-ui-fixtures.sh
	./scripts/compose-contract-test.sh
	cd $(EXEC_CONTRACT_MOD_DIR) && CGO_ENABLED=0 $(GO) test ./...
	cd $(PROXY_CONTRACT_MOD_DIR) && CGO_ENABLED=0 $(GO) test ./...
	cd $(DECISION_MOD_DIR) && CGO_ENABLED=0 $(GO) test ./...
	$(MAKE) test-chat
	$(MAKE) test-agent
	cd $(EXEC_MOD_DIR) && CGO_ENABLED=0 $(GO) test ./...
	cd $(PROXY_MOD_DIR) && CGO_ENABLED=0 $(GO) test ./...
	$(MAKE) test-web

protos: project-setup
	buf generate

protos-check: project-setup
	buf generate
	git diff --exit-code -- libs/

lint: project-setup
	SKIP_TYPESCRIPT=1 ./scripts/lint-changed.sh --tracked
	./scripts/go-static-checks.sh
	./scripts/check-ui-fixtures.sh
	./scripts/check-install-key.sh

.PHONY: ui-assets
ui-assets:
	python3 scripts/sync-ui-brand.py

ui-install: project-setup
	./scripts/check-ui-tool-versions.sh
	cd $(UI_DIR) && $(PNPM) install --frozen-lockfile

ui-dev: ui-install
	cd $(UI_DIR) && $(PNPM) dev

ui-build: ui-install
	cd $(UI_DIR) && $(PNPM) build

ui-lint: ui-install
	cd $(UI_DIR) && $(PNPM) check

ui-fix: ui-install
	cd $(UI_DIR) && $(PNPM) exec vp check --fix
	cd $(UI_DIR) && $(PNPM) typecheck

ui-test: ui-install
	cd $(UI_DIR) && $(PNPM) test $(UI_TEST_ARGS)

.PHONY: ui-benchmark-build ui-benchmark-base-build ui-benchmark
ui-benchmark-build: ui-install
	cd $(UI_DIR) && $(PNPM) exec vp build benchmark --config benchmark/vite.config.ts

ui-benchmark: ui-benchmark-build
	cd $(UI_DIR) && $(PNPM) exec node benchmark/run.ts

ui-benchmark-base-build: project-setup
	cd $(BENCHMARK_UI_DIR) && $(PNPM) exec vp build benchmark --config benchmark/vite.config.ts

ui-test-coverage: ui-install
	cd $(UI_DIR) && $(PNPM) test:coverage $(UI_TEST_ARGS)

ui-e2e: ui-build
	cd $(UI_DIR) && $(PNPM) test:e2e

ui-fixtures-check:
	./scripts/check-ui-fixtures.sh

ui-clean:
	rm -rf $(WEB_MOD_DIR)/internal/assets/dist
	mkdir -p $(WEB_MOD_DIR)/internal/assets/dist
	touch $(WEB_MOD_DIR)/internal/assets/dist/.gitkeep

compose-check: project-setup
	./scripts/compose-contract-test.sh

lint-changed: project-setup
	FILES="$(FILES)" ./scripts/lint-changed.sh

vulncheck: project-setup
	./scripts/go-vulncheck.sh

verify: project-setup
	$(MAKE) protos-check
	$(MAKE) memory-check
	$(MAKE) lint
	$(MAKE) test

verify-ci: project-setup
	FILES="$(FILES)" ./scripts/lint-changed.sh
	./scripts/go-static-checks.sh

hooks-install:
	./scripts/install-hooks.sh

hooks-uninstall:
	./scripts/uninstall-hooks.sh

compose-secrets-init:
	@set -eu; \
	for example in deploy/compose/secrets/*.example deploy/compose/auth/*.example; do \
		target=$${example%.example}; \
		mkdir -p "$$(dirname "$$target")"; \
		if [ -f "$$target" ]; then \
			echo "kept $$target"; \
			continue; \
		fi; \
		cp "$$example" "$$target"; \
		echo "wrote $$target"; \
	done

compose-up:
	Q15_BUILD_COMMIT=$(Q15_BUILD_COMMIT) Q15_BUILD_MODIFIED=$(Q15_BUILD_MODIFIED) \
		$(LOCAL_COMPOSE) up --build --force-recreate -d --wait --wait-timeout $(COMPOSE_WAIT_TIMEOUT)

compose-down:
	$(LOCAL_COMPOSE) down --remove-orphans

compose-logs:
	$(LOCAL_COMPOSE) logs -f $(SERVICE)

compose-ps:
	$(LOCAL_COMPOSE) ps

clean:
	rm -rf $(BIN_DIR)
	$(GO) clean -cache -testcache

help:
	@echo "Available targets:"
	@echo "  build         Build q15-agent, q15, q15-exec, q15-proxy, and q15-web into ./bin"
	@echo "  build-agent   Build ./bin/q15-agent from $(AGENT_MOD_DIR)"
	@echo "  build-q15     Build ./bin/q15 from $(AGENT_MOD_DIR)/cmd/q15"
	@echo "  build-exec    Build ./bin/q15-exec from $(EXEC_MOD_DIR)"
	@echo "  build-proxy   Build ./bin/q15-proxy from $(PROXY_MOD_DIR)"
	@echo "  build-web     Build ./bin/q15-web from $(WEB_MOD_DIR)"
	@echo "  build-web-image  Build the local q15-web image (Corepack/pnpm UI, Go embedding)"
	@echo "  test-chat     Test chat contracts and sealed byte transport (optional TEST_FLAGS)"
	@echo "  test-agent    Test the agent (optional TEST_FLAGS)"
	@echo "  test-web      Test the browser tier (optional TEST_FLAGS)"
	@echo "  ui-install    Install the pinned browser dependencies with the frozen lockfile"
	@echo "  ui-assets     Regenerate web artwork from brand/svg (requires rsvg-convert)"
	@echo "  ui-dev        Start the Vite+ React development server"
	@echo "  ui-build      Build the PWA into the Go embedded bundle directory"
	@echo "  ui-lint       Check browser formatting, lint, and TypeScript with Oxc"
	@echo "  ui-fix        Apply safe browser format and lint fixes, then type-check"
	@echo "  ui-test       Run browser contract and UI tests"
	@echo "  ui-test-coverage  Measure browser test coverage and enforce thresholds"
	@echo "  ui-e2e        Run real browser tests against the compiled PWA"
	@echo "  ui-clean      Remove the bundle and restore dist/.gitkeep"
	@echo "  ui-fixtures-check  Check vendored browser fixtures and generated contract types"
	@echo "  compose-check Check the local Compose network and volume boundaries"
	@echo "  project-setup Install or refresh the pinned repo-local tooling under ./.tools"
	@echo "  fmt           Format tracked files (or FILES='a b' for an explicit subset)"
	@echo "  lint          Run full-repo file checks plus repo-wide Go static analysis"
	@echo "  lint-changed  Run fast changed-file checks (or FILES='a b' for an explicit subset)"
	@echo "  vulncheck     Check reachable Go code against the Go vulnerability database"
	@echo "  test          Run Go tests for exec/proxy/chat contracts + agent + exec + proxy + web"
	@echo "  protos        Regenerate protobuf stubs under libs/ from proto sources"
	@echo "  protos-check  Regenerate protobuf stubs and fail if they differ from tracked files"
	@echo "  verify        Run project-setup, protos-check, lint, and test"
	@echo "  verify-ci     Run changed-file checks plus repo-wide Go static analysis"
	@echo "  hooks-install Install the optional q15-managed pre-commit hook"
	@echo "  hooks-uninstall  Remove q15-managed or legacy generated git hooks"
	@echo "  compose-secrets-init  Seed ignored local Compose secret files from tracked examples"
	@echo "  compose-up    Build and start the local-development Podman Compose stack"
	@echo "  compose-down  Stop and remove the local-development Podman Compose stack"
	@echo "  compose-logs  Follow local-development Podman Compose logs (set SERVICE=q15-agent|q15-exec|q15-proxy|q15-tei|q15-qdrant)"
	@echo "  compose-ps    Show local-development Podman Compose service status"
	@echo "  clean         Remove ./bin and Go build/test caches"
	@echo ""
	@echo "Notes:"
	@echo "  - FILES accepts a space-separated file list and is shared by hooks, agents, and CI"
	@echo "  - repo-local tools live under ./.tools and are the source of truth for linting"
	@echo "  - compose-* targets use the root ./compose.yaml local-development stack"
	@echo "  - compose uses tracked YAML config examples plus ignored local secret files under ./deploy/compose"
	@echo "  - q15-auth is the interactive bootstrap tool for generating auth.json outside the runtime containers"
