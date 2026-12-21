# One repository, two areas: `core/` for the logic and the lab, `platform/` for the service, hosted on Cloudflare and AWS, observed with Datadog

Status: plan only, 21 December 2026. No code was moved and no infrastructure was changed. This doc sets the boundary between the two areas of ontology-1, the interfaces across it, which parts run on Cloudflare and which on AWS, the cost, the Datadog setup, and the order of the move. Doc 23 (the live Wikipedia demo) still holds for the pipeline itself. This doc decides where each part of it lives.

## What George decided

On 21 December 2026 George asked for logic and hosting to be kept apart:

> "I would use the ontology-1 repo for the code/interfaces and local experiments where people can experiment with new business logic, algorithms, data structures and is good enough for POCs/agent loops/etc. I would use argus as the productionized version/service that actually serves that to agents and users. Repo ontology-1 doesn't have to worry about MCP services, routing, deployment, infra stuff, etc."

The first version of this plan put the service in the argus repository. Asked again whether to use one repository or two, George chose **one repository with two areas** (decision card, 21 December 2026). The reasons for that choice:

- **One maintainer, one change.** An interface change and its adapter land in one PR with one CI run. There is no release, no version pin and no upgrade PR between the two halves.
- **argus carries baggage.** About 110k lines of Rust that we would delete, rules that clash with ours (D2-only diagrams, "no generative model in any service"), and a CI that cannot run while its GitHub Actions billing is broken. The one reusable piece, its Wikipedia stream client, is small enough to port.
- **The boundary is still enforced**, by an import check and a CI job that installs `core/` alone (section 3). If the platform ever needs its own repository, `git filter-repo --subdirectory-filter platform` splits it out with history.

argus is left as it is, and nothing in ontology-1 depends on it. George later said we may read and borrow its code (section 2a): it already has a working Cloudflare Worker, Terraform for Cloudflare and Datadog, and local-run tooling, so that code is copied in and adapted rather than rewritten.

Later on 21 December George also asked for a hybrid: use his Cloudflare account where Cloudflare fits better, keep AWS where it fits better, put all cloud infrastructure for both in this repository, and expect to use Datadog heavily (he has an account with every feature, and it integrates with both clouds). Section 6 is that split. He also stopped the Citus test, so Citus is out of the plan until it is really needed.

## In short

1. **`core/` is a Python library plus a lab** (package `ontosvc`). It holds the domain model, the algorithms (discovery, population, resolution, time, dedupe, alerts, active learning, alignment, Ask), and the **interfaces** that production implements: store, search index, LLM backend, embedder, source events and agent tools. The lab is everything needed to experiment on a laptop: the SQLite store, an in-memory search index, the evals, agent loops, recorded Wikipedia fixtures, and **the workbench UI with a small local server**.
2. **`platform/` is the production service and its hosting** (package `ontoplatform`; not `platform`, which is a Python standard-library module). It holds the MCP server, the HTTP API with auth, rate limits and routing, the Postgres and OpenSearch adapters, the outbox relay, the Wikipedia tap and debouncers, the local Kubernetes setup (kind), and the Terraform for Cloudflare, AWS and Datadog. **Cloudflare is the edge** (DNS, CDN, WAF, Access, the UI, the edge gateway, the Wikipedia tap on Durable Objects, Queues, R2). **AWS is the data and compute tier** (RDS Postgres, OpenSearch, the Python app on k3s, Bedrock). **Datadog observes both.**
3. **Dependencies point one way: `platform/` imports `core/`, never the reverse.** CI fails if `ontosvc` imports `ontoplatform`, and one CI job installs and tests `core/` with nothing else.
4. **The UI stays in `core/`, and the platform serves the same files.** `core/` keeps a **thin lab router**: plain routes with no auth and no deployment settings. It is the reference implementation of the UI's API. The platform mounts that router inside its production app and adds auth and middleware around it.
5. **MCP lives in `platform/`.** The agent tools stay in `core/` as plain Python functions with JSON schemas, so that lab agent loops can call them without MCP. The platform exposes the same functions over MCP.
6. **Two ways to run it locally, end to end, and both must always work.** `pip install -e core && ontosvc lab` runs the lab alone: SQLite, the UI, the heuristic or Claude backend, and the recorded Wikipedia fixture. `make up` starts kind with Postgres, OpenSearch, the production app, and the Cloudflare Worker code under `workerd` (Miniflare), with R2 emulated by SeaweedFS, built from the same commit. No cloud account is needed for either.
7. **Modular by ports and adapters.** Core defines the ports (Protocols); every outside system is an adapter chosen by configuration; the platform's composition root wires them. Section 3a lists the patterns.

```mermaid
flowchart LR
  subgraph R["ontology-1"]
    direction LR
    subgraph C["core/ (ontosvc), runs alone"]
      direction TB
      CORE["domain model, algorithms,<br/>bitemporal rules, Service use cases"]
      IFACE["interfaces (Protocols)<br/>Store, SearchIndex, StepBackend,<br/>Embedder, SourceEvent, AgentTool"]
      LAB["lab<br/>SQLite store, in-memory search,<br/>evals, agent loops, fixtures"]
      UIA["lab router (no auth)<br/>+ workbench UI"]
      CONF["conformance suites<br/>ontosvc.testing"]
      CORE --- IFACE
      LAB --> CORE
      UIA --> CORE
    end
    subgraph P["platform/ (ontoplatform)"]
      direction TB
      APP["production app<br/>mounts the lab router,<br/>auth, limits, OTEL"]
      MCP["MCP server<br/>wraps the agent tools"]
      ADP["adapters<br/>Postgres store, OpenSearch index,<br/>outbox relay"]
      EDGE["edge (TypeScript Worker)<br/>gateway, Wikipedia tap and<br/>debounce on Durable Objects"]
      DEP["deploy: kind locally;<br/>Terraform for Cloudflare,<br/>AWS and Datadog"]
    end
  end
  P -- "imports public modules" --> C
  ADP -. "must pass" .-> CONF
  C -. "never imports" .-x P
```

