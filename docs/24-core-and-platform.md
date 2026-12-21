# One repository, two areas: `core/` for the logic and the lab, `platform/` for the service and hosting

Status: plan only, 21 December 2026. No code was moved and no infrastructure was changed. This doc sets the boundary between the two areas of ontology-1, the interfaces across it, the hosting provider and its cost, and the order of the move. Doc 23 (the live Wikipedia demo) still holds for the pipeline itself. This doc decides where each part of it lives.

## What George decided

On 21 December 2026 George asked for logic and hosting to be kept apart:

> "I would use the ontology-1 repo for the code/interfaces and local experiments where people can experiment with new business logic, algorithms, data structures and is good enough for POCs/agent loops/etc. I would use argus as the productionized version/service that actually serves that to agents and users. Repo ontology-1 doesn't have to worry about MCP services, routing, deployment, infra stuff, etc."

The first version of this plan put the service in the argus repository. Asked again whether to use one repository or two, George chose **one repository with two areas** (decision card, 21 December 2026). The reasons for that choice:

- **One maintainer, one change.** An interface change and its adapter land in one PR with one CI run. There is no release, no version pin and no upgrade PR between the two halves.
- **argus carries baggage.** About 110k lines of Rust that we would delete, rules that clash with ours (D2-only diagrams, "no generative model in any service"), and a CI that cannot run while its GitHub Actions billing is broken. The one reusable piece, its Wikipedia stream client, is small enough to port.
- **The boundary is still enforced**, by an import check and a CI job that installs `core/` alone (section 3). If the platform ever needs its own repository, `git filter-repo --subdirectory-filter platform` splits it out with history.

argus is left as it is. Nothing in ontology-1 depends on it.

## In short

1. **`core/` is a Python library plus a lab** (package `ontosvc`). It holds the domain model, the algorithms (discovery, population, resolution, time, dedupe, alerts, active learning, alignment, Ask), and the **interfaces** that production implements: store, search index, LLM backend, embedder, source events and agent tools. The lab is everything needed to experiment on a laptop: the SQLite store, an in-memory search index, the evals, agent loops, recorded Wikipedia fixtures, and **the workbench UI with a small local server**.
2. **`platform/` is the production service and its hosting** (package `ontoplatform`; not `platform`, which is a Python standard-library module). It holds the MCP server, the HTTP API with auth, rate limits and routing, the Postgres and OpenSearch adapters, the outbox relay, the Wikipedia tap, the queue and debouncers, the local Kubernetes setup (kind), the AWS deployment (Terraform), and observability.
3. **Dependencies point one way: `platform/` imports `core/`, never the reverse.** CI fails if `ontosvc` imports `ontoplatform`, and one CI job installs and tests `core/` with nothing else.
4. **The UI stays in `core/`, and the platform serves the same files.** `core/` keeps a **thin lab router**: plain routes with no auth and no deployment settings. It is the reference implementation of the UI's API. The platform mounts that router inside its production app and adds auth and middleware around it.
5. **MCP lives in `platform/`.** The agent tools stay in `core/` as plain Python functions with JSON schemas, so that lab agent loops can call them without MCP. The platform exposes the same functions over MCP.
6. **Two ways to run it locally, and both must always work.** `pip install -e core && ontosvc lab` runs the lab alone: SQLite, the UI, the heuristic or Claude backend, and the recorded Wikipedia fixture. `make up` starts kind with Postgres, OpenSearch, the tap and the production app, built from the same commit.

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
      TAP["Wikipedia tap, queue,<br/>debouncers, gate"]
      DEP["deploy: kind locally,<br/>AWS with Terraform"]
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
  PL --> P3["src/ontoplatform/ingest<br/>tap, queue consumer, debounce, gate"]
  PL --> P4["deploy/local (kind, Helm chart),<br/>deploy/aws (Terraform)"]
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
| Images, Kubernetes, AWS, Terraform, secrets, dashboards | a dev-only compose file for the lab | **owns** |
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
| a Postgres backend (does not exist yet) | written against the `Store` backend interface, following the Citus thread's schema so that Citus stays possible | platform |
| `search/core.py`, `search/graph.py`, `search/project.py`, `search/embed.py` | the `SearchIndex` Protocol and the in-memory index stay; the Neo4j index goes; the OpenSearch index is new (the old ES document builders from PRs 11 and 13 are in git history at `629e69b`) | both |
| `cli.py` | lab commands stay (`lab`, `ingest`, `run`, `eval*`, `demo`); `serve` becomes `lab` (local only); production commands go to an `ontoplatform` CLI | both |
| `evals/` | stays | core |
| `Dockerfile`, `docker-compose.yml` | a dev-only compose file for the lab stays in core; the production images, the Helm chart and Terraform go to `platform/deploy/` | both |

