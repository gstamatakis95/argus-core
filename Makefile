# Argus: one entry point. `make` lists the targets.
#
# The inner loop is `make bench`: change the code, run it, read what moved. It needs Go and nothing else: benchmarks
# and tests keep their data in memory. PG=1 runs the same thing on a scratch Postgres (Docker starts it).

SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# The scratch Postgres has a port of its own, so it never meets another database.
PG_URL ?= postgres://argus:argus@localhost:55432/argus?sslmode=disable
# So does the scratch OpenSearch, for the targets that search the way `argus serve` does.
OS_URL ?= opensearch+http://localhost:59201
PG ?=
ifdef PG
DB := $(PG_URL)
NEEDS := db
SERVES := db search
else
DB := memory://
NEEDS :=
SERVES :=
endif

# What to run: make bench S="saas temporal" ARGS="--all" NOTE="stricter merge rule"
S ?=
NOTE ?=
ARGS ?=
# Algorithms to compare, separated by spaces: make bench ALGO="resolution=:merge_name=0.8 resolution=:merge_name=0.9"
ALGO ?=
BUDGET ?= 1
# Every file git knows, so that build output is not read.
PROSE = $(shell git ls-files -co --exclude-standard | grep -vE '(^|/)(gen|vendor|testdata)/')
# A checkout of argus-platform, to put its guides on the site too: make site PLATFORM=../argus-platform
PLATFORM ?=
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

.PHONY: help bench bench-full bench-model bench-public bench-save bench-list bench-history db search db-stop dashboards demo test race lint generated docs check full ui diagrams site site-serve site-test release keep-database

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

search: ## Start the scratch OpenSearch (PG=1 does it for you where it is needed)
	@curl -fs "$(OS_URL:opensearch+%=%)" >/dev/null || docker compose --profile bench up -d --wait bench-search

db-stop: ## Stop the scratch Postgres and OpenSearch and drop their data
	docker compose --profile bench rm -sfv bench-db bench-search

dashboards: ## Grafana with the dashboards on http://localhost:3000, then: make demo PG=1 ARGS="--set telemetry=otlp"
	docker compose -f docker-compose.yml -f dashboards/compose.yml up -d --wait dashboards

demo: $(SERVES) ## The workbench with the sample corpus on http://localhost:8080, gone when it stops
	ARGUS_DATABASE_URL="$(DB)" go run ./cmd/argus demo $(if $(PG),--set "search_url=$(OS_URL)") $(ARGS)

test: $(SERVES) ## Every Go test (ARGS="-short" skips the long ones, P=./internal/knowledge/review for one package)
	ARGUS_TEST_DATABASE_URL="$(if $(PG),$(DB))" ARGUS_TEST_OS_URL="$(if $(PG),$(OS_URL))" go test $(ARGS) $(or $(P),./...)

race: $(SERVES) ## Every Go test with the race detector
	ARGUS_TEST_DATABASE_URL="$(if $(PG),$(DB))" ARGUS_TEST_OS_URL="$(if $(PG),$(OS_URL))" go test -race -timeout 30m $(ARGS) $(or $(P),./...)

$(TOOLS): Makefile
	for m in $(TOOL_MODULES); do GOBIN="$(CURDIR)/.argus/bin" go install "$$m"; done
	touch $@

lint: $(TOOLS) ## Vet, golangci-lint and the house rules
	go vet ./...
	golangci-lint run --allow-parallel-runners ./...
	go run ./tools/gostyle .
	go run ./tools/uistyle

generated: $(TOOLS) ## The code made from proto/ and go.mod are current
	buf lint
	now() { git status --porcelain -- gen; git diff -- gen; }; before="$$(now)"; buf generate; \
	  [ "$$before" = "$$(now)" ] || { echo "gen/ was out of date. It is current now, commit it."; exit 1; }
	go mod tidy -diff

docs: ## The diagrams and dashboards are current and the writing is plain
	go run ./tools/diagrams -check
	go run ./tools/dashboards -check
	@go run ./tools/prose $(PROSE)

diagrams: ## Draw the pictures of the docs and the dashboards again and check the writing
	go run ./tools/diagrams
	go run ./tools/dashboards
	@go run ./tools/prose $(PROSE)

pictures: ## Take the screenshots of the guides and the README again (P="workbench/entity" for one, needs Node and Playwright)
	node tests/ui/pictures/take.js $(P)

check: generated lint docs ## The short check, a few minutes with nothing but Go: what GitHub runs on a pull request
	$(UNIT) -short ./...
	$(MAKE) bench

full: check ## Everything, before a merge: check, then Postgres, every benchmark, the browsers (needs Docker, psql, Node, Playwright)
	$(MAKE) race PG=1
	$(MAKE) bench-full PG=1
	$(MAKE) ui PG=1
	$(MAKE) site site-test

ui: $(SERVES) ## The browser suites (S="smoke graph" for some, needs Node and Playwright)
	UI_PG_URL="$(DB)" $(if $(PG),UI_OS_URL="$(OS_URL)") tools/ui-suites.sh $(S)

site: ## The public site in site/dist: the guides, the landing page, the live demo (needs Node 22.23.4 or newer, and pnpm)
	cd site && pnpm install --frozen-lockfile
	cd site && ARGUS_PLATFORM="$(if $(PLATFORM),$(abspath $(PLATFORM)))" pnpm run build

site-serve: ## Show the built site on http://localhost:4321
	cd site && pnpm run preview

site-test: ## Use the built site in a browser: the guides, a phone, the live demo with a file (needs Playwright)
	cd site && pnpm run test

keep-database: db ## Keep the database of a release for the upgrade tests: make keep-database VERSION=v0.4.0 (needs pg_dump)
	ARGUS_TEST_DATABASE_URL="$(PG_URL)" go test ./server -count=1 -run TestKeepDatabase -args -keep "$(VERSION)"

release: ## The files of a release in dist/, from what is committed: make release VERSION=v0.3.0 (publishes nothing)
	GOTOOLCHAIN="go$$(go list -m -f '{{.GoVersion}}')" go run ./tools/release -version "$(VERSION)"