## 1. The layout

```mermaid
flowchart TB
  ROOT["ontology-1/"] --> CO["core/<br/>pyproject.toml (ontosvc)"]
  ROOT --> PL["platform/<br/>pyproject.toml (ontoplatform)"]
  ROOT --> SH["pyproject.toml (uv workspace),<br/>Makefile, docs/, contracts/, .github/"]
  CO --> C1["src/ontosvc/<br/>core modules, interfaces,<br/>lab/http router, agent_tools,<br/>testing, static UI"]
  CO --> C2["tests/, evals data,<br/>fixtures/wiki/"]
  PL --> P1["src/ontoplatform/api<br/>FastAPI app, auth, MCP transport"]
  PL --> P2["src/ontoplatform/adapters<br/>postgres, opensearch, relay"]
  PL --> P3["src/ontoplatform/ingest<br/>queue pull consumer, gate,<br/>calls the core wiki mapper"]
  PL --> P6["edge/ (TypeScript Worker)<br/>gateway, tap DO, debounce DO,<br/>wrangler.jsonc"]
  PL --> P4["deploy/local (kind, Helm chart),<br/>deploy/terraform/{bootstrap, aws,<br/>cloudflare, datadog}"]
  PL --> P5["tests/ (conformance on Postgres<br/>and OpenSearch, tap, MCP)"]
```

The root `pyproject.toml` is a uv workspace with both packages as members, so `uv sync` installs both for development. `platform/` depends on `ontosvc` through the workspace, never through a published version, so both halves always come from the same commit.

| Concern | `core/` | `platform/` |
| --- | --- | --- |
| Domain model, ontology operations, bitemporal rules | **owns** | uses |
| Algorithms: discovery, population, resolution, valid time, dedupe, contradiction, alerts, active learning, alignment, Ask, summaries | **owns** | uses |
| Interfaces that production implements | **owns** (Protocols and conformance tests) | implements |
| Embedded store for experiments (SQLite, in-memory) | **owns** | uses in unit tests only |
| Postgres and OpenSearch adapters, the outbox relay | | **owns** |
| Evals, gold data, benchmarks, agent loops | **owns** | runs some as smoke checks |
| Wikipedia and Wikidata: mapping an edit to facts on both time axes (doc 23 section 2) | **owns** (business logic) | uses |
| Wikipedia and Wikidata: the live stream, pacing, OAuth token, debounce, queue | a fixture replayer and an optional dev-only live reader | **owns** the production tap |
| Workbench UI (static files) | **owns** | serves the same files |
| HTTP API behind the UI | **owns** the router and the contract (no auth) | mounts it; owns auth, sessions, rate limits, CORS |
| MCP server | | **owns** (wraps the agent tools) |
| Images, Kubernetes, Cloudflare, AWS, Datadog, Terraform, secrets, dashboards | a dev-only compose file for the lab | **owns** |
| Model credentials | whatever the Anthropic SDK reads (key or service account) | provides them (Bedrock role or IAM workload identity) |

## 2. Where today's code goes

Today `ontosvc` mixes three layers. Domain modules such as `alerts.py`, `team.py`, `knowledge.py` and `explore.py` also register FastAPI routes, and storage has a Neo4j backend that George has since ruled out. The move is mostly about splitting those layers.

| Today | Becomes | Area |
| --- | --- | --- |
| `ontology.py`, `discovery.py`, `population.py`, `extraction.py`, `resolution.py`, `consensus.py`, `contradiction.py`, `dedupe.py`, `cascade.py`, `bitemporal.py`, `temporal.py`, `asktime.py`, `values.py`, `validate.py`, `summaries.py`, `active.py`, `ask.py`, `export.py`, `align/` (minus `api.py`), `text.py`, `files.py`, `ingest.py`, `backends/` | the same modules, moved to `core/src/ontosvc/` | core |
| `service.py` | the use-case layer that the lab router, the CLI, the agent tools and the platform all call | core |
| route code inside `alerts.py`, `team.py`, `knowledge.py`, `explore.py`, `temporal_api.py`, `timeline_api.py`, `uploads.py`, `align/api.py`, `search/api.py`, `api.py` | moved out of the domain modules into one package, `ontosvc/lab/http/`: thin handlers over `Service`, no auth | core |
| `static/` (the workbench) | unchanged, shipped as package data | core |
| `mcp_server.py` | split: tool functions and schemas go to `ontosvc/agent_tools.py`; the MCP transport goes to `ontoplatform/api/mcp.py` | both |
| `store.py`, `db/expr.py`, `db/backends.py` | `Store` stays in core with `SqlBackend` (SQLite) and `MemBackend`; `Neo4jBackend` is deleted (George, 21 December: no graph database) | core |
| a Postgres backend (does not exist yet) | written against the `Store` backend interface; rows keyed by `entity_id` so that sharding stays possible later | platform |
| `search/core.py`, `search/graph.py`, `search/project.py`, `search/embed.py` | the `SearchIndex` Protocol and the in-memory index stay; the Neo4j index goes; the OpenSearch index is new (the old ES document builders from PRs 11 and 13 are in git history at `629e69b`) | both |
| `cli.py` | lab commands stay (`lab`, `ingest`, `run`, `eval*`, `demo`); `serve` becomes `lab` (local only); production commands go to an `ontoplatform` CLI | both |
| `evals/` | stays | core |
| `Dockerfile`, `docker-compose.yml` | a dev-only compose file for the lab stays in core; the production images, the Helm chart and Terraform go to `platform/deploy/` | both |

