# AGENTS.md

How to change argus-knowledge-base without breaking it. [README.md](README.md) says what it is, and [docs/pages/how-it-works.html](docs/pages/how-it-works.html) explains it in pictures.

## Layout

| Path | What it holds |
| --- | --- |
| `cmd/argus/` | The binary: `serve`, `demo`, `load`, `mcp`, `access`, `migrate` and `version` |
| `server/` | Core as a library: every domain behind one `http.Handler`. argus-platform builds its binary from it |
| `ports/` | The public seams a host plugs into: access, blob, documents (and dated entries), identity, jobs, llmgateway, operations, porttest (the questions every implementation answers), rerank, scope, search, secrets, stream, telemetry |
| `ports/search/postgres/` | The search index in Postgres: its full text search with BM25 over word counts of our own, and pgvector. It may use only what a rented Postgres has too. The index in memory (`internal/kit/docs`) is for `memory://` |
| `ports/stream/kafka/` | Reads a topic of Kafka as a stream of entries, the one place that uses a Kafka library |
| `prompts/` | Every text that a model is sent, one file each, and what reads them ([prompts/README.md](prompts/README.md)) |
| `proto/`, `gen/` | One protobuf package per domain, `argus.<domain>.v1`, and the code generated from it (`buf generate`) |
| `internal/ontology/` | Classes, properties and their versions (`registry`), what follows from them (`reasoner`) |
| `internal/documents/` | What comes in (`ingest`), and how it is put in order (`records`, `clusters`, `taxonomies`) |
| `internal/knowledge/` | Facts with their evidence and history, how they are read out of documents (`extraction`) and corrected (`review`) |
| `internal/answers/` | `search`, `ask`, live documents (`livedocs`) and answer tests (`answertests`) |
| `internal/automation/` | `alerts` for people, and `rules` that act on changes |
| `internal/people/` | People, agents, teams, roles, tokens and workspaces, and the one check of what somebody may do ([docs/pages/people-and-access.html](docs/pages/people-and-access.html)) |
| `internal/namespaces/` | The namespaces of a workspace, their clones and settings |
| `internal/llmgateway/` | The one way to a model: providers, limits and spending |
| `internal/core/` | Every domain in one process: opens them over one database, wires their ports, and holds what needs several of them (jobs, agent tools, the graph as RDF, clones, samples, `argus load` and streams) |
| `internal/rest/` | The calls that need several domains, over `internal/core`, what happens around every call, and the few routes for files. There is no REST API: add a call to the service of the domain, never a route |
| `internal/operations/` | What agents can do over MCP besides the agent tools (`catalogue.json` names every call and every route for files), and the guides at `/docs` of the running program |
| `internal/demo/` | The sample data of `argus demo` |
| `internal/kit/` | What every domain builds on: the database and queue with their Postgres and in-memory adapters, the bitemporal store, algorithms by name, scope, migrations, settings, RPC |
| `workbench/app/` | The workbench UI: plain ES modules, Preact with htm, vendored, no build step, built into the binary |
| `tests/ui/` | The browser suites (`tools/ui-suites.sh`), which use every control of the workbench |
| `benchmarks/` | Everything that scores Argus: `evals/` (the gold-set, knowledge, temporal and review-order suites), `agents/` (an agent doing everyday jobs over MCP), `public/` (public benchmarks), `locomo/` (argus reads long conversations and answers questions about them), `replay/` (kept model answers), `gold/` (gold sets), `results/` (committed results) |
| `plugins/`, `.claude-plugin/` | The plugin for Claude Code with the skill that teaches an agent to use Argus and the commands for people, and the list it is installed from |
| `data/samples/` | Sample files for the upload screens |
| `docs/` | The guides, one HTML file each in `docs/pages/`, with their diagrams and screenshots. `docs/site.json` is their menu |
| `site/` | The public site: the guides as pages, a landing page, and core in the browser as a live demo ([site/README.md](site/README.md)) |
| `tools/` | The checks (`gostyle`, `uistyle`, `prose`), the list of controls that no browser suite uses (`uicover`), the guides for agents on the public site (`llmstxt`), the files of a release (`release`), the diagrams (`diagrams`, drawn with `draw`) and the dashboards (`dashboards`) |
| `dashboards/` | Grafana for this machine: the compose file, and the dashboards that `tools/dashboards` writes |

