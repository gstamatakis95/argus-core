# 23. Core in Go

Argus core was written in Python and moved to Go on 21 and 22 December 2026. George asked for it along with three things that go with it. First, core is split into domains that talk to each other only through protobuf contracts over gRPC. Second, the ontology registry becomes a Postgres-backed OWL and SHACL service. Third, everything that can move to Go does. The port had two phases. Phase 1 ported the behaviour of the time, unchanged. Phase 2 added the registry's reasoning on top: entailment, part-of questions such as "is A a component of B", explanations and why-not ([24, the reasoner](24-reasoner.md)).

This doc covers the foundations every domain builds on, the contracts, how the port was accepted, and [where the Python version is](#the-python-version).

## Domains

[![Diagram: The domains and how they talk](diagrams/23-go-port/01-domains.svg)](diagrams/23-go-port/01-domains.d2)

Each domain owns one protobuf package, `argus.<domain>.v1` under `proto/`, and one Postgres schema. A domain reads another's data only through that domain's service.

The gateway serves the REST paths and JSON the workbench uses (`contracts/ui-api.openapi.json`), so the browser UI does not change.

The binary is `argus`. One process runs every domain by default, and a deployment can run one domain per process instead. Calls inside one process skip the network: a generated Connect handler has the same methods as its client, so the caller holds the handler directly.

| Domain | What it owns |
| --- | --- |
| registry | the ontology model and its operations, change sets and semantic versions, diff, validation, every export format |
| ingest | uploads, documents, segments, chunks, PII map |
| extraction | discovery, population, the consensus passes, the heuristic and model backends |
| knowledge | entities, mentions, assertions, evidence, resolution, contradictions, summaries |
| review | review tags and items, team features, active learning |
| search | hybrid search and the index that follows the version log |
| ask | cited answers on both time axes and the MCP tools |
| alerts | watches, scans and alerts |
| align | alignment to schema.org and FIBO |
| evals, bench | the offline gates and the public benchmarks |
| llm | every model call, described below |
| workbench | the gateway and the static UI |

## The shared kit

Every domain is built on the same packages under `internal/kit`, as follows:

- **bitemporal**: valid time and transaction time, ported from `bitemporal.py` (points, intervals, Allen relations, normalising dates).
- **store**: the bitemporal store, ported from `store.py`. Every write also appends a version in the same transaction. A plain update is a correction. An update with an effective date ends the old version in the world and opens a new one. Reads under a view (`valid_at`, `tx_at`) are rebuilt from the versions table. Long text is hashed into a blobs table.
- **scope**: tenant and namespace. Every row carries both.
- **db**: one schema per domain, with goose migrations written as plain SQL files embedded in the binary and applied under an advisory lock. Every transaction sets `argus.tenant` and `argus.namespace`, and row-level security checks them (the `scope_wall` policy). A test connects as a plain role and checks that one tenant can neither read nor write another tenant's rows.
- **textutil**: ids, label normalising and the hashing embedder. Seeded ids come from a port of CPython's MT19937, so a seed gives the same ids in Go as in Python.
- **expr**: filter and order expressions that render to SQL or run on rows in memory.
- **rpc**: the server and the interceptor (next section).
- **jobs**: the work queue (below).

The ports under `ports/` are the seams where the platform plugs in its own adapters:

- **telemetry**: a closed metric catalogue, with sinks `none`, `log` and `memory`. Datadog registers from the platform.
- **blob**: document bytes, stored in a local folder by default. The platform registers S3.
- **llm**: every model call.
- **search**: where search documents live. Core keeps them in memory; the platform registers OpenSearch. `ports/search/searchtest` is the contract as tests, which core runs on its own index and an adapter runs on its engine.
- **access**: who calls and what they may do.
- **jobs** and **scope**: the work queue and the tenant and namespace, for code outside core.

## Embedding core

[![Diagram: Core inside a platform](diagrams/23-go-port/08-embedding.svg)](diagrams/23-go-port/08-embedding.d2)

The package `server` is core as a library. `argus serve` is this package with core's defaults, and argus-platform builds its own binary from it:

```go
srv, err := server.Open(ctx, server.Options{
    DatabaseURL: url,
    Index:       openSearch,      // ports/search
    Blobs:       bucket,          // ports/blob
    Scope:       scopeOfRequest,  // the verified tenant and the namespace
    Wrap:        checkAccess,     // around every route
})
err = srv.Serve(ctx, ":8000")
```

- **`Handler`** serves gRPC, gRPC-Web, Connect JSON, the REST API, the workbench, `/mcp`, `/healthz` and `/readyz` as one `http.Handler`. Every answer carries a request id, and `argus.http.*` is measured by route.
- **`/mcp`** serves the 22 agent tools over MCP (stateless streamable HTTP). `argus mcp` serves the same tools on standard input and output. Both use the official Go SDK.
- **`Relay`** follows the version log of every scope the database has served, so writes reach a shared index within about a second.
- **`Migrate`** applies every schema's migrations, and `Schemas` names the schemas.
- **`Queue`**, **`Work`** and **`ReadFile`** are the background work: the jobs table, core's own jobs, and reading a file inside someone else's job.

An index that several processes share also keeps each scope's state (`ports/search.Keeper`): the last version applied, the stamps of the sources and the schema, and the embedder. A new process continues from that state instead of building the index again. Processes take turns writing a scope through a Postgres advisory lock. If the index is lost, its state is lost with it, and the next refresh rebuilds it.

## One call

[![Diagram: One call between two domains](diagrams/23-go-port/02-one-call.svg)](diagrams/23-go-port/02-one-call.d2)

One interceptor wraps every call on both ends:

- The client side copies the context's scope into the `Argus-Tenant` and `Argus-Namespace` headers, and the request's settings overrides into `Argus-Settings`.
- The server side authenticates the caller through `ports/access`. Core uses `Local`, which trusts the machine it runs on. The platform plugs in its token check.
- A caller bound to a tenant cannot name another tenant.
- The server asks the `access.Authorizer` whether the caller may take the call's action on the tenant and namespace. Each domain registers an action per procedure: `ontology.read`, `ontology.edit`, `settings.manage` and so on, the names the platform's permission model uses. An unregistered procedure is checked under its own name. Core's default, `AllowAll`, allows every call, and the platform sets its own with `Server.Authorize`.
- The handler's context carries the principal and the scope.
- A request message may name a scope of its own. The interceptor checks it before the handler runs, for unary calls and for every message of a stream: it must be of the caller's tenant, and the authorizer is asked about that namespace. Parts left out are filled from the headers. A test walks every request in the contracts and fails when one could carry a scope the check does not reach.
- Every procedure is registered with the action the platform's permission model checks (`actions.go` in each domain).
- Every call is counted in `argus.rpc.requests` and timed in `argus.rpc.latency`.

ConnectRPC serves gRPC, gRPC-Web and Connect JSON from one handler, over HTTP/1.1 and cleartext HTTP/2.

## The LLM domain

[![Diagram: The LLM domain](diagrams/23-go-port/03-llm.svg)](diagrams/23-go-port/03-llm.d2)

George asked for a way to add any upstream provider later, not only Anthropic, Bedrock and OpenAI. The design he approved:

- **One contract**: `argus.llm.v1` offers generate, stream, embed and decide. Decide means choosing one of a fixed set of options. Tool calls and structured output go inside generate.
- **Typed Go adapters** are registered in code, one per provider and capability. They are not described in YAML or a template language. A provider that speaks plain JSON over HTTP is about 100 lines on the shared helper (`ports/llm/httpx.go`), which handles auth headers, JSON, and marking 429 and 5xx responses as transient with Retry-After.
- **Out-of-process plug-ins** cover providers in other languages. A plug-in serves `argus.llm.v1.ProviderService` over gRPC and states which capabilities it offers.
- **Hooks** run in order: before_request, after_response, on_tool_call and on_error. Built-in hooks record telemetry, retry with backoff and enforce the budget against a ledger. On the platform they also carry the per-tenant spend ledger, redaction and caching.
- **Routes** are plain settings. `ARGUS_LLM_ROUTES=generate=anthropic,bedrock;embed=bedrock;judge=anthropic` lists providers per capability or step, first choice first and the rest as fallbacks. The platform installs a route function per tenant.

### Choosing the model

George set two rules on 21 December 2026. Every request or API that may call a model takes the model and its settings as parameters, for example Opus with effort high. And every model choice has a good default that users and services can override.

- **What a request carries.** `argus.common.v1.ModelSpec` holds provider, model (an id or an alias such as fast, strong or judge), effort, max tokens, temperature, thinking budget and provider options. `argus.common.v1.Models` holds one spec for every step plus overrides per step.
- **Which requests take it.** The LLM domain's generate, embed and decide take a `ModelSpec`. Every request elsewhere that can lead to a model call takes `Models`: extraction runs and previews, ask, MCP tool calls, uploads and documents that start an extraction, the knowledge passes (write, merge candidates, contradictions, duplicates, summaries), search and similar (embeddings and reranking), evals and bench runs.
- **On the REST gateway**, the same parameters are `model`, `effort` and `models` (per step) in the query or the JSON body.
- **How a spec is resolved** (`ports/llm/models.go`). The layers apply in this order, and each later layer overrides the earlier ones field by field:
  1. the built-in defaults per step, which are the settings the Python backend was tuned and evaluated with (Haiku for extract and verify, Opus with high effort for the canonicalisation steps, Fable for judge);
  2. the deployment's `ARGUS_MODEL_<STEP>`, `ARGUS_EFFORT_<STEP>` and `ARGUS_PROVIDER_<STEP>`;
  3. the tenant's own settings, which the platform installs;
  4. the request's spec for every step;
  5. the request's spec for this step.

  A request that sets only effort keeps the default model. A spec that names a provider pins the call to that provider.
- **What the platform still checks.** It applies budgets and allowed-model lists per tenant in its before_request hook, so an override can never exceed what a tenant may spend.

## The job queue

[![Diagram: A job's life](diagrams/23-go-port/04-job-states.svg)](diagrams/23-go-port/04-job-states.d2)

Background work has no queue service. Postgres holds the queue: the `jobs` table in schema `argus_ops`. The bytes stay in blob storage, and a job holds their key.

The table is the one in argus-platform's `contracts/jobs.sql`, agreed with the platform on 21 December 2026, and the two must stay identical. Either side changes it only with a new numbered migration.

- **`claim_jobs`** takes work. It takes an advisory lock, returns expired leases to the queue, and then takes the oldest ready job of each tenant that is below its running cap, using `FOR UPDATE SKIP LOCKED`. One busy tenant cannot starve the others.
- **Running a job.** A heartbeat extends the lease every third of its length. If the lease is lost, the handler's context is cancelled.
- **Finishing.** `finish_job` changes the job only when the caller still holds the lease. A worker that lost its job therefore changes nothing.
- **Retries** wait 15 s × 2^(n−1), capped at one hour, plus up to 20% jitter. A job that runs out of attempts, or whose handler returns `jobs.Fatal(err)`, goes to `dead`.
- **Waking workers.** `NOTIFY argus_jobs` carries the job's kind. Workers also poll, so a lost notification costs at most one poll interval.
- **`argus reap`** returns expired leases, kills waiting jobs whose upload never completed, and deletes done jobs after `ARGUS_JOBS_KEEP_DONE_DAYS`.

## Code rules

George set these rules for the Go code:

- a function's cyclomatic complexity is at most 15;
- every function and method has a doc comment;
- every file starts with a comment;
- there are no comments inside function bodies;
- lines are at most 120 characters.

CI enforces them in two places. `.golangci.yml` covers complexity (`cyclop`, `gocyclo`), line length (`lll`), doc comments (`revive`), `gosec` and the formatters. `tools/gostyle` covers the rules golangci-lint cannot express: top comments, doc comments on unexported functions and no comments in bodies.

A file's top comment that is not the package doc is separated from `package` by a blank line. That keeps it from being read as the package doc.

## Retrieval for ask and search

George set the order on 21 December 2026: retrieval starts from Postgres and uses OpenSearch only where it is better. Postgres is the source of truth for both time axes, and OpenSearch ranks inside a subgraph that Postgres has already chosen.

[![Diagram: How ask and search retrieve](diagrams/23-go-port/06-retrieval.svg)](diagrams/23-go-port/06-retrieval.d2)

1. **Anchor in Postgres.** Find the entities the question names by id, name or alias, with trigram matching, within the tenant and namespace.
2. **Fall back to OpenSearch** only when nothing anchors, as with fuzzy or semantic questions. OpenSearch returns anchor ids and nothing else.
3. **Expand in Postgres** with bitemporal recursive CTEs at the question's time point on both axes, capping hops and fan-out.
4. **Rank in OpenSearch**: facts and passages are ranked by hybrid text and vector search, filtered to the ids of the expanded subgraph.
5. **Hydrate from Postgres**: the cited rows are read from Postgres as of the time point, so every citation is exact.

Core alone keeps search in process. The same five steps run against its in-process index in place of OpenSearch.

### Search recipes

The ranking is built from composable search recipes, after Graphiti's search (George, 21 December 2026: "that sounds good as a core"). A recipe has four parts:

- **Methods**: BM25, vector similarity and graph distance from the anchors.
- **Scopes**: what is searched, from facts (edges), entities and passages to community summaries once those exist.
- **A reranker**: reciprocal rank fusion, maximal marginal relevance (for diversity), distance from a center node, or a cross-encoder through the LLM domain's `decide` or a ranking plug-in.
- **Limits**: hops, fan-out, results per scope.

A caller can pass a center node, for example the entity on screen, and results near it rank higher.

Every method filters on both time axes inside the query. A fact that was not valid at the question's valid time, or not yet recorded or already corrected at its transaction time, is never a candidate. It is not filtered out afterwards.

On top of Graphiti we add:

- **Time-aware scoring**: when the question asks about a period, a fact whose validity overlaps it gets a boost. A recent correction can outrank the version it replaced when the question is about "now".
- **Review-aware scoring**: accepted facts rank above unreviewed ones, rejected facts are left out, and a person's edit outranks an agent's.
- **Explanations**: every result carries why it ranked, meaning the score of each method, its rank in each list, the fused score, and the path from the anchor. The ask screen can show this, and evaluations can check it.
- **Recipes per tenant and per step**: recipes are typed Go values registered by name in code, with no YAML. A tenant setting picks the name, as LLM routes do. For example, ask can use a deeper expansion than the search box.
- **Evaluation**: each recipe is scored by the offline retrieval gates (hit@k, MRR, citation precision on both time axes), so a recipe change has to show its numbers.

## Settings per namespace

Many people will turn most model features off and rely on text, vector and graph search alone (George, 21 December 2026). So every choice a feature makes is a field of one typed record, `argus.settings.v1.Settings`. That covers whether models run at all, which model each step uses, how entities are resolved, which search recipe runs and how it ranks. Each namespace has its own record, which anyone with access can read, and any request can override any part of it for that call only.

[![Diagram: How a call's settings are resolved](diagrams/23-go-port/07-settings.svg)](diagrams/23-go-port/07-settings.d2)

Settings are resolved in five layers. Each set field overrides the layer below it, and an unset field never does:

1. built-in defaults, which are the Python service's values;
2. the deployment's `ARGUS_*` variables ([configuration](configuration.md#namespace-settings-the-deployment-layer));
3. the tenant's settings, which the platform supplies;
4. the namespace's stored settings;
5. the request's overrides, sent in the `Argus-Settings` header as protojson (or the `settings` field of a REST body).

Messages merge field by field and maps key by key, and a list replaces the list below it. Overrides travel with every call a domain makes on the request's behalf, because the RPC interceptor copies the header onward. A bad override is refused with `invalid_argument` before the handler runs.

`SettingsService` has four calls:

- **Get** returns the namespace's stored record.
- **Put** saves a new version, either whole or with `merge` set, which changes only the fields that are set. Values are checked first: step names must exist and numbers must be in range. Each version records who saved it.
- **Effective** returns the result after all layers, with an optional set of overrides on top. It also returns the layer each field came from (for example `llm.off → namespace`) and every model step that is off, so a person can see why a namespace behaves as it does.
- **History** lists earlier versions, newest first.

Versions are kept in schema `settings` behind the same row-level scope wall as every other table. A process caches a namespace's record for `ARGUS_SETTINGS_TTL` and drops the cached copy on its own Put.

**LLM-free namespaces.** `llm.off` turns every model step off. `llm.disabled_steps` turns off single steps, or all of them with `*`. `llm.enabled_steps` turns a step back on while models are on. Two things enforce this:

- the `settings` guard hook in the LLM domain refuses any call to a step that is off, with `ErrLLMOff`;
- each domain asks `settings.LLMOn(ctx, step)` before it plans a model step, and falls back to its rule-based path: heuristic extraction, rule contradictions, template summaries, the `rules` answer writer and RRF in place of a cross-encoder.

**Budget.** `llm.budget_usd` caps a namespace's model spend per run: the guard hands it to any call that has no budget of its own, and the budget hook after it enforces the cap.

**Models** in the record (`llm.models`, with `all` and per-step choices) feed into `ports/llm.Resolve` as the scope layer. A request's own `model` field still wins, so the order for a model is: built-in default, `ARGUS_MODEL_<STEP>`, tenant, namespace, request overrides, then the request's model field.

## What stays out of Go

- The workbench UI stays JavaScript, and the Cloudflare edge Worker stays TypeScript.
- PDF text: the pure-Go readers are weaker than `pypdf`. The ingest domain compares them on our fixtures before picking one, and falls back to a plug-in if none is good enough.
- Sentence embeddings for alignment: `hugot` (pure Go or ONNX Runtime) or a model2vec lookup table. Both are off by default today anyway.
- No Go library does SHACL or OWL reasoning. Phase 1 needs neither, because core runs only its own checks and validates against its own exported shapes. Phase 2 brings its own OWL 2 EL/RL rules, which are checked against HermiT, ELK and the W3C test cases for OWL 2 ([24](24-reasoner.md)), and its own SHACL Core validator, which passes the W3C test suite.

## Order and acceptance

[![Diagram: The order of the port](diagrams/23-go-port/05-order.svg)](diagrams/23-go-port/05-order.d2)

After the foundations, the domains were ported in parallel. A domain was done when four checks passed:

1. Its tests, rewritten in Go, pass, and so do the golden HTTP cases recorded from Python (`contracts/conformance`).
2. The workbench's browser suites pass against the gateway.
3. The offline evaluation baselines are met.
4. The heuristic backend gives the same output from Go as from Python on the evaluation corpora.

## The Python version

The Python package was deleted once every domain passed. The last commit that holds it is [ea8a86c](https://github.com/gstamatakis95/argus-core/tree/ea8a86cc2f1978e9d23c7d6bdc77e52f0dba0320), and `v0.2.0` is its last release. What it answered stays in the tests, as recorded results: the gold evaluations (`eval_results/`), the pipeline's steps, search, exports, SPARQL and the golden HTTP cases. Files in this repository that say "the port of `ontosvc/...`" name files of that commit.

Three things were not carried over:

- **The report writers.** `ontosvc report` and `ontosvc bench report` wrote docs [05](05-evaluation-report.md) and [07](07-public-benchmarks.md) with their charts. The docs stay as they are, and `argus eval` and `argus bench` print and save the scores.
- **Kept answers and spend between runs.** The Python evaluations stored model answers and the spend total on disk. In Go both last for one command, so a repeated model run is paid for again. The service itself keeps its spend in Postgres.
- **SQLite and the command line for daily work.** Core needs Postgres. What `ontosvc ingest`, `discover`, `populate`, `ask`, `search`, `export` and `validate` did is a request to the API ([usage](usage.md#the-api-by-task)).

## SPARQL

`POST /temporal/sparql`, the agent tool `sparql` and `POST /competency-questions/run` answer SPARQL questions over the knowledge base. The engine is [goRDFlib](https://github.com/tggo/goRDFlib) v0.11.0 (BSD 3-Clause, a Go port of rdflib), used only by `internal/registry/sparql`.

[![Diagram: How a SPARQL question is answered](diagrams/23-go-port/09-sparql.svg)](diagrams/23-go-port/09-sparql.d2)

- **What a question reads.** The facts that hold at `valid_at` as believed at `tx_at`. With `history`, every version of every fact as well, as a statement with both of its intervals.
- **What is refused.** Everything but `SELECT` and `ASK`, and also `FROM` and `SERVICE`, so a question can never make the server call another address. A question that runs longer than 20 seconds or needs more than 1,000,000 intermediate results is refused with that reason.
- **How it is checked.** 53 questions over a demo graph of 2,185 statements give the same answers as rdflib 7.6.0 (`internal/registry/sparql/testdata`, recorded by `record.py`). One more differs because rdflib is wrong there: for a grouped subquery joined to a pattern it keeps rows the subquery has no answer for. `TestSubquery` holds the right answer.
- **Different from Python.** `ASK` works as a competency question, with the answer `true` or `false`, and in the agent tool. The agent tool also returns `vars`.

## Where it differs from the Python version

`argus demo` seeds the same data sets as `ontosvc demo` did (`--domain saas_support | insurance_claims | knowledge | temporal`, and `--backdate` for the temporal one). The 12 browser suites run against it in CI (`tools/ui-suites.sh`, one fresh Postgres database per suite).

The gateway serves all 160 routes in `contracts/ui-api.openapi.json`, and every agent tool in `contracts/agent-tools.json` but `propose_edit`: agents only read over MCP.

What is served differs in these ways:

- `POST /runs/{kind}` runs to the end before it answers. Python answered with the queued run unless `wait` is set. `commit_threshold` is ignored.
- Applying a proposal reports the number of operations in it as `applied` and never lists failures.
- Drafting a proposal from plain words uses the rules only, with no model path.
- `/ask/suggest` leaves out `spent_usd` and `budget_usd`.
- Each domain keeps its own version log. Temporal reads that name no kind merge the knowledge, registry, ingest and review logs, and leave out alerts, alignment and extraction.
- `GET /log` merges those logs by time. `seq` is the position in the merged log, and the new `layer_seq` is the domain's own number.
- `GET /search` runs the namespace's recipe, which starts from the graph around the names in the question, so results and their order can differ from Python. With `recipe=flat` both return the same hits with the same scores on the four test calls. Hits also carry `explain`, and schema hits have no `tx_from`.
- `GET /metrics` has no `usage.cache_hits`, and the rule-based steps no longer count as model calls.
- `GET /temporal/export` answers with the same Turtle for `format=trig`.
- The weights from `POST /review/calibrate` are saved where extraction reads them.
- Path finding runs in process, not as a recursive query.
- Nothing served carries the old package name. The headers are `x-argus-*` (they were `x-ontosvc-*`), the namespace cookie is `argus_ns`, the workbench keeps its state under `argus.*`, and every exported address starts with `https://argus.example/`. In RDF files, queries and shapes made before 22 December 2026, replace `ontosvc.example` with `argus.example` before you import or run them, or their classes count as foreign ones.

## Evaluating with a model

[![Diagram: An evaluation with a model](diagrams/23-go-port/10-model-evals.svg)](diagrams/23-go-port/10-model-evals.d2)

The evaluations read with the rules unless `--backend model` asks for the configured models. A model run differs in four ways:

- **Budget.** `--budget-usd` stops the command once that much is spent.
- **Shared answers.** The settings of one evaluation ask many of the same prompts. Each is asked once, and every setting still counts its own usage.
- **Stability.** The second and later runs ask everything afresh. Each run merges three readings, so three runs give nine, and the gate reads the mean over many pairs of disjoint three-reading subsets instead of the three pairs of whole runs.
- **Judge.** A stronger model than the extractor reads a sample of facts against nothing but their cited evidence. `argus bench audit` asks it the same about a benchmark run, and also whether the source supports what the benchmark counted as wrong.

`argus eval-valid-time` compares four readers of valid time on the same facts: the rules, the model, the model with the rules filling in, and what the pipeline does by default. With the rules reading, its result equals the Python version's, row by row. The model paths are tested with a stand-in; no model has been called through the Go evaluations yet.

## Running it

```sh
go build ./cmd/argus
ARGUS_DATABASE_URL=postgres://localhost:5432/argus argus migrate
argus serve --addr 127.0.0.1:8080
argus mcp                  # the agent tools on standard input and output
ARGUS_TEST_DATABASE_URL=postgres://localhost:5432/argus_test go test ./...
golangci-lint run ./... && go run ./tools/gostyle .
buf lint && buf generate   # after editing proto/
```

Tests that need Postgres are skipped when `ARGUS_TEST_DATABASE_URL` is unset. CI's `go` job runs them against a Postgres service.