### 2a. What we borrow from argus

argus already solved several of the platform's problems on Cloudflare and Datadog. These are copied into `platform/` and adapted. The Lance product, the Rust services, the Go TUI, the web app and the plugin are not.

| From argus | Into | What it gives us |
| --- | --- | --- |
| `apps/gateway/src/{auth,oauth,access,limits,mcp,log,trace,rum,errors,http}.ts`, `wrangler.jsonc`, the Vitest setup on `@cloudflare/vitest-plugin` | `platform/edge/` | a working Worker shell: bearer and OAuth auth, Cloudflare Access checks, rate limits, structured logs, trace propagation, RUM config. MCP at the edge is a pass-through to the Python app |
| `apps/gateway/src/do/container-host.ts` (talks to a container or a plain base URL), `do/ingester.ts` (checkpoint polling, SIGTERM grace) | `platform/edge/src/do/` | the pattern for a Durable Object that fronts a service by URL: here, the Python app on AWS through the Tunnel, and `localhost` in kind |
| `crates/argus-wiki` behaviour (SSE id as a JSON array of per-partition offsets, canary events every 15 minutes, no revert tags in the stream, pacing budget, User-Agent with contact) | `platform/edge/src/tap/` tests | the tap's test cases, rewritten in TypeScript |
| `infra/cloudflare/terraform/` (Access, R2, KV, Logpush, AI Gateway, secrets, per-environment folders) | `platform/deploy/terraform/cloudflare/` | the Cloudflare stack, cut down to what section 6 uses |
| `infra/datadog/terraform/` (monitors, dashboards, log pipelines, the Cloudflare integration, metrics catalogue, Synthetics) and `make datadog-check` | `platform/deploy/terraform/datadog/` | Datadog as code, with the Argus dashboards replaced by ours |
| `tools/dev/s3.sh` (SeaweedFS, checksum-verified download), `tools/check/{check-terraform,check-action-pins,validate-infra}.sh`, `tools/deploy/tf.sh` (state backups, environment guard) | `platform/tools/` | R2 emulation for local runs, Terraform checks, and a guard that refuses production applies outside CI |

## 3. The interfaces across the boundary

These are what `platform/` may rely on. Each has a check in CI, so it cannot drift silently. Because both halves change in the same PR, the checks catch accidental changes rather than coordinate releases.

| # | Interface | Defined in `core/` as | Checked by |
| --- | --- | --- | --- |
| I1 | **Python API**: `Service` use cases, the domain types, `Store` and its backend interface, `SearchIndex`, `StepBackend` (LLM), `Embedder`, `Connector` | typed Protocols in `ontosvc.interfaces`; everything else is private | import-linter: `ontoplatform` may import only `ontosvc.interfaces`, `ontosvc.service`, `ontosvc.agent_tools`, `ontosvc.lab.http` and `ontosvc.testing` |
| I2 | **Conformance suites** that adapters must pass: bitemporal reads and writes (the 17 temporal gates of doc 13 as tests), cascade, search ranking basics, as-of search | `ontosvc.testing` (pytest plugin) | run on SQLite and in-memory in the core job; on Postgres and OpenSearch in the platform job |
| I3 | **UI HTTP contract**: every route the workbench calls | the lab router; `contracts/ui-api.openapi.json` generated from it | a test regenerates it and fails on a diff; the browser suites run against the lab server and the production app |
| I4 | **SourceEvent**: what a tap or replayer hands to the pipeline (wiki, page id, title, rev ids, `rev_dt`, sha1, bot, namespace, the raw event) | JSON Schema `contracts/source-event.schema.json` plus a Python type | core fixtures and the tap's output both validate against it |
| I5 | **Agent tools**: name, JSON schema, function | `ontosvc.agent_tools` registry | a schema snapshot; the MCP server lists exactly this registry |
| I6 | **Configuration**: `ONTOSVC_*` environment variables | one table in `docs/` plus `config.py` | a test that every `ONTOSVC_` read in code is documented |

```mermaid
sequenceDiagram
  autonumber
  participant Dev as one PR
  participant CJ as CI job "core"
  participant PJ as CI job "platform"
  Dev->>CJ: install core/ alone,<br/>tests, evals, conformance on SQLite,<br/>snapshots I3, I4, I5
  Dev->>PJ: install the workspace,<br/>import-linter (I1),<br/>conformance on Postgres + OpenSearch (I2),<br/>tap output vs SourceEvent (I4),<br/>MCP tools equal the registry (I5)
  CJ-->>Dev: green
  PJ-->>Dev: green, merge
```

### 3a. Design patterns

| Pattern | Where | Why |
| --- | --- | --- |
| **Ports and adapters (hexagonal)** | ports are the Protocols in `ontosvc.interfaces`; adapters are `SqlBackend`, `MemBackend`, the Postgres store, the OpenSearch index, the LLM backends, the queue clients | core never knows which database, search engine or cloud it runs on |
| **Composition root** | one `build_app(settings)` in core for the lab and one in `ontoplatform` for production | adapters are chosen in one place from configuration, never imported deep inside the logic |
| **Use-case layer (application service)** | `Service` | the lab router, the CLI, the agent tools and the production app all call the same use cases |
| **Repository and unit of work** | `Store` with `st.db.tx()` and `store.acting(...)` | one transaction per use case; every write carries who and why |
| **Transactional outbox** | the outbox table, written in the same transaction as the rows, relayed to OpenSearch | search follows Postgres without Kafka or two-phase writes |
| **Idempotent consumers** | writes keyed by (page, head revision, fact key); the queue consumer acknowledges after commit | at-least-once delivery from Queues is safe to replay |
| **Strategy** | the LLM backend (heuristic, Anthropic API, Bedrock), the embedder, the time resolver | swapped by configuration and compared by the evals |
| **Contract tests** | `ontosvc.testing` conformance suites, OpenAPI and schema snapshots | every adapter proves it behaves like the reference one |
| **Settings as typed config** | one `Settings` object per area, read from environment variables, documented (I6) | twelve-factor configuration; the same image runs locally and in the cloud |