From argus, only behaviour is ported, not code: its Wikipedia client (`crates/argus-wiki`) taught us that the SSE id is a JSON array of per-partition offsets, that canary events arrive every 15 minutes, and that revert tags are absent from the stream. The platform's tap is written in Python with those cases as tests (open question 1).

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
  subgraph PF["platform/"]
    ES["EventStreams"] --> TAP["tap<br/>resume, pacing, OAuth"]
    TAP --> Q[["SQS queue"]]
    Q --> DEB["debounce per page<br/>(SQS delay 900 s + stale check)"]
    DEB --> W["worker"]
  end
  subgraph CO["core/"]
    MAP["wiki mapper<br/>SourceEvent to facts,<br/>valid and tx time rules,<br/>reverts, gates"]
    REP["fixture replayer<br/>and dev live reader"]
    REP --> MAP
  end
  W -- "calls" --> MAP
```

Everything in doc 23 section 2 is business logic and goes in `core/`: the time mapping, revert handling, the gates, the Wikidata statement diff and the infobox parser. People can experiment with it offline on recorded events. The parts that keep a connection alive for weeks belong in `platform/`: resume, the OAuth token, pacing, the debouncers, the queue and the dead letters. The tap emits `SourceEvent` (I4), and the core replayer emits the same type from a fixture file, so the mapper cannot tell the two apart. Locally the queue is a Postgres table or ElasticMQ in kind; on AWS it is SQS.

## 6. Hosting provider: AWS (decided 21 December 2026)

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

### 6a. Cost on AWS, without Citus

George agreed on 21 December 2026 to AWS, RDS for PostgreSQL, and OpenSearch, and asked to leave Citus out unless it is really needed. These are the monthly costs at on-demand us-east-1 prices, with everything running all month. Prices come from third-party price lists, checked on 21 December 2026, so confirm them in the AWS calculator before buying.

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
- **Citus** is deferred by George. When it is needed, it runs on EKS or EC2 with the local kind chart, and this table gets a fourth column.

### 6b. Infrastructure as code, and an AWS setup that is safe to open-source

George's rule (21 December 2026): all infrastructure as code, because Claude will get access to his AWS account, and the repository will be open-sourced, so the AWS integration must be seamless and secure. What follows is the design. Nothing is built yet.

**Everything is Terraform** (or OpenTofu, which reads the same files), in `platform/deploy/aws/`. No resource is made by hand in the console. The one exception is the bootstrap stack: it creates the state bucket and the GitHub trust, and it is run once by George, from his machine.

```mermaid
flowchart LR
  subgraph GH["GitHub (public repo)"]
    PR["pull request"] --> PLAN["plan job<br/>read-only role"]
    MAIN["merge to main"] --> APPLY["apply job<br/>environment 'aws-demo'<br/>needs approval"]
  end
  subgraph AWS["George's AWS account"]
    OIDC["IAM OIDC provider<br/>token.actions.githubusercontent.com"]
    RO["role: plan (read-only)"]
    RW["role: deploy<br/>permission boundary"]
    ST[("S3 state bucket<br/>versioned, encrypted,<br/>native lock file")]
    RES["VPC, RDS, OpenSearch,<br/>EC2 k3s node, SQS, S3"]
    SM["Secrets Manager<br/>API keys, Wikimedia token"]
  end
  PLAN -- "short-lived token" --> OIDC --> RO
  APPLY -- "short-lived token" --> OIDC --> RW
  RO --> ST
  RW --> ST
  RW --> RES
  RES -. "reads at runtime" .-> SM
```

| Concern | Design |
| --- | --- |
| **Credentials** | No AWS access keys anywhere: not in the repository, not in GitHub secrets, not on the node. GitHub Actions gets short-lived credentials through OIDC. The k3s node uses its instance role. The app reads secrets from Secrets Manager at start. |
| **Who can deploy** | The deploy role trusts only `repo:gstamatakis95/ontology-1:environment:aws-demo`, an environment that needs George's approval. Pull requests, and above all pull requests from forks, get only the read-only plan role, or nothing: GitHub gives fork PRs no OIDC token for a protected environment. |
| **Claude's access** | A separate IAM role with a permission boundary, never root and never an admin user with keys. It can read everything and apply Terraform. It cannot touch IAM outside its boundary, billing, or the state bucket's policy. Changes to the account still go through the apply job, so every change is a reviewed commit. |
| **Nothing account-specific in the repo** | Account id, region, domain and budget come from variables. `terraform.tfvars` is git-ignored and `terraform.tfvars.example` is committed. Anyone who forks the repository can deploy into their own account by filling in that file. |
| **Network** | RDS and OpenSearch sit in private subnets with no public endpoint. Security groups allow only the k3s node. The node is the only public host (ports 80 and 443 through Caddy), and administration goes through SSM Session Manager, so no SSH port is open. No NAT gateway: VPC endpoints for S3, SQS, Secrets Manager and SSM. |
| **Data** | Encryption at rest everywhere (RDS, OpenSearch, EBS, S3, SQS) with AWS-managed KMS keys. TLS in transit. RDS backups for 7 days with point-in-time restore. OpenSearch fine-grained access control, with the app as its only writer. |
| **Model access** | Claude through Amazon Bedrock with the node's instance role (George prefers service accounts over API keys). No Anthropic key on the node. |
| **Guard rails** | An AWS Budget with an alert at $150 a month, CloudTrail on, IAM Access Analyzer on. |
| **Checks in CI** | `terraform fmt` and `validate`, `tflint`, `checkov` for insecure settings, and `gitleaks` for secrets, on every PR. |
| **Local parity** | `make up` on kind uses the same Helm chart with local Postgres, OpenSearch and ElasticMQ. No AWS account is needed to run any part of the repository. |

Before the repository goes public: a `SECURITY.md` with a private reporting address, a full `gitleaks` scan of the whole history, and a check that no doc or eval file contains customer data.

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
  M3 api app mounting the router, MCP, kind cluster :m3, after m2, 5d
  M4 Postgres and OpenSearch adapters, relay, conformance green :m4, after m3, 7d
  M5 tap, queue, debouncers (doc 23 phases on kind) :m5, after m4, 6d
  section AWS
  M6 Terraform for option A, doc 23 phase C :m6, after m5, 5d
```