## Rules

- **Domains carry the layout.** A folder in `internal/` is a domain, with a README that says what its words mean, which packages it has and what it may import. Code goes into the domain whose words it uses. A new domain needs a reason, and `make check` refuses one without a README.
- **Few files, large ones.** A package is one file named after it, or a few by topic, and a large file is fine. Do not start a file for a type or a helper. `tools/gostyle` refuses a file of fewer than 200 lines beside another one it fits in. Tests of a package are one file, `x_test.go`, and those that need its private names `x_inside_test.go`.
- **Domains talk through their services.** A domain reads another's data only through that domain's service, never its tables.
- **One way to refuse.** A domain refuses with an error of `internal/kit/fault`: `fault.Missing(id)`, `fault.Invalid("why")`, `fault.Conflict("what stands in the way")`. The kind decides the code of a call (`internal/kit/rpc`), the status of a route for files (`internal/rest`) and what an agent reads, so no domain picks a code. `tools/gostyle` checks it.
- **One table of calls.** A domain lists what it serves in `Calls()`, one entry for each procedure: its name, the right it takes and the function that answers, which takes the message and gives the message. `rpc.In` runs a function in the scope that the message names, `rpc.Signed` also says who asks, `rpc.On` opens a domain in that scope, and `rpc.Into` turns a value into the message by its JSON names. `internal/rest` has such tables for the calls that need several domains. Write no handler type and no converter by hand. A test refuses a procedure of a contract that nobody serves.
- **A helper is written once.** Look in `internal/kit/basic` (numbers, lists, sets, loose JSON values), `textutil`, `bitemporal` (times) and `store` (rows) before you write one, and put a new one there when a second package needs it.
- **Two layers.** `internal/documents/ingest` stores documents, their text and passages and searches them (`internal/kit/docs`), and knows nothing of facts or models. Everything above reads documents through `ports/documents` only, so another document store can take its place. The linter refuses imports across the line in either direction.
- **Imports go down.** `cmd` and `server` use `rest`, `demo` and `core`. Those use the domains, the domains use `kit`, and those use only each other and `ports`. Any of them may use `prompts`, which uses nothing. A domain never imports `core` or `rest`, and only `internal/demo` reads the data of `benchmarks/`. The linter checks it.
- **Prompts are files.** Every text for a model is a file in `prompts/`, never a string in the code: `prompts.Text("ask/answer")` reads one, `prompts.Fill` puts values in its `{placeholders}`. Descriptions of agent tools are in the JSON file of their domain. A new prompt gets its line in [prompts/README.md](prompts/README.md). Tests there compare the code, the files and that list, and `tools/gostyle` looks for prompts in Go. Kept model answers are found by their prompt, so a changed word asks the model again.
- **Algorithms are chosen by name.** Each step that finds or maintains facts is a stage in `internal/kit/algo` with one interface. Code that runs a step builds it from its stage, never from a constructor, and a new algorithm or parameter gets its row in [docs/pages/algorithms.html](docs/pages/algorithms.html). That page also explains how each algorithm works, so change it with the code.
- **Rules stand apart.** `internal/automation/rules` keeps and runs the rules on graph changes. It reaches the graph only through `rules.Graph` and the world only through `rules.Action`, and the linter refuses any other domain there. `internal/kit/flow` reads, checks and runs them and knows no database and no network. A new action is one Go value in `internal/automation/rules`, see [docs/pages/automations.html](docs/pages/automations.html#add-an-action).
- **Core never imports the platform**, and the platform imports only `server`, `ports/*` and `workbench`.
- **No vendor in core.** What belongs to one company's service, such as Datadog, lives in argus-platform and reaches core through a port. Core reports to `ports/telemetry`, and only `ports/telemetry/otlp` speaks the protocol of OpenTelemetry, without its libraries. A host adds a script of its own to the workbench page with `server.Options.Head`. The linter refuses the rest.
- **Every table carries `tenant` and `namespace`**, part of every primary key and unique constraint, with row-level security. The one exception is `internal/people`, whose rows belong to people and tenants: they carry the tenant, with row-level security too. The policy is forced, so it holds for the role of Argus as well, but for the few tables that one process reads for all tenants: the job queue (`internal/kit/jobs/postgres.go` says why), the scopes that search serves, the grants that a host follows, and who somebody is before they chose a workspace. Code that reads those names the tenant itself, and `TestTheWall` in `server` holds the list. The first file of a domain's `migrations/`, `00100_*.sql`, shows every table of the domain. `kv`, `versions` and `blobs` come from the store, where the tables of the domain need them.
- **Tables change only through a new numbered file**, in plain SQL. A file on `main` never changes, not even a comment, and a test holds it to `internal/core/testdata/migrations.sum`. Its first line is `-- additive: <why older versions can go on>`, or it is one way and stops them. [How to change the tables](docs/pages/upgrades.html#change-the-tables) has the steps. `internal/kit/db/pg/pg.go` runs all that is missing in one transaction, and brings a database of v0.3.0 over.
- **Copies carry their format.** What Argus can make again from the database, such as search documents (`search.Format`) and copies of the ontology (`snapshotFormat`), has a number that is raised when its form changes, and needs no migration.
- **No LISTEN/NOTIFY and no Postgres triggers**, ever (`tools/gostyle` refuses both). Code that must react to a write is called by the code that writes. Another process finds the work with a cheap indexed read, as `jobs.Store.Due` does.
- **Every feature reports what it does.** Wrap each step of a feature in `telemetry.Work`, each client of another service in `telemetry.Client`, and log with the context (`slog.InfoContext`). A new metric gets its entry in `ports/telemetry/telemetry.go` and a panel in `tools/dashboards/main.go`. `make check` refuses what is missing, see [docs/pages/telemetry.html](docs/pages/telemetry.html#a-new-feature-reports-too).
- **Go style** (`tools/gostyle` and golangci-lint check it): cyclomatic complexity of 14 at most, a comment at the top of every file and on every function, no comments inside function bodies, lines of 120 characters at most.
- **UI style** (`tools/uistyle` and the browser suite `screens` check it): a screen serves one of the five jobs in [docs/pages/design.html](docs/pages/design.html), stands in `workbench/app/js/screens.js`, and is built from `parts.js` and `ui.js`. What can be undone happens at once and offers Undo, the rest asks with `askFirst`. A call offers Undo when its operation has `tries` in the catalogue. Every new button, field, link and key is used in a suite of `tests/ui`, else `make ui` fails ([how](docs/pages/design.html#test-what-a-person-does)).
- **No new environment variables.** `ARGUS_DATABASE_URL` is the only one, and only `internal/kit/config` reads it. A credential that people enter goes into the secret store (`ports/secrets`), one of the operator into a file that a setting `..._file` names. Scripts and tools take options. Before you add a setting, try a good constant. When people do need to choose, add a field to `config.Config`, hand it down through the options, and show it in the file of [docs/pages/configuration.html](docs/pages/configuration.html). A setting that a namespace may want to change goes into `proto/argus/settings/v1` instead. Tests in `internal/kit/config` check all three.
- **Agents reach everything.** A new route or call gets its entry in `internal/operations/catalogue.json`, else a test in `internal/rest` fails. The entry is an operation with a name and a sentence, the operation that does the `same`, or the reason why it is `left_out`. One that changes something has `tries` when all of its writes go to the stores of core, so that it can be tried and undone, else `undo` says in a sentence how to take it back. An operation runs as a normal request with the caller's own credentials, so it needs no check of its own. A host adds its own with `server.Options.Operations`.
- **Tests never call a model.** Every request that uses one takes a model and its parameters, and a namespace with models off must keep working.
- **A new feature has something to show.** Give it data in the first sample (`internal/core/data/artemis.yaml`) and a stop in its tour, or a reason under `elsewhere`, else a test in `internal/core` fails. The texts in a sample are real and may be passed on. Only its team is made up.
- **Diagrams are Go functions** in `tools/diagrams`. Each is drawn twice, wide and for a phone, and a page shows both with a `<picture>`. `make diagrams` draws them, and refuses overlapping or overflowing text and a phone version that says less. Colour has a meaning, see [the legend](docs/pages/index.html#how-to-read-the-diagrams). They look like the workbench: `Steps` for what happens one after the other, `amounts` where there are numbers, boxes for the rest. The pages under Getting Started keep plain ones, with few boxes and few words. Where a screen of the workbench shows the same, take its picture and draw nothing.
- **Docs are short and plain.** Say what a thing does for the reader first. When behaviour changes, change its guide in the same pull request. A guide is HTML in `docs/pages/`, never Markdown ([how to write one](site/README.md#change-a-guide)), and a new one gets a line in `docs/site.json`, the menu.
- **No em dashes and no semicolons** in guides, Markdown, comments and text on screen, and none in JavaScript, TypeScript or shell scripts, where a new line does the same. Go, SQL, CSS and Protocol Buffers keep the ones their grammar needs. `go run ./tools/prose .` finds the rest.
- **No secrets, account ids or personal e-mail addresses in the repository.** Credentials are entered in the workbench or stand in files of their own, see [docs/pages/configuration.html](docs/pages/configuration.html#keys-and-passwords).
- **Agents are users.** A new or renamed agent tool goes into the skill in `plugins/argus-knowledge-base` when agents should reach for it, and `make bench S=agents` shows whether they still get their work done, and at how many tokens.
- **Releases are tags**, see [Releases](#releases). argus-platform pins a commit or a tag in its own change.

## Checks

GitHub Actions is for one short check per pull request. Everything heavy runs on your machine, before the merge.

| Command | When | What it runs | Needs |
| --- | --- | --- | --- |
| `make bench` | while you work | the quick benchmarks, in seconds ([benchmarks/README.md](benchmarks/README.md)) | Go |
| `make check` | before every push | generated code, lint, docs, the tests in memory, the quick benchmarks | Go |
| `make full` | once, on the latest `main`, before you merge | `make check`, then every test on Postgres with the race detector, every benchmark, the browser suites, the site | also Docker, psql, Node, pnpm, Playwright (`NODE_PATH`), bash 4 or later |

- **Push once, when `make check` passes.** Every push to a pull request starts a run on GitHub, so collect your changes first. Do not use a push to find out whether something works.
- **Say in the pull request which command passed**, and on which commit of `main`.
- **Nothing runs after a merge.** If `main` moved in a way that touches your change, merge it into your branch and run `make full` again.
- **No new workflow, trigger or job that starts by itself.** Add the check to `make check` when it takes seconds, else to `make full`.
- A person can start `full.yml` on GitHub (`gh workflow run full.yml --ref <branch>`) when no machine is at hand. `make db-stop` removes the scratch Postgres.

## Releases

A tag is for good: the Go module proxy keeps every version it ever served. So a person decides on each one.

[What a version number promises](docs/pages/upgrades.html#what-a-version-number-promises) decides the number: the last one only when `argus migrate --check` against the release before says `"one_way": false` and nothing breaks. A test refuses a number that is too low for its migrations.

1. Rename the section `Next` of [CHANGELOG.md](CHANGELOG.md) to `vX.Y.Z`. Its part `### Upgrading` says what a person has to do and whether there is a way back. The release tool refuses notes without it.
2. Run `make keep-database VERSION=vX.Y.Z`. It writes the database of this version to `server/testdata/`, and every later version is tested with it. Merge both in one pull request.
3. On that commit of `main`, with nothing changed, run `make full` and then `make release VERSION=vX.Y.Z`. It writes the archives for Linux and macOS, `checksums.txt` and the notes to `dist/`, and publishes nothing. The files are the same on every machine, because it builds with the Go version of `go.mod`, which Go downloads by itself. Each archive has the licences of everything in the binary, and a module without one stops the build.
4. Push the tag. `.github/workflows/release.yml` makes the same files and the GitHub release. While GitHub Actions does not run, do it by hand:

   ```bash
   gh release create vX.Y.Z dist/vX.Y.Z/* --verify-tag --title "argus-knowledge-base vX.Y.Z" --notes-file dist/vX.Y.Z.md
   ```