Rules that keep the boundary honest:

- `ontosvc` never imports `ontoplatform`, and the core CI job proves it by installing `core/` alone. A core test that needs Postgres, OpenSearch or Kubernetes is a platform test.
- The platform does not patch core behaviour. If it needs a change, the change is made in `core/` with its own tests, in the same PR.
- The local lab must keep working: `ontosvc lab` and the 11 browser suites on SQLite stay in the core job.

## 4. The UI: one router, two servers

```mermaid
flowchart LR
  subgraph L["Laptop, core alone"]
    B1["browser"] --> LS["ontosvc lab<br/>(uvicorn, localhost only)"]
    LS --> R1["lab router"] --> SV1["Service"] --> ST1[("SQLite")]
    LS --> UI1["static UI"]
  end
  subgraph P["Production, platform"]
    B2["browser"] --> PA["ontoplatform api<br/>auth, sessions, limits"]
    PA --> R2["same lab router"] --> SV2["Service"] --> ST2[("RDS Postgres<br/>+ OpenSearch")]
    PA --> UI2["same static UI"]
    AG["agents"] --> MC["MCP"] --> TOOLS["agent_tools"] --> SV2
  end
```

| Option | What it means | Verdict |
| --- | --- | --- |
| A. One lab router in core, mounted by the platform | one implementation of the UI's API; the platform adds what production needs around it | **chosen**: no duplicated handlers, and the UI always runs locally |
| B. The platform re-implements every route | about 170 routes written twice | rejected: guaranteed drift |
| C. The UI moves to the platform | the lab loses its playground | rejected: against George's rule |

The lab router contains no auth, no sessions and no deployment settings. It binds to `127.0.0.1` by default and says so in its banner. "Who may do this" is decided in the platform, by middleware around the router and by a per-request actor that the router passes into `Service` (the actor context already exists: `store.acting(kind, author, reason)`).

## 5. Wikipedia: the mapping is logic, the stream is infrastructure

```mermaid
flowchart LR
  subgraph CF["platform/edge on Cloudflare"]
    ES["EventStreams"] --> TAP["tap Durable Object<br/>SSE with Last-Event-ID resume,<br/>pacing, OAuth token"]
    TAP --> DEB["page Durable Object<br/>15-minute alarm per page,<br/>sha1 no-op drop"]
    DEB --> Q[["Cloudflare Queue"]]
    TAP --> R2[("R2: raw events")]
  end
  subgraph AWS["platform on AWS (k3s)"]
    W["worker<br/>HTTP pull consumer,<br/>ack after commit"]
  end
  subgraph CO["core/"]
    MAP["wiki mapper<br/>SourceEvent to facts,<br/>valid and tx time rules,<br/>reverts, gates"]
    REP["fixture replayer<br/>and dev live reader"]
    REP --> MAP
  end
  Q -- "pull over HTTPS" --> W
  W -- "calls" --> MAP
```

Everything in doc 23 section 2 is business logic and goes in `core/`: the time mapping, revert handling, the gates, the Wikidata statement diff and the infobox parser. People can experiment with it offline on recorded events. The parts that keep a connection alive for weeks belong in `platform/`. They run on Cloudflare, because Durable Objects fit them exactly (doc 23 section 3): one object holds the stream and its resume position, and one object per page holds the debounce timer. The tap emits `SourceEvent` (I4), and the core replayer emits the same type from a fixture file, so the mapper cannot tell the two apart.

The worker on AWS pulls from the Queue over HTTPS (pull consumers handle up to 5,000 messages a second per queue, billed at $0.40 per million operations) and acknowledges a message only after its facts are committed. Locally, `workerd` runs the same Durable Objects, and a local queue adapter behind the same port replaces the pull API.

## 6. Hosting: Cloudflare at the edge, AWS for data and compute

### 6.0 The split (George, 21 December 2026)

George chose AWS for hosting first (6.1), then asked to use his Cloudflare account for whatever fits Cloudflare better. Each component goes where it fits best:

| Component | Cloudflare or AWS | Why |
| --- | --- | --- |
| DNS, TLS, CDN, WAF, DDoS protection, bot management | **Cloudflare** | replaces CloudFront and an ALB; already on George's account |
| Workbench UI (static files) | **Cloudflare** (Workers static assets) | served from the edge; the same files the lab serves |
| Edge gateway: auth, rate limits, caching past reads, MCP pass-through | **Cloudflare** Worker (from argus, 2a) | past reads never change, so they cache at the edge forever |
| Admin and reviewer login | **Cloudflare Access** | SSO in front of write routes and admin pages with no code |
| Abuse protection for the public Ask box | **Cloudflare Turnstile** | stops scripted questions that would spend LLM budget |
| Wikipedia tap and per-page debounce | **Cloudflare** Durable Objects | a long-lived stream holder and a timer per page are what DOs are for |
| Queue between the edge and the worker | **Cloudflare Queues** (pull consumer from AWS) | replaces SQS; the producer is already on Cloudflare |
| Raw event archive, public exports and dataset downloads | **Cloudflare R2** | no egress fees, which matters once the data is public |
| Origin connection | **Cloudflare Tunnel** (`cloudflared` on the k3s node), reached from the Worker through a **Workers VPC** binding | the AWS node opens no inbound port at all, and no zone is needed: George chose the free `workers.dev` hostname for now ([25](25-integrations-setup.md)) |
| Postgres | **AWS** RDS for PostgreSQL | Cloudflare has no Postgres, and Containers have no persistent disk |
| Search | **AWS** OpenSearch Service | managed; Containers cannot hold an index safely |
| Python app: API, lab router, MCP server, worker, relay | **AWS** k3s on EC2 | needs threads, SciPy and a Postgres driver, which Python Workers lack; sits next to the data |
| LLM calls | **AWS** Bedrock, through **Cloudflare AI Gateway** (optional) | IAM role instead of an API key; the gateway adds caching, rate limits and a spend log |
| Backups and OpenSearch snapshots | **AWS** (RDS PITR, S3) | OpenSearch Service snapshots only to S3 |
| Observability | **Datadog** (6c) | one view over both clouds |