| Step | Area | Done when |
| --- | --- | --- |
| M1 | core | the code lives under `core/src/ontosvc/`; `ontosvc.interfaces` exists; every route lives in `ontosvc/lab/http/` and no domain module imports FastAPI; the `agent_tools` registry replaces the tool bodies in `mcp_server.py`; `ontosvc lab` serves the UI; all tests and the 11 browser suites pass on SQLite |
| M2 | core | the Neo4j backend, its tests and its CI job are removed; snapshots for I3, I4 and I5 are checked in; `ontosvc.testing` exists; the core-only CI job is green |
| M3 | platform | `ontoplatform api` runs core with auth and MCP; `make up` starts kind with it; the UI smoke suite passes against it; import-linter is in CI |
| M4 | platform | the Postgres adapter and the OpenSearch index pass `ontosvc.testing`; relay lag p95 under 2 s (doc 23 gate W9) |
| M5 | platform | doc 23 phases L to 3 on local kind |
| M6 | platform | bootstrap stack run once by George; option A on AWS (section 6a) applied only from the protected apply job (section 6b); doc 23 phase C |

## 8. Open questions

1. **The tap language**: Python (recommended: one language in the repository, and the stream logic is a few hundred lines), or port argus's Rust client?
2. **Package names**: keep `ontosvc` for core (recommended: least churn) and `ontoplatform` for the platform, or rename both?
3. **What happens to argus**: leave it as it is (George's choice for now), or archive it on GitHub so nobody mistakes it for the live service?
4. **AWS region**: us-east-1 (cheapest, prices above) or eu-central-1 / eu-west-1 (closer to Athens, about 10 to 15% more)?

## Sources

- argus survey, 21 December 2026: `README.md`, `AGENTS.md`, `docs/status.md`, `crates/argus-wiki/src/{stream,budget,mediawiki}.rs`, `docs/notes/wiki.md`, `infra/`.
- Provider comparison, 21 December 2026: Cloudflare [Containers pricing](https://developers.cloudflare.com/containers/pricing/), [limits](https://developers.cloudflare.com/containers/platform/limits/), [FAQ](https://developers.cloudflare.com/containers/faq), [Durable Objects pricing](https://developers.cloudflare.com/durable-objects/platform/pricing/); AWS [RDS for PostgreSQL pricing](https://aws.amazon.com/rds/postgresql/pricing/), [RDS extensions](https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-extensions.html), [Aurora Limitless](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/limitless-cluster.html), [OpenSearch pricing](https://aws.amazon.com/opensearch-service/pricing/), [Fargate pricing](https://aws.amazon.com/fargate/pricing/), [EKS pricing](https://aws.amazon.com/eks/pricing/), [VPC (NAT, IPv4) pricing](https://aws.amazon.com/vpc/pricing/), [SQS pricing](https://aws.amazon.com/sqs/pricing/); [Elasticsearch client product check](https://github.com/elastic/elasticsearch-py/pull/1623); [OpenSearch RRF](https://docs.opensearch.org/latest/vector-search/ai-search/hybrid-search/rrf/).
- Cost estimate, 21 December 2026: [RDS db.t4g.small](https://www.bytebase.com/dbcost/rds/instance/db.t4g.small/), [RDS db.t4g.medium](https://www.bytebase.com/dbcost/rds/instance/db.t4g.medium/), [OpenSearch pricing guide](https://bigdataboutique.com/blog/opensearch-and-elasticsearch-pricing-guide), [OpenSearch t3.small](https://instances.vantage.sh/aws/opensearch/t3.small.search).
- This repository: docs 13 (bitemporal), 20 (timeline), 22 (Neo4j), 23 (the Wikipedia demo plan).
