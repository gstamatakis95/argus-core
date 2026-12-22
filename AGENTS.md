# AGENTS.md

How to change argus-core without breaking it. [README.md](README.md) says what it is, and [docs/how-it-works.md](docs/how-it-works.md) explains it in pictures.

## Layout

| Path | What it holds |
| --- | --- |
| `cmd/argus/` | The binary: `serve`, `demo`, `mcp`, `migrate`, `reap` and `version` |
| `server/` | Core as a library: every domain behind one `http.Handler`. argus-platform builds its binary from it |
| `ports/` | The public seams a host plugs into: access, blob, documents, jobs, llmgateway, scope, search, secrets, telemetry |
| `proto/`, `gen/` | One protobuf package per domain, `argus.<domain>.v1`, and the code generated from it (`buf generate`) |
| `internal/<domain>/` | The domains: registry, reasoner, ingest, extraction, knowledge, review, search, ask, alerts, align, llmgateway, settings, namespaces, answertests, rules |
| `internal/rest/` | The REST routes the workbench uses, over the domains |
| `internal/algo/` | The registry of swappable algorithms and their parameters |
| `internal/kit/` | What every domain builds on: the database and queue interfaces with their Postgres and in-memory adapters, the bitemporal store, scope, migrations, settings, RPC, the job queue |
| `workbench/app/` | The workbench UI: plain ES modules, Preact with htm, vendored, no build step, built into the binary |
| `tests/ui/` | The 16 browser suites (`tools/ui-suites.sh`) |
| `contracts/` | The UI's OpenAPI, the agent tools, the source event schema, and `conformance/`, golden HTTP cases |
| `benchmarks/` | Everything that scores Argus: `evals/` (the gold-set, knowledge, temporal, review-order and alignment suites), `public/` (public benchmarks), `replay/` (kept model answers), `gold/` (gold sets), `results/` (committed results) |
| `data/samples/` | Sample files for the upload screens |
| `docs/` | Short guides with their diagrams. `docs/archive/` holds the old design notes, which are not kept up to date |
| `tools/` | The checks (`gostyle`, `prose`) and the diagrams (`diagrams`, drawn with `draw`) |

## Rules

- **Domains talk through their services.** A domain reads another's data only through that domain's service, never its tables.
- **Two layers.** `internal/ingest` stores documents, their text and passages and searches them (`internal/kit/docsearch`), and knows nothing of facts or models. Everything above reads documents through `ports/documents` only, so another document store can take its place. The linter refuses imports across the line in either direction.
- **Algorithms are chosen by name.** Each step that finds or maintains facts is a stage in `internal/algo` with one interface. Code that runs a step builds it from its stage, never from a constructor, and a new algorithm or parameter gets its row in [docs/algorithms.md](docs/algorithms.md).
- **Rules stand apart.** `internal/rules` keeps and runs the rules on graph changes. It reaches the graph only through `rules.Graph` and the world only through `action.Action`, and the linter refuses any other domain there. `internal/kit/flow` reads, checks and runs the files and knows no database and no network. A new action is one Go value in `internal/rules/builtin`, see [docs/automations.md](docs/automations.md#add-an-action).
- **Core never imports the platform**, and the platform imports only `server`, `ports/*` and `workbench`.
- **Every table carries `tenant` and `namespace`**, part of every primary key and unique constraint, with row-level security. Tables change only through a new goose migration in the domain's `migrations/`.
- **No LISTEN/NOTIFY and no Postgres triggers**, ever (`tools/gostyle` refuses both). Code that must react to a write is called by the code that writes. Another process finds the work with a cheap indexed read, as `jobs.Store.Due` does.
- **Go style** (`tools/gostyle` and golangci-lint check it): cyclomatic complexity of 15 at most, a comment at the top of every file and on every function, no comments inside function bodies, lines of 120 characters at most.
- **Every setting is documented.** A new `ARGUS_*` variable goes in [docs/configuration.md](docs/configuration.md) in the same change, or a test in `internal/kit/config` fails.
- **Contracts change on purpose.** Tests in `internal/rest` hold the service to `contracts/`. `ARGUS_UPDATE_CONTRACTS=1 go test ./internal/rest -run TestConformance` records the golden cases again, and the diff is the review.
- **Tests never call a model.** Every request that uses one takes a model and its parameters, and a namespace with models off must keep working.
- **Diagrams are Go functions** in `tools/diagrams`. `make diagrams` draws them, and refuses overlapping or overflowing text. Colour has a meaning, see [docs/README.md](docs/README.md#how-to-read-the-diagrams).
- **Docs are short and plain.** Say what a thing does for the reader first. When behaviour changes, change its guide in the same pull request.
- **No em dashes and no semicolons** in Markdown, comments and text on screen. `go run ./tools/prose .` finds them.
- **No secrets, account ids or personal e-mail addresses in the repository.** Credentials come from the environment.
- **Releases are tags.** `vX.Y.Z` builds the binaries into a GitHub release (`.github/workflows/release.yml`). argus-platform pins a commit or a tag in its own change.

## Checks (what CI runs)

`make check` runs the lint, the tests and the benchmarks with nothing but Go. `make bench` is the 5 second loop while you work, see [benchmarks/README.md](benchmarks/README.md). In full:

```bash
export ARGUS_TEST_DATABASE_URL="postgres://user@localhost:5432/argus_test"   # without it the tests run in memory
buf lint && buf generate                       # generated code is current
go vet ./... && golangci-lint run ./... && go run ./tools/gostyle .
go test -race ./...
UI_PG_URL=postgres://... tools/ui-suites.sh    # argus demo per suite: needs Go, psql, Node and Playwright (NODE_PATH)
go run ./tools/diagrams -check && go run ./tools/prose docs README.md AGENTS.md benchmarks/README.md
go run ./benchmarks                            # every offline suite against the committed results, about a minute
```