```mermaid
flowchart LR
  U["users and agents"] --> CFE
  subgraph CFE["Cloudflare"]
    direction TB
    DNS["DNS, CDN, WAF,<br/>Access, Turnstile"] --> GW["edge Worker<br/>UI assets, auth, limits,<br/>edge cache, MCP pass-through"]
    TAP["tap DO + page DOs"] --> Q[["Queue"]]
    R2[("R2")]
    AIG["AI Gateway"]
  end
  subgraph AWS["AWS (one VPC)"]
    direction TB
    K3S["k3s node: ontoplatform api,<br/>worker, relay, cloudflared"]
    RDS[("RDS Postgres")]
    OS[("OpenSearch")]
    BR["Bedrock"]
    K3S --> RDS
    K3S --> OS
  end
  GW -- "Tunnel" --> K3S
  Q -- "pull" --> K3S
  K3S --> AIG --> BR
  TAP --> R2
  DD["Datadog"] -. "agent, Logpush,<br/>AWS integration" .- CFE
  DD -. "agent, APM, LLM Obs" .- AWS
```

### 6.1 The single-provider comparison (history)


George wants a single provider, and asked whether AWS makes more sense than Cloudflare. A research pass on 21 December 2026 priced both complete options. The figures are monthly, for the demo size in doc 23, with services running all the time.

| | All-Cloudflare | All-AWS |
| --- | --- | --- |
| Shape | Workers, Durable Objects, Queues, R2; Postgres and Elasticsearch self-hosted in two Containers, with WAL and snapshots in R2 (doc 23 sections 3a and 3b) | managed: RDS for PostgreSQL (db.t4g.small), OpenSearch Service (t3.medium.search), ECS on Fargate, SQS, S3 + CloudFront. Or the same Kubernetes as local: k3s on one EC2 t4g.xlarge, or EKS |
| Cost, demo | about $115 | about $165 managed, or about $107 on one k3s node |
| Cost, production-ish HA | warm standby only, about $220 | about $370 (Multi-AZ RDS, 3-node OpenSearch) |
| Database durability | disks are reset when a container restarts, which happens on an irregular schedule. Restore from R2 every time: RPO about 15 s, RTO minutes | RDS disks with point-in-time recovery; Multi-AZ failover in 1 to 2 minutes |
| Path to Citus | **blocked**: containers cannot open TCP to each other, and disks are capped at 20 GB | Citus on EKS or EC2 with the same chart as local kind (RDS has no Citus; Aurora Limitless is not Citus and starts around $1,400 a month) |
| Same manifests as local Kubernetes | no: Worker and Durable Object glue replaces the manifests | yes with k3s or EKS; partly with ECS |
| Who does backups and upgrades | we do (WAL-G, restore logic, snapshot beta) | AWS for RDS and OpenSearch |
| Fit with the ingestion design | excellent: Durable Object alarms are exactly per-page timers | fine: SQS delay of 900 s (the 15-minute debounce) plus a stale check |
| Lock-in | high (DO, Queues, KV, R2 glue) | medium with ECS, low with k3s or EKS |

**Recommendation: AWS**, for three reasons. The local Kubernetes setup George asked for carries over unchanged to k3s or EKS. Postgres gets real disks instead of restoring itself after routine restarts. And it is the only one of the two where Citus can run, so a single provider stays possible after the demo. The strongest argument for Cloudflare is that its primitives fit the ingestion design unusually well, and it is the provider George named first. George chose AWS on 21 December 2026.

**OpenSearch rather than Elasticsearch**, whichever provider is chosen. The managed service on AWS is OpenSearch. The official Elasticsearch Python client refuses to talk to OpenSearch servers. And Elasticsearch's server-side RRF needs a paid licence, while OpenSearch has kNN and RRF hybrid search in its free distribution. The stock OpenSearch image runs the same in local kind. This changes doc 23's "Elasticsearch 9" to OpenSearch, with the same outbox design. (Confirmed by George on 21 December 2026.)

### 6a. Cost of the hybrid, without Citus

George agreed on 21 December 2026 to AWS, RDS for PostgreSQL, and OpenSearch, chose option A below, and asked to leave Citus out unless it is really needed. The hybrid (6.0) moves the ingress and the queue to Cloudflare, which changes option A only slightly; see after the table. These are the monthly costs at on-demand us-east-1 prices, with everything running all month. Prices come from third-party price lists, checked on 21 December 2026, so confirm them in the AWS calculator before buying.

