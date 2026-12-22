# Argus core: one entry point. `make` lists the targets.
#
# The inner loop is `make bench`: change the code, run it, read what moved. It needs Go and Docker, nothing else.

SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# Scratch database for benchmarks and tests: in memory, on its own port, so it never touches the data of `make demo`.
DB ?= postgres://argus:argus@localhost:55432/argus?sslmode=disable

# What to run: make bench S="saas temporal" ARGS="--all" NOTE="stricter merge rule"
S ?=
NOTE ?=
ARGS ?=
BUDGET ?= 1
BENCH = go run ./benchmarks --db "$(DB)" --note "$(NOTE)"

.PHONY: help bench bench-full bench-model bench-public bench-save bench-list bench-history db db-stop demo test lint check ui

help: ## List the targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z][a-z-]*:.*## / {printf "  \033[1m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo
	@echo '  S="saas review" picks suites, NOTE="..." names a run in the history, ARGS="..." passes flags (go run ./benchmarks -h)'

bench: db ## Inner loop, seconds: the quick suites against the committed results
	@$(BENCH) --quick $(ARGS) $(S)

bench-full: db ## Every offline suite, all gates: run it before a pull request
	@$(BENCH) $(ARGS) $(S)

bench-model: db ## Read with the real model (costs money, at most BUDGET=1 dollars; asked answers are kept and free)
	@$(BENCH) --quick --model --budget $(BUDGET) $(ARGS) $(S)

bench-public: db ## Public benchmarks with the rules (downloads their data once)
	@$(BENCH) $(ARGS) $(or $(S),public)

bench-save: db ## Full run, then make its results the committed ones (review the diff)
	@$(BENCH) --save $(ARGS) $(S)

bench-list: ## What each suite measures
	@go run ./benchmarks list

bench-history: ## The last runs on this machine
	@go run ./benchmarks history

db: ## Start the scratch database (the bench and test targets do it for you)
	@pg_isready -q -d "$(DB)" 2>/dev/null || docker compose --profile bench up -d --wait bench-db

db-stop: ## Stop the scratch database and drop its data
	docker compose --profile bench rm -sf bench-db

demo: ## The workbench with the sample corpus on http://localhost:8080
	docker compose up -d --build

test: db ## Every Go test (ARGS="-short" skips the long ones, P=./internal/review for one package)
	ARGUS_TEST_DATABASE_URL="$(DB)" go test $(ARGS) $(or $(P),./...)

lint: ## Vet, golangci-lint and the house rules
	go vet ./...
	golangci-lint run ./...
	go run ./tools/gostyle .

check: lint test bench-full ## Everything to run before a pull request, except the browser suites

ui: db ## The browser suites (SUITES="smoke graph" for some; needs Node and Playwright)
	UI_PG_URL="$(DB)" tools/ui-suites.sh
