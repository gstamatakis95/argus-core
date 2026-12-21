# Design overview

Status: current design as of 21 December 2026. Start here. This page says what is decided, what is built, and what is still being worked out. The numbered docs hold the detail.

**In one sentence:** agents turn transcripts, pages and Wikipedia edits into a bitemporal ontology and instance graph; Postgres (one instance, RDS in production) is the only source of truth; OpenSearch answers text and vector search; a transactional outbox relay keeps OpenSearch in step without Kafka; everything runs end to end on a laptop in Kubernetes, and in production on Cloudflare (edge) and AWS (data and compute), observed with Datadog.

## The system at a glance

```mermaid
flowchart TB
  SRC["Sources: call transcripts, dropped files,<br/>wiki pages, Wikipedia and Wikidata edits (demo)"]
  SRC --> ING["ontosvc ingest<br/>normalise, segment"]
  ING --> DIS["Discovery loop<br/>schema (TBox)"]
  ING --> POP["Population loop<br/>facts (ABox)"]
  DIS -- "schema ops, applied at once" --> PG
  POP -- "facts, tagged UNREVIEWED" --> PG
  PG[("Postgres — SOURCE OF TRUTH<br/>versions log, current rows, op log, outbox")]
  PG -- "outbox rows, same transaction" --> RL["Outbox relay<br/>(continuous, no Kafka)"]
  RL --> ES[("OpenSearch<br/>full-text and vector,<br/>lists, neighbourhoods")]
  RL -. "later" .-> RD[("Redis<br/>caches; graph index later")]
  USE["Workbench UI, REST API, MCP, exports<br/>people fix, merge, lock, accept, reject"]
  USE -- "writes, point reads,<br/>time travel, traversal" --> PG
  USE -- "search, lists" --> ES
```

Nothing waits for a person. Agent output is readable as soon as it commits. People correct it whenever they have time, and their edits are locked against later agent runs.

## Decided, built, pending