| Item | Unit price | A. Managed data, k3s app node (chosen by George, 21 Dec) | B. Everything on one k3s node | C. Small HA |
| --- | --- | --- | --- | --- |
| Postgres | RDS db.t4g.small about $23, db.t4g.medium about $47; gp3 $0.115/GB | db.t4g.small, 20 GB: **$26** | in the node | db.t4g.medium Multi-AZ, 40 GB: **$103** |
| Search | OpenSearch t3.small.search $0.036/h, t3.medium.search $0.073/h; gp3 about $0.12/GB | t3.medium.search, 20 GB: **$56** | in the node | 3 x t3.medium.search, 60 GB: **$167** |
| App (API, worker, relay, tap) | EC2 t4g.medium $0.0336/h, t4g.xlarge $0.1344/h; EKS $0.10/h | k3s on t4g.medium + 30 GB disk: **$27** | k3s on t4g.xlarge + 100 GB disk: **$106** | EKS + 2 x t4g.medium: **$122** |
| Ingress and network | ALB about $16 + LCUs; public IPv4 $0.005/h | one IPv4, Caddy on the node: **$4** | one IPv4: **$4** | ALB + IPv4s: **$25** |
| Queue, objects, logs, secrets | SQS free tier, S3 $0.023/GB, CloudWatch logs | **$5** | **$5** | **$10** |
| **Total a month** | | **about $118** | **about $115** | **about $430** |
| Backups and upgrades | | AWS (RDS PITR, OpenSearch snapshots) | ours (WAL-G to S3, snapshots to S3) | AWS, with failover |

```mermaid
pie showData
  title Option A, about $118 a month
  "OpenSearch t3.medium" : 56
  "RDS db.t4g.small" : 26
  "k3s app node" : 27
  "Network" : 4
  "SQS, S3, logs" : 5
```

What the numbers say:

- **A and B cost the same**, so B saves nothing and makes backups our job. George chose A on 21 December 2026.
- **Search is half the bill.** If the demo's vectors fit in 2 GiB (about 100,000 vectors of 384 dimensions is about 150 MB, so they should), t3.small.search brings A down to **about $90**. Measure on the slice first.
- **Commitments.** A one-year Savings Plan or reserved instances cut the compute and database lines by about 30%, to **about $85** for A. Worth it only once the demo is running every day.
- **Not included:** the LLM. The gated S&P 500 slice is about $0.03 a day on Haiku (doc 23 section 4), about $1 a month. The Wikipedia firehose would be about $32 a day, and is out of scope. Data transfer out stays inside the free 100 GB a month at demo traffic.
- **Option C** is what "keep it up through a node failure" costs. Without a NAT gateway (public subnets for the nodes) it stays near $430. A NAT gateway would add $33.
- **Citus** is out of the plan (George stopped the test on 21 December). If it is ever needed, it runs on EKS or EC2 with the local kind chart.

