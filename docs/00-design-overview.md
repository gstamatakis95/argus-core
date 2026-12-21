# Design overview

Status: current design as of 21 December 2026. Start here. This page says what is decided, what is built, and what is still being worked out. The numbered docs hold the detail.

**In one sentence:** agents turn transcripts, pages and company filings into a bitemporal ontology and instance graph; Postgres (one instance, RDS in production) is the only source of truth; OpenSearch answers text and vector search; a transactional outbox relay keeps OpenSearch in step without Kafka; everything runs end to end on a laptop in Kubernetes, and in production on Cloudflare (edge) and AWS (data and compute), observed with Datadog.

## The system at a glance

[![Diagram: The system at a glance](diagrams/00-design-overview/01-system-glance.svg)](diagrams/00-design-overview/01-system-glance.d2)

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
| Live demo: SEC EDGAR filings of the Dow 30, with Wikipedia and Wikidata as the offline scoring benchmark | **Decided** 21 Dec 2026 (it replaced the Wikipedia live demo), **plan only** ([26](26-edgar-live-demo.md)) | [The live demo](#the-live-demo-sec-edgar) |
| Runs locally in Kubernetes first, then Cloudflare (edge) and AWS (data, compute), and must always run locally end to end | **Decided** 21 Dec 2026 | [Deployment](#deployment-local-kubernetes-first-then-cloudflare-and-aws) |
| One repository, two areas: `core/` (logic, interfaces, UI, lab) and `platform/` (API, MCP, adapters, hosting); core never depends on platform | **Decided** 21 Dec 2026; boundary **planned** in [24](24-core-and-platform.md), not moved yet | [Core and platform](#one-repository-two-areas-core-and-platform) |
| Citus schema, distribution key, traversal limits | **Out of the plan**: George stopped the Citus test on 21 Dec 2026; one Postgres (RDS) until sharding is really needed | [Graph queries](#graph-queries-without-a-graph-database) |
| Hosting: Cloudflare edge (Worker, DOs, Queues, R2, Access, Tunnel), AWS data tier (RDS, OpenSearch, k3s, Bedrock), Datadog, Terraform for all of it | **Decided** 21 Dec 2026, **plan only** ([24](24-core-and-platform.md) section 6, setup steps in [25](25-integrations-setup.md)) | [Deployment](#deployment-local-kubernetes-first-then-cloudflare-and-aws) |
| The code on `main` | **Still Neo4j-only** ([22](22-neo4j.md)). Moving it back to Postgres + OpenSearch has not started | [What changes in the code](#what-changes-in-the-code) |

## The agent pipeline

[![Diagram: The agent pipeline](diagrams/00-design-overview/02-agent-pipeline.svg)](diagrams/00-design-overview/02-agent-pipeline.d2)

As built and measured: [04](04-implementation.md), [09](09-consensus-discovery.md), [11](11-knowledge-passes.md), [15](15-valid-time-from-claude.md), [21](21-active-learning.md). Gates: [02](02-evaluation-criteria.md). None of this changes with the storage move.

## The data model

[![Diagram: The data model](diagrams/00-design-overview/03-data-model.svg)](diagrams/00-design-overview/03-data-model.d2)

Every row has a valid interval and a transaction interval. The `versions` log is the record; the ordinary tables are its projection of what is believed now.

## The bitemporal model

[![Diagram: The bitemporal model](diagrams/00-design-overview/04-bitemporal-model.svg)](diagrams/00-design-overview/04-bitemporal-model.d2)

- **Valid time** `[valid_from, valid_to)`: when the statement held in the world, read from the text or from Wikidata qualifiers.
- **Transaction time** `[tx_from, tx_to)`: when the service believed it. Set by the store only.
- A read at `(valid_at, tx_at)` answers "what did we believe at `tx_at` about the world on `valid_at`?". Built and gated (17 of 17 temporal gates) in [13](13-bitemporal.md).

Today the intervals are ISO-8601 strings that compare as text on any backend. On Postgres the proposal is to keep both as `tstzrange` columns with GiST indexes, so a past read is two range predicates. On OpenSearch they are `date_range` fields, as they were in [14](archive/14-past-reads-from-elasticsearch.md).

## What lives where

[![Diagram: What lives where](diagrams/00-design-overview/05-lives-where.svg)](diagrams/00-design-overview/05-lives-where.d2)

| Data | Lives in | Why |
| --- | --- | --- |
| Versions log, current rows, op log, locks, review decisions, team workflow | Postgres | A schema change applies all its ops or none; a lock must hold against a concurrent agent; entity resolution must read its own writes at once |
| Edge rows (subject, predicate, object, both intervals) | Postgres, indexed both ways | Traversal and paths run as recursive SQL (see [Graph queries](#graph-queries-without-a-graph-database)) |
| Full-text and vector search, list facets, 1-hop neighbourhoods | OpenSearch | Read-heavy, no transactions, scales by shards and replicas. Embeddings live here only (no pgvector) |
| Past reads at scale | Postgres for exact answers; OpenSearch `versions` index for search and lists in the past | Both carry the same intervals; parity tests as in [14](archive/14-past-reads-from-elasticsearch.md) |
| Caches, and later a graph index | Redis | Optional. Nothing is lost if Redis is emptied: it is rebuilt from the outbox and the versions log |

This is close to the design of 16 December ([12](archive/12-elasticsearch-and-cdc.md), [14](archive/14-past-reads-from-elasticsearch.md)), with Debezium and Kafka replaced by the relay, and with Citus and read replicas as the way to scale Postgres.

## Write path: one transaction, then the relay

[![Diagram: Write path: one transaction, then the relay](diagrams/00-design-overview/06-write-path-one-transaction-then.svg)](diagrams/00-design-overview/06-write-path-one-transaction-then.d2)

Rules (proposed; the exact schema is settled when the Postgres backend is written, step M4 of [24](24-core-and-platform.md)):

1. Every change writes its outbox row in the **same transaction** as the change. There is no second write that can fail on its own.
2. The relay wakes on `LISTEN/NOTIFY` and polls every second as a fallback. Several relays can run: `SKIP LOCKED` hands each a different batch.
3. Documents are keyed by version id and indexed with an external version, so replays and out-of-order delivery are harmless.
4. On Citus the outbox is distributed by the same key as the rows it describes, so the write stays a single-shard transaction. The relay reads each shard's outbox on its own.
5. The relay is a long-running process, not a batch job. Its lag (oldest unrelayed row) is a metric with an alert. Debezium measured about 0.5 s on 16 December; the relay should match that.

Readers who need their own writes (agents during a run, a person after an edit) read Postgres. Search and lists may lag by about a second.

## Read paths

[![Diagram: Read paths](diagrams/00-design-overview/07-read-paths.svg)](diagrams/00-design-overview/07-read-paths.d2)

| Query | Served by | Status |
| --- | --- | --- |
| Point read, current state, writes | Postgres primary | Design |
| Screens, exports, time travel at a point | Postgres read replica | Design |
| Full-text, vector, hybrid (reciprocal rank fusion), facets | OpenSearch | Built before on Elasticsearch 9.5.8 ([12](archive/12-elasticsearch-and-cdc.md)); to be ported to OpenSearch |
| 1-hop neighbourhood | OpenSearch neighbourhood doc, or one indexed Postgres query | Design |
| 2 to 3 hops, shortest paths, both time axes | Recursive CTE on Postgres | Design; to be measured on the demo data |
| Deeper or very wide traversal | Redis graph index | **Option** for later |

## Graph queries without a graph database

George expects near-arbitrary graph queries. The plan is to answer them in SQL and measure where that stops working.

[![Diagram: Graph queries without a graph database](diagrams/00-design-overview/08-graph-queries-without-graph-database.svg)](diagrams/00-design-overview/08-graph-queries-without-graph-database.d2)

- **Distribution key**: `entity_id` for entities, their versions, their outgoing edges and their outbox rows, so one entity and everything hanging off it sit on one shard. The schema is small and copied to every node as reference tables.
- **Traversal**: one hop is a colocated join. More hops are a recursive CTE, which on Citus crosses shards at each hop. Whether that is fast enough at 2, 3 and more hops was being measured by a Citus test, which George stopped on 21 December 2026 before a verdict.
- **Single instance first**: the demo runs on one Postgres with the same schema and distribution switched off, so moving to Citus is `create_distributed_table` plus a copy, not a redesign.

Citus is therefore a proposal kept for later, not part of the current plan. Multi-hop latency will first be measured on single-instance Postgres with the demo data.

## Scaling path

[![Diagram: Scaling path](diagrams/00-design-overview/09-scaling-path.svg)](diagrams/00-design-overview/09-scaling-path.d2)

The Redis graph index would follow the pattern Netflix describes for its real-time distributed graph and graph abstraction: adjacency kept in a fast key-value tier beside the system of record, written from the same change stream, and used only for traversal. For us that would mean, per entity and edge type, a sorted set of neighbours scored by `tx_from`, with each member carrying its valid and transaction intervals, written by the outbox relay. A past read filters on the intervals; Postgres stays the record and can rebuild Redis at any time. This is an option, not a decision; the Citus thread is researching it and comparing its traversal latency with Citus.

## No batch jobs

[![Diagram: No batch jobs](diagrams/00-design-overview/10-no-batch-jobs.svg)](diagrams/00-design-overview/10-no-batch-jobs.d2)

- The historical backfill is a replayer feeding the same queue as live data, so there is one code path.
- The relay runs all the time and works in small batches. It is not a nightly job.
- Base backups of Postgres are upkeep of the store, started by an alarm, not data jobs.
- The EDGAR backfill is the same: a replayer over the submissions lists feeding the live queue. A full Wikidata dump load (158 GB, benchmark only) is in no phase.

## Deployment: local Kubernetes first, then Cloudflare and AWS

The same images and the same Worker code run locally and in the cloud. Local is not a toy: every change must keep working on a laptop, end to end, with no cloud account.

[![Diagram: Deployment: local Kubernetes first, then Cloudflare and AWS](diagrams/00-design-overview/11-deployment-local-kubernetes-first-then.svg)](diagrams/00-design-overview/11-deployment-local-kubernetes-first-then.d2)

- **Decided** (George, 21 December 2026): a hybrid. Cloudflare is the edge (DNS, CDN, WAF, Access, Turnstile, the UI, the edge gateway, the Wikipedia tap and per-page debounce on Durable Objects, Queues, R2, Tunnel). AWS holds the data and the Python app (RDS for PostgreSQL, OpenSearch Service, k3s on EC2, Bedrock). OpenSearch replaces Elasticsearch everywhere, local included. About $120 a month ([24](24-core-and-platform.md) sections 6.0 and 6a).
- **Decided**: all infrastructure is Terraform in `platform/deploy/terraform/` (AWS, Cloudflare and Datadog providers), applied only from a protected GitHub Actions job, with no secrets in the repository ([24](24-core-and-platform.md) section 6b).
- **Decided**: Datadog observes everything: APM, logs, LLM Observability, Database Monitoring, RUM, monitors and SLOs as code ([24](24-core-and-platform.md) section 6c).
- **Superseded**: doc 23's self-hosted Postgres and Elasticsearch in Cloudflare Containers. Its data, time mapping, gates and edge design still hold.

## One repository, two areas: core and platform

George's rule (21 December 2026): the logic, the interfaces, the UI and local experiments (algorithms, data structures, POCs, agent loops) must never depend on MCP, routing, deployment or infrastructure. He then chose to keep both in this repository, as two areas, rather than move the service to [gstamatakis95/argus](https://github.com/gstamatakis95/argus), which is left as it is.

[![Diagram: One repository, two areas: core and platform](diagrams/00-design-overview/12-one-repository-two-areas-core.svg)](diagrams/00-design-overview/12-one-repository-two-areas-core.d2)

- Dependencies point one way, enforced by import-linter and by a CI job that installs and tests `core/` alone.
- `ontosvc lab` runs the core alone (SQLite, the UI, the recorded fixture). `make up` runs the platform on local kind. Both must always work.
- All Cloudflare, AWS and Datadog infrastructure is Terraform, deployed from GitHub Actions (OIDC for AWS, scoped tokens as environment secrets for Cloudflare and Datadog), and nothing account-specific is committed, so the repository can be open-sourced.
- Code from argus (the edge Worker shell, Cloudflare and Datadog Terraform, local-run tools) is borrowed and adapted ([24](24-core-and-platform.md) section 2a).
- The layout, the module-by-module mapping, the interfaces I1 to I6, the AWS security design and the order of the move are in [24](24-core-and-platform.md). Plan only: nothing has moved yet.

## The live demo: SEC EDGAR

[![Diagram: The live demo](diagrams/26-edgar-live-demo/01-overview.svg)](diagrams/26-edgar-live-demo/01-overview.d2)

- **Why EDGAR** (George agreed, 21 December 2026): filings are public and live, the schema has to be discovered from the text, and facts change and contradict each other over time (restatements, guidance, executives, deals). Wikipedia and Wikidata stay as the offline scoring benchmark ([23](23-wikipedia-live-demo-on-cloudflare.md)).
- **Slice**: the Dow 30. About 560 filings a year for the LLM, once bank prospectus supplements are filtered out (*measured*: 47,383 filings in a year, 38,382 of them `424B2`).
- **Time**: transaction time is the SEC acceptance timestamp; valid time is the XBRL period or the event date. A later filing with a different value for the same period is a correction on the transaction axis (Apple alone: 431 such periods in its XBRL history).
- **Numbers from XBRL with no LLM; narrative from the LLM**, only on 8-K items, press releases and changed 10-K and 10-Q sections.
- **Edge**: a poller, a pacing object (5 requests a second, half the SEC limit, with a declared User-Agent from config) and one object per filing on Cloudflare; the worker on AWS pulls from the Queue.
- **Cost**: about $0.20 to backfill a quarter and about $1 a year live, inside the $3.30 left. Gates E1 to E7 are in [26](26-edgar-live-demo.md) section 8.

## What changes in the code

The code on `main` stores everything in Neo4j. Nothing below has started.

[![Diagram: What changes in the code](diagrams/00-design-overview/14-changes-code.svg)](diagrams/00-design-overview/14-changes-code.d2)

1. Bring `SqlBackend` up on Postgres again, with rows keyed by `entity_id` and the outbox table written in the same transaction.
2. Port the Elasticsearch read models and hybrid search removed in PR 22 to OpenSearch (`core/src/ontosvc/search/elastic.py`, `views.py`, `asof.py`, `history.py` and their tests are in git history at commit `134d945`), fed by the relay instead of Debezium and Kafka.
3. Write the relay (`ontosvc relay run`) with its lag metric.
4. Replace the Neo4j services in `docker-compose.yml` and CI with Postgres and OpenSearch; add the kind setup (moves to `platform/`, [24](24-core-and-platform.md)).
5. Keep the embedded SQLite store for tests and offline evaluations.
6. Keep every gate green: the synthetic-gold gates, 17 temporal gates, 13 knowledge gates, active-learning gates, and the OpenSearch parity tests.

## Decision log

| Date | Decision | Docs |
| --- | --- | --- |
| 21 Dec 2026 | Live demo moves to SEC EDGAR (Dow 30); Wikipedia and Wikidata kept as the offline scoring benchmark | [26](26-edgar-live-demo.md) |
| 21 Dec 2026 | Hosting: Cloudflare at the edge (Worker, DOs, Queues, R2, Access, Tunnel), AWS for data and compute (RDS, OpenSearch instead of Elasticsearch, k3s, Bedrock), Datadog for observability; Citus test stopped | [24](24-core-and-platform.md) |
| 21 Dec 2026 | One repository with two areas, `core/` and `platform/` (argus not used); all infrastructure as code, safe to open-source | this doc, [24](24-core-and-platform.md) |
| 21 Dec 2026 | No graph database. Postgres (single, then Citus) is the source of truth; Elasticsearch for text and vector search (no pgvector, demo included); outbox relay, no Kafka; Redis optional; no batch jobs; local k8s first, Cloudflare later, always runnable locally; Wikipedia demo | this doc, [23](23-wikipedia-live-demo-on-cloudflare.md) |
| 17 Dec 2026 | Neo4j alone for everything (built 19 Dec, PR 22). **Superseded** on 21 Dec | [22](22-neo4j.md) |
| 17 Dec 2026 | Demo scope: file drop, Ask chat, change alerts, standards alignment, active learning, timeline. No live connectors, no multi-tenant or SSO | [16](16-ask-the-graph.md) to [21](21-active-learning.md) |
| 16 Dec 2026 | Bitemporal on everything, derived data included; source deletion cascades | [13](13-bitemporal.md) |
| 16 Dec 2026 | Postgres as small as possible; Elasticsearch read side via Debezium and Kafka. **Superseded** on 17 Dec (storage) and 21 Dec (sync) | [12](archive/12-elasticsearch-and-cdc.md), [14](archive/14-past-reads-from-elasticsearch.md) |
| 15 Dec 2026 | Human review never blocks: output is available at once, tagged UNREVIEWED | [04](04-implementation.md) |
| 15 Dec 2026 | Python service on Postgres with pgvector. **Superseded** for storage | [03](03-architecture.md) |

## Open questions

1. The contact address for the SEC User-Agent, and the EDGAR slice and backfill depth ([26](26-edgar-live-demo.md) section 9).
2. Is multi-hop traversal on one Postgres fast enough on the demo data, and from how many hops is a Redis graph index worth it? (to be measured in step M4 of [24](24-core-and-platform.md))
3. Edge details still open in [24](24-core-and-platform.md) section 8: TypeScript at the edge, AI Gateway in front of Bedrock, the AWS region.
4. Freshness target for search after a write: is about one second acceptable?
5. LLM budget for the demo beyond the $3.30 left.