| Topic | State | Where |
| --- | --- | --- |
| No graph database | **Decided** 21 Dec 2026. Replaces the Neo4j-only store of 17 Dec | this doc |
| Postgres is the source of truth: single instance for the demo, Citus later, optional read replicas | **Decided** 21 Dec 2026 | this doc, [23](23-wikipedia-live-demo-on-cloudflare.md) section 6 |
| OpenSearch handles full-text and vector search (it replaced Elasticsearch on 21 Dec, local included); no pgvector | **Decided** 21 Dec 2026, demo included | this doc |
| Sync Postgres to OpenSearch with a transactional outbox relay; no Kafka, no Debezium | **Decided** 21 Dec 2026 (Kafka is available but strongly discouraged) | [Write path](#write-path-one-transaction-then-the-relay) |
| Redis available: caches now, a Netflix-style graph index possibly later | **Option**, not decided | [Scaling path](#scaling-path) |
| No batch jobs: one incremental pipeline for backfill and live data | **Decided** 21 Dec 2026 | [No batch jobs](#no-batch-jobs) |
| Bitemporal model (valid time and transaction time on every row) | **Decided** 16 Dec 2026, **built** ([13](13-bitemporal.md)), storage-independent | [Bitemporal model](#the-bitemporal-model) |
| First target: a Wikipedia demo, later fed by live edits | **Decided** 21 Dec 2026, **plan only** ([23](23-wikipedia-live-demo-on-cloudflare.md)) | [Wikipedia demo](#the-wikipedia-demo) |
| Runs locally in Kubernetes first, then Cloudflare (edge) and AWS (data, compute), and must always run locally end to end | **Decided** 21 Dec 2026 | [Deployment](#deployment-local-kubernetes-first-then-cloudflare-and-aws) |
| One repository, two areas: `core/` (logic, interfaces, UI, lab) and `platform/` (API, MCP, adapters, hosting); core never depends on platform | **Decided** 21 Dec 2026; boundary **planned** in [24](24-core-and-platform.md), not moved yet | [Core and platform](#one-repository-two-areas-core-and-platform) |
| Citus schema, distribution key, traversal limits | **Out of the plan**: George stopped the Citus test on 21 Dec 2026; one Postgres (RDS) until sharding is really needed | [Graph queries](#graph-queries-without-a-graph-database) |
| Hosting: Cloudflare edge (Worker, DOs, Queues, R2, Access, Tunnel), AWS data tier (RDS, OpenSearch, k3s, Bedrock), Datadog, Terraform for all of it | **Decided** 21 Dec 2026, **plan only** ([24](24-core-and-platform.md) section 6, setup steps in [25](25-integrations-setup.md)) | [Deployment](#deployment-local-kubernetes-first-then-cloudflare-and-aws) |
| The code on `main` | **Still Neo4j-only** ([22](22-neo4j.md)). Moving it back to Postgres + OpenSearch has not started | [What changes in the code](#what-changes-in-the-code) |

## The agent pipeline

```mermaid
flowchart LR
  D0["Document arrives<br/>(upload, sync, Wikipedia edit)"] --> N["Normalise and segment<br/>speaker turns, sections"]
  N --> CQ{"Ontology exists?"}
  CQ -- "no (cold start)" --> DISC
  CQ -- "yes" --> POPX
  subgraph DISC["Discovery loop (TBox)"]
    direction TB
    d1["Schema-aware open extraction"] --> d2["Define new types"] --> d3["Canonicalise:<br/>3 readings, majority vote"] --> d4["Hierarchy and constraints"]
  end
  subgraph POPX["Population loop (ABox)"]
    direction TB
    p1["Closed extraction against<br/>the current schema"] --> p2["Ground: quote must be<br/>in the cited span"] --> p3["Valid time from text<br/>(rules + Claude)"] --> p4["Entity resolution,<br/>contradictions, dedupe"] --> p5["SHACL checks,<br/>calibrated confidence"]
  end
  DISC -- "change set, applied at once" --> PG[("Postgres")]
  POPX -- "facts with evidence,<br/>both time axes" --> PG
  PG --> Q["Review queue,<br/>ordered by active learning"]
  Q -- "verdicts become locks<br/>and rules" --> DISC & POPX
```

As built and measured: [04](04-implementation.md), [09](09-consensus-discovery.md), [11](11-knowledge-passes.md), [15](15-valid-time-from-claude.md), [21](21-active-learning.md). Gates: [02](02-evaluation-criteria.md). None of this changes with the storage move.

## The data model

```mermaid
erDiagram
  ONTOLOGY_CLASS ||--o{ ONTOLOGY_CLASS : "parent of"
  ONTOLOGY_CLASS ||--o{ PROPERTY : "domain of"
  ONTOLOGY_CLASS ||--o{ ENTITY : "types"
  ENTITY ||--o{ ASSERTION : "subject of"
  PROPERTY ||--o{ ASSERTION : "predicate of"
  ASSERTION }o--o{ EVIDENCE : "supported by"
  EVIDENCE }o--|| CHUNK : "quotes"
  CHUNK }o--|| DOCUMENT : "part of"
  VERSION }o--|| ENTITY : "a past or present state of"
  OPLOG ||--o{ ONTOLOGY_CLASS : "creates, renames, merges"
  REVIEW_TAG }o--|| ASSERTION : "UNREVIEWED .. ACCEPTED"
```

Every row has a valid interval and a transaction interval. The `versions` log is the record; the ordinary tables are its projection of what is believed now.

## The bitemporal model

```mermaid
flowchart TB
  subgraph C["Correction: we were wrong"]
    direction LR
    c1["v1 plan = Starter<br/>valid 10 Jan →<br/>tx 09:00 → 09:30"] --> c2["v2 plan = Scale<br/>valid 10 Jan →<br/>tx 09:30 →"]
  end
  subgraph E["Change in the world: it was true, then it changed"]
    direction LR
    e1["v1 plan = Starter<br/>valid 10 Jan →<br/>tx 09:00 → 09:30"] --> e2["v2 plan = Starter<br/>valid 10 Jan → 1 Apr<br/>tx 09:30 →"]
    e1 --> e3["v3 plan = Scale<br/>valid 1 Apr →<br/>tx 09:30 →"]
  end
```

- **Valid time** `[valid_from, valid_to)`: when the statement held in the world, read from the text or from Wikidata qualifiers.
- **Transaction time** `[tx_from, tx_to)`: when the service believed it. Set by the store only.
- A read at `(valid_at, tx_at)` answers "what did we believe at `tx_at` about the world on `valid_at`?". Built and gated (17 of 17 temporal gates) in [13](13-bitemporal.md).

Today the intervals are ISO-8601 strings that compare as text on any backend. On Postgres the proposal is to keep both as `tstzrange` columns with GiST indexes, so a past read is two range predicates. On OpenSearch they are `date_range` fields, as they were in [14](14-past-reads-from-elasticsearch.md).

## What lives where

```mermaid
flowchart LR
  subgraph PG["Postgres: transactional core"]
    V[("versions<br/>append-only record,<br/>both time axes")]
    CUR[("current rows<br/>entities, facts, evidence,<br/>review status")]
    OP[("op log, change sets,<br/>locks, rules, team tables")]
    OB[("outbox<br/>one row per change")]
    BL[("blobs<br/>source text by sha-256")]
    ADJ[("edges by subject and object<br/>for traversal")]
  end
  subgraph ESX["OpenSearch: read side"]
    S1[("entities, facts, documents, chunks<br/>BM25 + dense_vector")]
    S2[("versions index<br/>date_range on valid and tx")]
    S3[("neighbourhood docs<br/>1-hop per entity")]
  end
  subgraph RDX["Redis (optional)"]
    R1[("hot read cache,<br/>rate limits")]
    R2[("graph index<br/>adjacency, later")]
  end
  OB -- "relay" --> ESX
  OB -. "relay, later" .-> R2
```

| Data | Lives in | Why |
| --- | --- | --- |
| Versions log, current rows, op log, locks, review decisions, team workflow | Postgres | A schema change applies all its ops or none; a lock must hold against a concurrent agent; entity resolution must read its own writes at once |
| Edge rows (subject, predicate, object, both intervals) | Postgres, indexed both ways | Traversal and paths run as recursive SQL (see [Graph queries](#graph-queries-without-a-graph-database)) |
| Full-text and vector search, list facets, 1-hop neighbourhoods | OpenSearch | Read-heavy, no transactions, scales by shards and replicas. Embeddings live here only (no pgvector) |
| Past reads at scale | Postgres for exact answers; OpenSearch `versions` index for search and lists in the past | Both carry the same intervals; parity tests as in [14](14-past-reads-from-elasticsearch.md) |
| Caches, and later a graph index | Redis | Optional. Nothing is lost if Redis is emptied: it is rebuilt from the outbox and the versions log |

This is close to the design of 16 December ([12](12-elasticsearch-and-cdc.md), [14](14-past-reads-from-elasticsearch.md)), with Debezium and Kafka replaced by the relay, and with Citus and read replicas as the way to scale Postgres.

## Write path: one transaction, then the relay

```mermaid
sequenceDiagram
  autonumber
  participant A as Agent or person
  participant S as ontosvc store
  participant P as Postgres
  participant R as Outbox relay
  participant E as OpenSearch
  A->>S: write (fact, merge, schema op, review)
  S->>P: BEGIN
  S->>P: lock and version checks
  S->>P: close the open version, append the new one
  S->>P: update the current row (projection)
  S->>P: INSERT outbox (vid, kind, id, doc)
  S->>P: COMMIT, then NOTIFY outbox
  S-->>A: done, and readable at once from Postgres
  R->>P: SELECT ... FROM outbox ORDER BY seq<br/>FOR UPDATE SKIP LOCKED LIMIT 500
  R->>E: _bulk index, doc id = vid,<br/>external version = tx_from
  E-->>R: ok
  R->>P: DELETE the relayed outbox rows, COMMIT
  Note over R,E: A crash between bulk and delete re-sends the batch.<br/>Same ids and versions, so nothing doubles.
```

Rules (proposed; the exact schema is settled when the Postgres backend is written, step M4 of [24](24-core-and-platform.md)):

1. Every change writes its outbox row in the **same transaction** as the change. There is no second write that can fail on its own.
2. The relay wakes on `LISTEN/NOTIFY` and polls every second as a fallback. Several relays can run: `SKIP LOCKED` hands each a different batch.
3. Documents are keyed by version id and indexed with an external version, so replays and out-of-order delivery are harmless.
4. On Citus the outbox is distributed by the same key as the rows it describes, so the write stays a single-shard transaction. The relay reads each shard's outbox on its own.
5. The relay is a long-running process, not a batch job. Its lag (oldest unrelayed row) is a metric with an alert. Debezium measured about 0.5 s on 16 December; the relay should match that.

Readers who need their own writes (agents during a run, a person after an edit) read Postgres. Search and lists may lag by about a second.

## Read paths

```mermaid
flowchart LR
  Q["A request"] --> K{"What kind?"}
  K -- "one row by id,<br/>current lists for agents" --> PRI[("Postgres primary<br/>(read your writes)")]
  K -- "screens, exports,<br/>time travel" --> REP[("Postgres read replica")]
  K -- "search box, hybrid search,<br/>Ask chat retrieval, facets" --> ESQ[("OpenSearch")]
  K -- "k-hop, paths,<br/>neighbourhoods" --> TR{"how deep?"}
  TR -- "1 hop" --> ESQ
  TR -- "2 to 3 hops,<br/>paths" --> REP
  TR -- "deep or wide,<br/>hot paths (later)" --> RG[("Redis graph index")]
```

| Query | Served by | Status |
| --- | --- | --- |
| Point read, current state, writes | Postgres primary | Design |
| Screens, exports, time travel at a point | Postgres read replica | Design |
| Full-text, vector, hybrid (reciprocal rank fusion), facets | OpenSearch | Built before on Elasticsearch 9.5.8 ([12](12-elasticsearch-and-cdc.md)); to be ported to OpenSearch |
| 1-hop neighbourhood | OpenSearch neighbourhood doc, or one indexed Postgres query | Design |
| 2 to 3 hops, shortest paths, both time axes | Recursive CTE on Postgres | Design; to be measured on the demo data |
| Deeper or very wide traversal | Redis graph index | **Option** for later |

## Graph queries without a graph database

George expects near-arbitrary graph queries. The plan is to answer them in SQL and measure where that stops working.

```mermaid
flowchart TB
  subgraph Citus["Citus cluster (proposal)"]
    direction TB
    CO["Coordinator<br/>plans the query"]
    subgraph W1["Worker 1 + replica"]
      E1[("entities, edges, versions<br/>shards for entity_id range A")]
    end
    subgraph W2["Worker 2 + replica"]
      E2[("shards for range B")]
    end
    subgraph Wn["Worker n + replica"]
      En[("shards for range N")]
    end
    REF[("reference tables on every node<br/>classes, properties, settings")]
  end
  CO --> W1 & W2 & Wn
  CO --- REF
```

- **Distribution key**: `entity_id` for entities, their versions, their outgoing edges and their outbox rows, so one entity and everything hanging off it sit on one shard. The schema is small and copied to every node as reference tables.
- **Traversal**: one hop is a colocated join. More hops are a recursive CTE, which on Citus crosses shards at each hop. Whether that is fast enough at 2, 3 and more hops was being measured by a Citus test, which George stopped on 21 December 2026 before a verdict.
- **Single instance first**: the demo runs on one Postgres with the same schema and distribution switched off, so moving to Citus is `create_distributed_table` plus a copy, not a redesign.

Citus is therefore a proposal kept for later, not part of the current plan. Multi-hop latency will first be measured on single-instance Postgres with the demo data.

## Scaling path

```mermaid
flowchart LR
  S1["1. Single Postgres<br/>+ OpenSearch<br/>(demo, local and AWS)"] --> S2["2. Postgres<br/>+ read replicas"]
  S2 --> S3["3. Citus<br/>distributed by entity_id,<br/>replicas per worker"]
  S3 --> S4["4. + Redis graph index<br/>adjacency beside Citus,<br/>fed by the outbox"]
  S1 -. "same schema,<br/>same relay" .- S3
```

The Redis graph index would follow the pattern Netflix describes for its real-time distributed graph and graph abstraction: adjacency kept in a fast key-value tier beside the system of record, written from the same change stream, and used only for traversal. For us that would mean, per entity and edge type, a sorted set of neighbours scored by `tx_from`, with each member carrying its valid and transaction intervals, written by the outbox relay. A past read filters on the intervals; Postgres stays the record and can rebuild Redis at any time. This is an option, not a decision; the Citus thread is researching it and comparing its traversal latency with Citus.

## No batch jobs

```mermaid
flowchart LR
  subgraph IN["Inputs"]
    L["Live edits<br/>(EventStreams)"]
    H["History<br/>(replayer: old revisions<br/>in timestamp order)"]
    U["Uploads and syncs"]
  end
  L & H & U --> Q[["One queue"]] --> X["Same extraction path"] --> PG[("Postgres")] --> RL["Relay<br/>(continuous)"] --> ES[("OpenSearch")]
```

- The historical backfill is a replayer feeding the same queue as live data, so there is one code path.
- The relay runs all the time and works in small batches. It is not a nightly job.
- Base backups of Postgres are upkeep of the store, started by an alarm, not data jobs.
- A full Wikidata dump load (158 GB) is in no phase; if ever needed it goes through the same queue in slices.

## Deployment: local Kubernetes first, then Cloudflare and AWS

The same images and the same Worker code run locally and in the cloud. Local is not a toy: every change must keep working on a laptop, end to end, with no cloud account.

```mermaid
flowchart TB
  subgraph K8S["Local Kubernetes (kind) — always supported"]
    direction LR
    WD["workerd<br/>edge Worker, tap and page DOs"]
    API["ontoplatform api<br/>+ lab router"]
    WRK["worker"]
    RLY["outbox relay"]
    PGS[("Postgres")]
    OSS[("OpenSearch")]
    S3L[("SeaweedFS<br/>as R2")]
    WD --> API --> PGS
    WD --> S3L
    WRK --> PGS
    RLY --> PGS
    RLY --> OSS
    API --> OSS
  end
  subgraph CLOUD["Production"]
    direction LR
    CF["Cloudflare: DNS, WAF, Access,<br/>edge Worker, tap and page DOs,<br/>Queues, R2, Tunnel"]
    AWS["AWS: k3s node (api, worker, relay),<br/>RDS Postgres, OpenSearch, Bedrock"]
    DD["Datadog: APM, logs,<br/>LLM Observability, RUM"]
    CF -- "Tunnel, queue pull" --> AWS
    DD -.- CF
    DD -.- AWS
  end
  K8S == "same images, same Worker,<br/>same config keys" ==> CLOUD
```

- **Decided** (George, 21 December 2026): a hybrid. Cloudflare is the edge (DNS, CDN, WAF, Access, Turnstile, the UI, the edge gateway, the Wikipedia tap and per-page debounce on Durable Objects, Queues, R2, Tunnel). AWS holds the data and the Python app (RDS for PostgreSQL, OpenSearch Service, k3s on EC2, Bedrock). OpenSearch replaces Elasticsearch everywhere, local included. About $120 a month ([24](24-core-and-platform.md) sections 6.0 and 6a).
- **Decided**: all infrastructure is Terraform in `platform/deploy/terraform/` (AWS, Cloudflare and Datadog providers), applied only from a protected GitHub Actions job, with no secrets in the repository ([24](24-core-and-platform.md) section 6b).
- **Decided**: Datadog observes everything: APM, logs, LLM Observability, Database Monitoring, RUM, monitors and SLOs as code ([24](24-core-and-platform.md) section 6c).
- **Superseded**: doc 23's self-hosted Postgres and Elasticsearch in Cloudflare Containers. Its data, time mapping, gates and edge design still hold.

## One repository, two areas: core and platform

George's rule (21 December 2026): the logic, the interfaces, the UI and local experiments (algorithms, data structures, POCs, agent loops) must never depend on MCP, routing, deployment or infrastructure. He then chose to keep both in this repository, as two areas, rather than move the service to [gstamatakis95/argus](https://github.com/gstamatakis95/argus), which is left as it is.

```mermaid
flowchart LR
  subgraph O["core/ (ontosvc), runs alone"]
    direction TB
    O1["library: agents, store,<br/>bitemporal model, evals"]
    O2["Workbench UI"]
    O3["ontosvc lab: local server for the UI,<br/>SQLite, recorded Wikipedia fixture"]
    O4["interfaces and conformance tests"]
  end
  subgraph A["platform/ (ontoplatform)"]
    direction TB
    A1["Production API, MCP, auth,<br/>routing"]
    A2["Postgres and OpenSearch adapters,<br/>outbox relay, Wikipedia tap"]
    A3["local kind cluster,<br/>AWS in Terraform"]
  end
  A -- "imports public modules" --> O
  O -. "never imports" .-x A
```

- Dependencies point one way, enforced by import-linter and by a CI job that installs and tests `core/` alone.
- `ontosvc lab` runs the core alone (SQLite, the UI, the recorded fixture). `make up` runs the platform on local kind. Both must always work.
- All Cloudflare, AWS and Datadog infrastructure is Terraform, deployed from GitHub Actions (OIDC for AWS, scoped tokens as environment secrets for Cloudflare and Datadog), and nothing account-specific is committed, so the repository can be open-sourced.
- Code from argus (the edge Worker shell, Cloudflare and Datadog Terraform, local-run tools) is borrowed and adapted ([24](24-core-and-platform.md) section 2a).
- The layout, the module-by-module mapping, the interfaces I1 to I6, the AWS security design and the order of the move are in [24](24-core-and-platform.md). Plan only: nothing has moved yet.

## The Wikipedia demo

```mermaid
flowchart LR
  ES["EventStreams<br/>recentchange"] --> TAP["Stream tap"] --> DEB["Per-page debounce<br/>15 min, drop no-op edits"] --> Q[["Queue"]] --> G{"Gate"}
  WD["Wikidata<br/>statements with P580 / P582 / P585"] --> G
  G -- "structured: $0" --> SVC["ontosvc"]
  G -- "changed prose only:<br/>LLM, about $0.0006 an edit" --> SVC
  SVC --> PG[("Postgres")] --> RL["Relay"] --> ESX[("OpenSearch")]
```

- **Slice**: S&P 500 companies on Wikidata and their one-hop neighbourhood (measured: 500 items, 50,986 statements, 6,689 neighbours).
- **Time**: valid time from Wikidata qualifiers or the text; transaction time proposed as the revision timestamp, so "what did Wikipedia say on 1 March" is an ordinary past read. **Awaiting George's answer** (open question 1 in [23](23-wikipedia-live-demo-on-cloudflare.md)).
- **Cost**: about 3 cents a day of LLM for the slice with the gates; the whole English Wikipedia would be about $30 a day. About $3.30 of the LLM budget is left.
- **Gates** W1 to W8 (replay fidelity, text against Wikidata, valid-time accuracy, reverts, stream completeness, freshness, cost, restore drill) are in [23](23-wikipedia-live-demo-on-cloudflare.md) section 8.

## What changes in the code

The code on `main` stores everything in Neo4j. Nothing below has started.

```mermaid
flowchart LR
  subgraph Now["main today"]
    N1["Store"] --> N2["Neo4jBackend<br/>(SQLAlchemy → Cypher)"]
    N1 --> N3["SqlBackend (SQLite)"]
  end
  subgraph Next["target"]
    T1["Store"] --> T2["SqlBackend on Postgres<br/>(tstzrange, GiST, outbox)"]
    T1 --> T3["SqlBackend (SQLite)<br/>tests, offline evals"]
    T4["outbox relay"] --> T5["OpenSearch read models<br/>ported from git history"]
  end
  Now --> Next
```

1. Bring `SqlBackend` up on Postgres again, with rows keyed by `entity_id` and the outbox table written in the same transaction.
2. Port the Elasticsearch read models and hybrid search removed in PR 22 to OpenSearch (`src/ontosvc/search/elastic.py`, `views.py`, `asof.py`, `history.py` and their tests are in git history at commit `134d945`), fed by the relay instead of Debezium and Kafka.
3. Write the relay (`ontosvc relay run`) with its lag metric.
4. Replace the Neo4j services in `docker-compose.yml` and CI with Postgres and OpenSearch; add the kind setup (moves to `platform/`, [24](24-core-and-platform.md)).
5. Keep the embedded SQLite store for tests and offline evaluations.
6. Keep every gate green: the synthetic-gold gates, 17 temporal gates, 13 knowledge gates, active-learning gates, and the OpenSearch parity tests.

## Decision log

| Date | Decision | Docs |
| --- | --- | --- |
| 21 Dec 2026 | Hosting: Cloudflare at the edge (Worker, DOs, Queues, R2, Access, Tunnel), AWS for data and compute (RDS, OpenSearch instead of Elasticsearch, k3s, Bedrock), Datadog for observability; Citus test stopped | [24](24-core-and-platform.md) |
| 21 Dec 2026 | One repository with two areas, `core/` and `platform/` (argus not used); all infrastructure as code, safe to open-source | this doc, [24](24-core-and-platform.md) |
| 21 Dec 2026 | No graph database. Postgres (single, then Citus) is the source of truth; Elasticsearch for text and vector search (no pgvector, demo included); outbox relay, no Kafka; Redis optional; no batch jobs; local k8s first, Cloudflare later, always runnable locally; Wikipedia demo | this doc, [23](23-wikipedia-live-demo-on-cloudflare.md) |
| 17 Dec 2026 | Neo4j alone for everything (built 19 Dec, PR 22). **Superseded** on 21 Dec | [22](22-neo4j.md) |
| 17 Dec 2026 | Demo scope: file drop, Ask chat, change alerts, standards alignment, active learning, timeline. No live connectors, no multi-tenant or SSO | [16](16-ask-the-graph.md) to [21](21-active-learning.md) |
| 16 Dec 2026 | Bitemporal on everything, derived data included; source deletion cascades | [13](13-bitemporal.md) |
| 16 Dec 2026 | Postgres as small as possible; Elasticsearch read side via Debezium and Kafka. **Superseded** on 17 Dec (storage) and 21 Dec (sync) | [12](12-elasticsearch-and-cdc.md), [14](14-past-reads-from-elasticsearch.md) |
| 15 Dec 2026 | Human review never blocks: output is available at once, tagged UNREVIEWED | [04](04-implementation.md) |
| 15 Dec 2026 | Python service on Postgres with pgvector. **Superseded** for storage | [03](03-architecture.md) |

## Open questions

1. Transaction time for Wikipedia: the revision timestamp (recommended) or our ingest time? ([23](23-wikipedia-live-demo-on-cloudflare.md))
2. Is multi-hop traversal on one Postgres fast enough on the demo data, and from how many hops is a Redis graph index worth it? (to be measured in step M4 of [24](24-core-and-platform.md))
3. Edge details still open in [24](24-core-and-platform.md) section 8: TypeScript at the edge, AI Gateway in front of Bedrock, the AWS region.
4. Freshness target for search after a write: is about one second acceptable?
5. LLM budget for the demo beyond the $3.30 left.