Option A with the hybrid split: the AWS lines stay (RDS $26, OpenSearch $56, k3s node $27, plus about $4 for the node's public IPv4, which it still needs for outbound traffic). SQS is dropped. Cloudflare adds the Workers Paid plan, $5 a month, which includes Durable Objects, Queues and Workers usage far beyond demo traffic. R2 is about $1 for the first tens of GB, with free egress. Tunnel, Access for up to 50 users, Turnstile, DNS and the WAF's free rules cost nothing. **Total: about $120 a month.** Datadog is on George's existing account and is not counted.

### 6b. Infrastructure as code, and a setup that is safe to open-source

George's rules (21 December 2026): all infrastructure as code, in this repository, because Claude will get access to his AWS account; the repository will be open-sourced, so the AWS (and now Cloudflare) integration must be seamless and secure. What follows is the design. Nothing is built yet.

**Everything is Terraform** (or OpenTofu, which reads the same files) in `platform/deploy/terraform/`, one stack per provider so each can be planned on its own:

| Stack | Provider | Holds |
| --- | --- | --- |
| `bootstrap` | `hashicorp/aws` | the state bucket, the GitHub OIDC provider and the two GitHub roles. Run once by George from his machine; the only manual step |
| `aws` | `hashicorp/aws` | VPC, RDS, OpenSearch, the k3s node, S3, Secrets Manager entries (empty: values are set outside Terraform), Bedrock access, the Budget |
| `cloudflare` | `cloudflare/cloudflare` | DNS, WAF rules, Access apps and policies, Turnstile, the Tunnel, R2 buckets, Queues, AI Gateway, Logpush jobs to Datadog. The Worker itself is deployed by `wrangler` from the same CI job |
| `datadog` | `DataDog/datadog` | the AWS and Cloudflare integrations, monitors, SLOs, dashboards, log pipelines, Synthetics, LLM Observability settings |

```mermaid
flowchart LR
  subgraph GH["GitHub (public repo)"]
    PR["pull request"] --> PLAN["plan jobs<br/>read-only credentials"]
    MAIN["merge to main"] --> APPLY["apply job<br/>environment 'prod'<br/>needs George's approval"]
  end
  subgraph AWS["George's AWS account"]
    OIDC["IAM OIDC provider"] --> RO["role: plan (read-only)"]
    OIDC --> RW["role: deploy<br/>permission boundary"]
    ST[("S3 state bucket<br/>versioned, encrypted,<br/>native lock file")]
    SM["Secrets Manager"]
  end
  CFT["Cloudflare API tokens<br/>(read / edit), scoped to one zone<br/>and the account's Workers, R2, Queues"]
  DDK["Datadog API + app keys"]
  PLAN -- "OIDC" --> OIDC
  APPLY -- "OIDC" --> OIDC
  PLAN -. "env secret: read token" .-> CFT
  APPLY -. "env secret: edit token,<br/>Datadog keys" .-> CFT & DDK
  RW --> ST
```

| Concern | Design |
| --- | --- |
| **AWS credentials** | No AWS access keys anywhere. GitHub Actions gets short-lived credentials through OIDC. The k3s node uses its instance role. |
| **Cloudflare and Datadog credentials** | Neither supports GitHub OIDC for Terraform, so they are API tokens kept as GitHub **environment** secrets, never in the repository: a read-only Cloudflare token for plans, an edit token scoped to one zone and the needed account resources for applies, and Datadog API and app keys with a scoped role. They are rotated by a documented runbook. |
| **Runtime secrets** | AWS side: Secrets Manager, read at start through the instance role. Cloudflare side: Worker secrets (or Secrets Store), set by CI from the environment. The pull consumer's Queues token lives in Secrets Manager. |
| **Who can deploy** | The deploy role trusts only `repo:gstamatakis95/ontology-1:environment:prod`, which needs George's approval. Pull requests, and above all those from forks, get only read-only plans, or nothing: GitHub gives fork PRs no OIDC token and no environment secrets. |
| **Claude's access** | A separate IAM role with a permission boundary, never root and never an admin user with keys; likewise a scoped Cloudflare token and Datadog role. Changes to the accounts still go through the apply job, so every change is a reviewed commit. |
| **Nothing account-specific in the repo** | Account ids, zone, domain, region and budget come from variables. `*.tfvars` is git-ignored and `*.tfvars.example` is committed. Anyone who forks the repository can deploy into their own accounts. |
| **Network** | RDS and OpenSearch sit in private subnets with no public endpoint; security groups allow only the k3s node. The node accepts no inbound traffic: users reach it through the Cloudflare Tunnel, administrators through SSM Session Manager. No NAT gateway: VPC endpoints for S3, Secrets Manager and SSM. The edge Worker signs requests to the origin, and the app rejects anything without a valid Access or service token. |
| **Data** | Encryption at rest everywhere (RDS, OpenSearch, EBS, S3, R2) and TLS in transit. RDS backups for 7 days with point-in-time restore. OpenSearch fine-grained access control, with the app as its only writer. |
| **Guard rails** | An AWS Budget alert at $150 a month, Cloudflare usage notifications, CloudTrail and IAM Access Analyzer on. |
| **Checks in CI** | `terraform fmt` and `validate`, `tflint`, `checkov`, `gitleaks`, and the argus Terraform and action-pin checks (2a), on every PR. |
| **Local parity** | `make up` on kind uses the same Helm chart with local Postgres, OpenSearch, SeaweedFS for R2, `workerd` for the Worker, and a local queue. No cloud account is needed to run any part of the repository. |

Before the repository goes public: a `SECURITY.md` with a private reporting address, a `gitleaks` scan of the whole history, and a check that no doc or eval file contains customer data.

### 6c. Datadog

George has a Datadog account with every feature enabled and expects to use it heavily. It is the one place to see both clouds. All of it is configured as code in the `datadog` stack (6b), starting from argus's Datadog Terraform (2a).

```mermaid
flowchart LR
  subgraph AWS["AWS"]
    AG["Datadog Agent on k3s<br/>(Operator / Helm)"]
    APP["ontoplatform api, worker, relay<br/>ddtrace: APM, logs, profiler,<br/>LLM Observability"]
    RDS[("RDS")] 
    OS[("OpenSearch")]
    APP --> AG
    AG -- "DBM, OpenSearch check" --> RDS & OS
  end
  subgraph CF["Cloudflare"]
    WK["edge Worker, DOs, Queues"]
    LP["Logpush: HTTP requests,<br/>WAF events, Workers trace events"]
    WK --> LP
  end
  subgraph UI["Browser"]
    RUM["RUM + Session Replay<br/>(inputs masked)"]
  end
  DD["Datadog"]
  AG --> DD
  LP --> DD
  RUM --> DD
  INT["AWS integration (CloudWatch metrics,<br/>RDS, OpenSearch, EC2, Bedrock)<br/>Cloudflare integration (analytics)"] --> DD
  DD --> MON["monitors, SLOs, dashboards,<br/>Synthetics, CI Visibility"]
```

| Feature | What we use it for |
| --- | --- |
| **APM and profiling** (`ddtrace` in the Python app, trace headers from the edge Worker) | one trace from the edge through the API, Postgres and OpenSearch; the slow parts of a past read |
| **LLM Observability** (`ddtrace` auto-instruments the Anthropic SDK and Bedrock) | every extraction call with its prompt, tokens, cost, latency and errors, per agent pass; evaluations next to the traces |
| **Logs** | JSON logs from the app through the Agent; Cloudflare HTTP, WAF and Workers trace events through Logpush; pipelines that drop query text from metrics |
| **Database Monitoring** on RDS | slow queries and plans for the time-travel reads |
| **Infrastructure and integrations** | the AWS integration (RDS, OpenSearch, EC2, S3, Bedrock metrics) and the Cloudflare integration (zone and Worker analytics) |
| **RUM and Session Replay** on the workbench | real UI performance; typed input masked |
| **Monitors and SLOs** | API p95 latency, error rate, relay lag (doc 23 gate W9), stream freshness and gaps (W5, W6), LLM spend per day (W7), RDS storage, OpenSearch cluster health |
| **Synthetics** | the UI's main journeys and the API health check, run against production |
| **CI Visibility** | test and eval timings per PR |

Rules: API and app keys never enter the repository (6b); the Agent reads its key from a Kubernetes secret filled from Secrets Manager; metric tags stay a small fixed set, and query text, emails and IP addresses never become tags. Locally, `ONTOSVC_TELEMETRY=off` by default; with a key set, the local kind stack reports as `env:local`.

## 7. Order of the move

```mermaid
gantt
  title Splitting ontology-1 into core and platform (durations are estimates)
  dateFormat YYYY-MM-DD
  axisFormat %d %b
  section core
  M1 move to core/, interfaces, lab router, agent_tools :m1, 2027-01-04, 5d
  M2 delete Neo4j, contracts and snapshots, core-only CI job :m2, after m1, 3d
  section platform
  M3 api app, MCP, kind cluster, edge Worker from argus :m3, after m2, 6d
  M4 Postgres and OpenSearch adapters, relay, conformance green :m4, after m3, 7d
  M5 tap and debounce DOs, queue consumer (doc 23 phases on kind) :m5, after m4, 6d
  section cloud
  M6 Terraform for bootstrap, AWS, Cloudflare, Datadog, doc 23 phase C :m6, after m5, 6d
```

| Step | Area | Done when |
| --- | --- | --- |
| M1 | core | the code lives under `core/src/ontosvc/`; `ontosvc.interfaces` exists; every route lives in `ontosvc/lab/http/` and no domain module imports FastAPI; the `agent_tools` registry replaces the tool bodies in `mcp_server.py`; `ontosvc lab` serves the UI; all tests and the 11 browser suites pass on SQLite |
| M2 | core | the Neo4j backend, its tests and its CI job are removed; snapshots for I3, I4 and I5 are checked in; `ontosvc.testing` exists; the core-only CI job is green |
| M3 | platform | `ontoplatform api` runs core with auth and MCP; the edge Worker (copied from argus) serves the UI and proxies to it; `make up` starts kind with both; the UI smoke suite passes through the Worker; import-linter is in CI |
| M4 | platform | the Postgres adapter and the OpenSearch index pass `ontosvc.testing`; relay lag p95 under 2 s (doc 23 gate W9); retrieval quality measured on OpenSearch against the in-memory index on the S&P 500 slice |
| M5 | platform | the tap and page Durable Objects run under `workerd` in kind; doc 23 phases L to 3 pass end to end locally |
| M6 | platform | bootstrap run once by George; the AWS, Cloudflare and Datadog stacks applied only from the protected apply job (6b); Datadog monitors green; doc 23 phase C |

## 8. Open questions

1. **Edge language**: TypeScript for the Worker and Durable Objects (recommended: argus's code is TypeScript, and Python Workers cannot hold this kind of stream reliably), with Python everywhere else?
2. **Package names**: keep `ontosvc` for core (recommended: least churn) and `ontoplatform` for the platform, or rename both?
3. **What happens to argus**: leave it as it is (George's choice for now), or archive it on GitHub once the borrowed code is in?
5. **AI Gateway in front of Bedrock**: use it (recommended: caching and a spend log for free), or call Bedrock directly and rely on Datadog LLM Observability alone?
4. **AWS region**: default `eu-central-1` (Frankfurt), one Terraform variable (`aws_region`). The prices above are us-east-1; expect about 10 to 15% more in Frankfurt, so about $130 a month.

## Sources

- argus survey, 21 December 2026: `README.md`, `AGENTS.md`, `docs/status.md`, `crates/argus-wiki/src/{stream,budget,mediawiki}.rs`, `docs/notes/wiki.md`, `infra/`.
- Provider comparison, 21 December 2026: Cloudflare [Containers pricing](https://developers.cloudflare.com/containers/pricing/), [limits](https://developers.cloudflare.com/containers/platform/limits/), [FAQ](https://developers.cloudflare.com/containers/faq), [Durable Objects pricing](https://developers.cloudflare.com/durable-objects/platform/pricing/); AWS [RDS for PostgreSQL pricing](https://aws.amazon.com/rds/postgresql/pricing/), [RDS extensions](https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-extensions.html), [Aurora Limitless](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/limitless-cluster.html), [OpenSearch pricing](https://aws.amazon.com/opensearch-service/pricing/), [Fargate pricing](https://aws.amazon.com/fargate/pricing/), [EKS pricing](https://aws.amazon.com/eks/pricing/), [VPC (NAT, IPv4) pricing](https://aws.amazon.com/vpc/pricing/), [SQS pricing](https://aws.amazon.com/sqs/pricing/); [Elasticsearch client product check](https://github.com/elastic/elasticsearch-py/pull/1623); [OpenSearch RRF](https://docs.opensearch.org/latest/vector-search/ai-search/hybrid-search/rrf/).
- Cost estimate, 21 December 2026: [RDS db.t4g.small](https://www.bytebase.com/dbcost/rds/instance/db.t4g.small/), [RDS db.t4g.medium](https://www.bytebase.com/dbcost/rds/instance/db.t4g.medium/), [OpenSearch pricing guide](https://bigdataboutique.com/blog/opensearch-and-elasticsearch-pricing-guide), [OpenSearch t3.small](https://instances.vantage.sh/aws/opensearch/t3.small.search).
- Hybrid and Datadog, 21 December 2026: [Queues pull consumers](https://developers.cloudflare.com/queues/configuration/pull-consumers/), [pull consumer limits](https://developers.cloudflare.com/changelog/2025-04-17-pull-consumer-limits/), [Datadog LLM Observability auto-instrumentation](https://docs.datadoghq.com/llm_observability/instrumentation/auto_instrumentation/), [Datadog Cloudflare integration](https://docs.datadoghq.com/integrations/cloudflare), [Logpush to Datadog](https://developers.cloudflare.com/logs/get-started/enable-destinations/datadog/), [Workers Trace Events Logpush](https://blog.cloudflare.com/workers-logpush-ga/).
- This repository: docs 13 (bitemporal), 20 (timeline), 22 (Neo4j), 23 (the Wikipedia demo plan).
