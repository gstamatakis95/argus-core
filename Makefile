# Argus core: one entry point. `make` lists the targets.
#
# The inner loop is `make bench`: change the code, run it, read what moved. It needs Go and nothing else: benchmarks
# and tests keep their data in memory. PG=1 runs the same thing on a scratch Postgres (Docker starts it).

SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# The scratch Postgres has a port of its own, so it never meets another database.
PG_URL ?= postgres://argus:argus@localhost:55432/argus?sslmode=disable
PG ?=
ifdef PG
DB := $(PG_URL)
NEEDS := db
else
DB := memory://
NEEDS :=
endif

# What to run: make bench S="saas temporal" ARGS="--all" NOTE="stricter merge rule"
S ?=
NOTE ?=
ARGS ?=
# Algorithms to compare, separated by spaces: make bench ALGO="resolution=:merge_name=0.8 resolution=:merge_name=0.9"
ALGO ?=
BUDGET ?= 1
PROSE = docs README.md AGENTS.md benchmarks/README.md
BENCH = go run ./benchmarks --db "$(DB)" --note "$(NOTE)" $(addprefix --algo ,$(ALGO))

# The checking tools, at the versions every machine uses. They go to .argus/bin, again whenever this file changes.
export PATH := $(CURDIR)/.argus/bin:$(PATH)
TOOLS := .argus/bin/ready
TOOL_MODULES := github.com/bufbuild/buf/cmd/buf@v1.76.0 \
	google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12 \
	connectrpc.com/connect/cmd/protoc-gen-connect-go@v1.21.1 \
	github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 \
	gotest.tools/gotestsum@v1.13.0

# REPORT=1 also writes junit.xml and cover.out, which GitHub sends to Datadog.
REPORT ?=
UNIT = $(if $(REPORT),gotestsum --junitfile junit.xml -- -coverprofile=cover.out,go test)

.PHONY: help bench bench-full bench-model bench-public bench-save bench-list bench-history db db-stop demo test race lint generated docs check full ui diagrams

help: ## List the targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z][a-z-]*:.*## / {printf "  \033[1m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo
	@echo '  S="saas review" picks suites, NOTE="..." names a run in the history, ARGS="..." passes flags (go run ./benchmarks -h)'

bench: $(NEEDS) ## Inner loop, about 5 seconds: the quick suites against the committed results
	@$(BENCH) --quick $(ARGS) $(S)

bench-full: $(NEEDS) ## Every offline suite and gate, about a minute
	@$(BENCH) $(ARGS) $(S)

bench-model: $(NEEDS) ## Read with the real model (costs money, at most BUDGET=1 dollars, kept answers are free)
	@$(BENCH) --quick --model --budget $(BUDGET) $(ARGS) $(S)

bench-public: $(NEEDS) ## Public benchmarks with the rules (downloads their data once)
	@$(BENCH) $(ARGS) $(or $(S),public)

bench-save: $(NEEDS) ## Full run, then make its results the committed ones (review the diff)
	@$(BENCH) --save $(ARGS) $(S)

bench-list: ## What each suite measures
	@go run ./benchmarks list

bench-history: ## The last runs on this machine
	@go run ./benchmarks history

db: ## Start the scratch Postgres (PG=1 does it for you)
	@pg_isready -q -d "$(PG_URL)" 2>/dev/null || docker compose --profile bench up -d --wait bench-db

db-stop: ## Stop the scratch Postgres and drop its data
	docker compose --profile bench rm -sf bench-db

demo: $(NEEDS) ## The workbench with the sample corpus on http://localhost:8080, gone when it stops
	ARGUS_DATABASE_URL="$(DB)" go run ./cmd/argus demo $(ARGS)

test: $(NEEDS) ## Every Go test (ARGS="-short" skips the long ones, P=./internal/review for one package)
	ARGUS_TEST_DATABASE_URL="$(if $(PG),$(DB))" go test $(ARGS) $(or $(P),./...)

race: $(NEEDS) ## Every Go test with the race detector
	ARGUS_TEST_DATABASE_URL="$(if $(PG),$(DB))" go test -race -timeout 30m $(ARGS) $(or $(P),./...)

$(TOOLS): Makefile
	for m in $(TOOL_MODULES); do GOBIN="$(CURDIR)/.argus/bin" go install "$$m"; done
	touch $@

lint: $(TOOLS) ## Vet, golangci-lint and the house rules
	go vet ./...
	golangci-lint run ./...
	go run ./tools/gostyle .

generated: $(TOOLS) ## The code made from proto/ and go.mod are current
	buf lint
	now() { git status --porcelain -- gen; git diff -- gen; }; before="$$(now)"; buf generate; \
	  [ "$$before" = "$$(now)" ] || { echo "gen/ was out of date. It is current now, commit it."; exit 1; }
	go mod tidy -diff

docs: ## The diagrams are current and the writing is plain
	go run ./tools/diagrams -check
	go run ./tools/prose $(PROSE)

diagrams: ## Draw the pictures of the docs again and check the writing
	go run ./tools/diagrams
	go run ./tools/prose $(PROSE)

check: generated lint docs ## The short check, a few minutes with nothing but Go: what GitHub runs on a pull request
	$(UNIT) -short ./...
	$(MAKE) bench

full: check ## Everything, before a merge: check, then Postgres, every benchmark, the browsers (needs Docker, psql, Node, Playwright)
	$(MAKE) race PG=1
	$(MAKE) bench-full PG=1
	$(MAKE) ui PG=1

ui: $(NEEDS) ## The browser suites (S="smoke graph" for some, needs Node and Playwright)
	UI_PG_URL="$(DB)" tools/ui-suites.sh $(S)
