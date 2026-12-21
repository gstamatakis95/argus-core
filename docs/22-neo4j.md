# Neo4j as the only store

> **Superseded (21 December 2026).** George ruled out graph databases. Postgres (single, then Citus) is the source of truth, Elasticsearch handles text and vector search, and an outbox relay syncs them. See [00-design-overview.md](00-design-overview.md). This doc still describes what the code on `main` runs until the move back is built.

Status: built 19 December 2026 on branch `claude/project-thread-7uzjq3`. Replaces Postgres, Elasticsearch and the Debezium change stream described in [12](12-elasticsearch-and-cdc.md) and [14](14-past-reads-from-elasticsearch.md); those two docs are kept as history.

George's decision (17 December 2026, confirmed on a decision card): one database, Neo4j, for everything. Keep both time axes on every row, cascade on deletion of a source, full-text and vector search, and time travel.

## What changed in one picture

```mermaid
flowchart LR
  subgraph Before["Before: three systems and a pipe"]
    API1["API and agents"] -- writes --> PG[("Postgres<br/>rows, versions log, op log")]
    PG -- "WAL" --> DBZ["Debezium<br/>Kafka Connect"] --> K[("Kafka<br/>onto.cdc")] --> P["projector"] --> ES[("Elasticsearch<br/>8 read models,<br/>per-point sets")]
    API1 -- "lists, search, past" --> ES
  end
  subgraph After["After: one database"]
    API2["API and agents"] -- "writes, reads, search, paths" --> N[("Neo4j 2026.11<br/>rows as nodes, links as relationships,<br/>versions log, search nodes with<br/>full-text and vector indexes")]
  end
  Before ~~~ After
```

| | Before | After |
| --- | --- | --- |
| Containers in `docker compose` | 5 (postgres, elasticsearch, kafka, connect, api) | 2 (neo4j, api) |
| Consistency of reads | eventual (about 0.5 s behind writes) | read your writes: a search refreshes from the versions log before it answers |
| Past reads | ES `versions` index plus read models per point, built in the background | snapshot in memory from the versions log in Neo4j, kept for the 8 most recent points |
| Search | ES BM25 + kNN, fused client side | Neo4j full-text (Lucene) + vector (HNSW) indexes, same fusion |
| Path between two entities | not available | `GET /ui/instances/paths?a=&b=` with Cypher `ALL SHORTEST` |
| Embedded store for tests, evals, a one-person demo | SQLite | SQLite (unchanged) |
| Code removed | | `search/elastic.py`, `cdc.py`, `history.py`, `asof.py`, `views.py`, the Postgres and CDC tests, 3 benchmark scripts (about 3,700 lines) |

## How the code reaches the database

The service code was written against SQLAlchemy tables. It still is: the tables stay the schema, and every query is a SQLAlchemy expression. What changed is that `Store` no longer hands them to a SQL engine. It hands them to a backend, and the Neo4j backend compiles them to Cypher.

```mermaid
flowchart TB
  subgraph Callers
    A["population, review, team, alerts,<br/>ask, timeline, uploads ..."]
  end
  A -- "st.rows(T, T.c.status == 'committed', order=...)<br/>st.insert / update / delete<br/>st.count / agg / group / distinct" --> S["Store<br/>bitemporal rules, op log,<br/>acting(), views"]
  S -- "now" --> B{"backend"}
  S -- "S.view(valid_at, tx_at)" --> M["MemBackend<br/>snapshot of one point,<br/>built from the versions log"]
  B -- "neo4j://..." --> N["Neo4jBackend<br/>db/expr.py compiles<br/>expressions to Cypher"]
  B -- "sqlite://..." --> Q["SqlBackend<br/>SQLAlchemy on SQLite"]
  M -. "same expressions,<br/>evaluated in Python" .- X["db/expr.py evaluator<br/>(SQL three-valued logic)"]
```

One interface, three implementations (`src/ontosvc/db/backends.py`):

| Method | Returns |
| --- | --- |
| `select(table, where, order, limit, cols)` | rows as dicts, every column present |
| `count`, `agg`, `group` | counts, min/max, distinct keys with counts |
| `insert(table, rows)` | rows as stored, defaults and generated numbers filled in |
| `update(table, where, values)`, `update_rows(...)` | keys changed, or the changed rows |
| `delete(table, where)` | keys removed |

The expression compiler (`src/ontosvc/db/expr.py`) handles what the code base uses: comparisons, `IS NULL`, `IN`, `LIKE`/`ILIKE` (as regular expressions), `contains`/`startswith`/`endswith`, `AND`/`OR`/`NOT`, `lower`, `upper`, `coalesce`, `substr`, `length`, string concatenation, labels, literals and bound parameters. Missing values sort last when ascending, as in Postgres. Anything else raises `Unsupported` instead of guessing; no caller hits it.

## The data model in Neo4j

```mermaid
flowchart LR
  E1(["entities<br/>Acme Corp"]) 
  E2(["entities<br/>Pro plan"])
  F(["assertions<br/>on_plan"]) -- SUBJECT --> E1
  F -- OBJECT --> E2
  V(["evidence"]) -- SUPPORTS --> F
  V -- QUOTES --> D(["documents<br/>call-0412"])
  C(["chunks"]) -- PART_OF --> D
  G(["segments"]) -- PART_OF --> D
  MN(["mentions"]) -- MENTIONS --> E1
  MN -- IN --> D
  F2(["assertions<br/>duplicate"]) -- MERGED_INTO --> F
  E3(["entities<br/>ACME"]) -- MERGED_INTO --> E1
  VS(["versions<br/>vid, kind, id,<br/>valid_from/to, tx_from/to, data"])
  OP(["oplog<br/>seq, op, payload"])
  BL(["blobs<br/>sha256, text"])
```

- Every row is a node labelled with its table name (`entities`, `assertions`, `versions`, ...). Every node carries `_ns`, a namespace, so several independent stores can share one database (the tests use this; the service uses the default `main`).
- Each table gets composite indexes on `(_ns, column)` for its primary key and the columns that are filtered on. They are created on first use.
- References between rows are also relationships (the ten links in the picture). They are written in the same statement as the row, so the graph and the columns never disagree. Code that only filters on columns does not need them; path queries and anyone opening Neo4j Browser do.
- JSON columns are stored as strings and decoded on read. Generated numbers (`oplog.seq`, `versions.vid`) come from a `_counter` node updated inside the same transaction.
- Writes take one lock per process, as SQLite writes did, so the op log sequence is gapless.

### The write path

```mermaid
sequenceDiagram
  autonumber
  participant C as caller
  participant S as Store
  participant N as Neo4j (one transaction)
  C->>S: st.update(assertions, id, status="committed")
  S->>N: MATCH rows, SET n += $vals, RETURN properties(n)
  S->>N: close the open version (tx_to = now)
  S->>N: CREATE the new version (tx_from = now, prev_vid)
  S->>N: CREATE oplog entry (seq from _counter)
  S->>N: links: delete old SUBJECT/OBJECT..., MERGE new ones (one statement)
  N-->>S: commit
  S-->>C: row as stored
  Note over S: backend.generation += 1<br/>(search notices at once)
```

After merging round trips into single statements (links in one `CALL` subquery per direction, inserts and updates returning the stored rows), 50 new entities take 0.38 s and 50 updates 0.28 s on a local Neo4j, against about 1.9 s before.

## Both time axes

Nothing about the bitemporal model changed ([13](13-bitemporal.md)). The `versions` log is the record; the tables hold the open versions; writes go through `Store.insert/update/delete`; `S.view(valid_at, tx_at)` gives a read-only view of any point.

```mermaid
flowchart LR
  R["request with valid_at / tx_at"] --> V["S.view(point)"]
  V --> K{"snapshot for<br/>this point cached?"}
  K -- yes --> M["MemBackend"]
  K -- no --> L["read versions where<br/>tx_from <= tx_at < tx_to<br/>and valid time holds"] --> M
  M --> A["same Store methods,<br/>same expressions,<br/>evaluated in Python"]
```

- A snapshot is filled table by table on first use, and kept for the 8 most recent points. A point in the past never changes; a snapshot of "now" on the transaction axis is keyed by the newest write too, so it never serves stale rows.
- The old SQLite file per point and the Elasticsearch per-point read models are gone.
- `GET /temporal/es` became `GET /temporal/cypher`: it returns the Cypher that selects the versions visible at a point, with parameters, so a person can run it in Neo4j Browser.

Cascade on deletion of a source (`DELETE /documents/{id}?purge=`) works as before: derived facts lose their support and are retracted by new versions; with `purge` the source text in `blobs` is removed.

## Search

```mermaid
flowchart TB
  subgraph Write
    W["any write"] --> VL[("versions log")]
  end
  subgraph Refresh["refresh (before every search, cheap when nothing changed)"]
    G{"backend generation<br/>changed?"} -- no --> Skip["skip"]
    G -- yes --> CUR["versions with tx_from or tx_to<br/>after the cursor (5 s overlap)"]
    CUR --> DEP["dependency map (project.py):<br/>which documents they touch"]
    DEP --> BLD["rebuild those documents:<br/>head, body, f_* filters, vector"]
    BLD --> SN[("_search_entities, _search_facts,<br/>_search_chunks, _search_documents,<br/>_search_schema nodes")]
  end
  subgraph Query
    Q["search('acme renewal', kinds, filters)"] --> FT["Cypher SEARCH ... FULLTEXT INDEX<br/>(Lucene, standard-folding)"]
    Q --> VE["Cypher SEARCH ... VECTOR INDEX<br/>WHERE n._ns = $ns"]
    FT --> RRF["reciprocal rank fusion, k = 60"]
    VE --> RRF
    RRF --> RES["results with the document JSON"]
  end
  VL --> G
  SN --> FT
  SN --> VE
```

- The same five kinds as before: entities, facts, chunks, schema elements, documents. The documents themselves are built by the same code (`search/project.py`), so results look the same.
- One full-text index on `(head, body)` and one vector index on `vector` per kind, queried with the Cypher 25 `SEARCH` clause. The vector index declares `_ns` as a filter property so filtering happens inside the index; filters on other fields are applied in the same statement.
- Freshness: every search calls `refresh()` first. It costs one integer comparison when this process has not written since (the backend counts commits), and at most one small query every 2 seconds to notice writes from other processes. A person always finds what they have just written; there is no "x-onto-sync" wait any more.
- A search at a past point of transaction time (`tx_at`) runs on an in-process index built from that point's snapshot (the 4 most recent points are kept). Periods on that axis are refused with 400, as before.
- On SQLite the in-process index is used for everything, as it was before Elasticsearch.
- `ontosvc search reindex` rebuilds the search nodes from scratch; `ontosvc search status` shows document counts per kind against row counts.

## Paths between entities

New, because the data is now a graph: `GET /ui/instances/paths?a=<entity>&b=<entity>&max_hops=4` returns up to three shortest paths through facts (`(a)-[:SUBJECT|OBJECT]-(fact)-[:SUBJECT|OBJECT]-(b)...`). On Neo4j it is one `ALL SHORTEST` query; under a time-travel view or on SQLite it is a breadth-first search in process over the same rows.

## Running it

```bash
docker compose up -d              # neo4j:2026.11 and the API on http://127.0.0.1:8000
# or against your own Neo4j:
export ONTOSVC_DATABASE_URL="neo4j://neo4j:<password>@localhost:7687"   # optional ?ns=<name>
ontosvc serve
ontosvc db status                 # what the store holds
ontosvc db copy sqlite:///demo.db neo4j://neo4j:<password>@localhost:7687   # move an existing store
```

URL forms: `neo4j://`, `neo4j+s://`, `bolt://`, `bolt+s://`, with an optional database path and `?ns=` namespace. `pip install -e ".[neo4j]"` adds the driver.

## How it is tested

```mermaid
flowchart LR
  subgraph CI
    T1["job test<br/>SQLite store<br/>full pytest + 5 evals"] 
    T2["job neo4j<br/>Neo4j service container<br/>ONTOSVC_MEMORY_STORE_URL set:<br/>every store a test opens is a<br/>fresh namespace in Neo4j"]
  end
  T2 --> P["full pytest on Neo4j,<br/>eval-temporal --strict,<br/>eval-knowledge"]
  T1 --> N["tests/test_neo4j.py:<br/>URL parsing, expression compiler,<br/>links and merges, time travel and<br/>cascade, search, paths"]
```

- `ONTOSVC_MEMORY_STORE_URL=neo4j://...` makes every in-memory store (`sqlite://`) that tests and evals open land in Neo4j under a random namespace, wiped at exit. That runs the whole suite and the evals against Neo4j without touching a test.
- `ONTOSVC_TEST_NEO4J_URL` enables `tests/test_neo4j.py`.
- The browser suites (`tests/ui/*.js`) are not in CI; see the results section.

## Results

Measured on the final code, 19 December 2026, Neo4j 2026.11.0 community in a local container:

| Check | Embedded SQLite | Neo4j |
| --- | --- | --- |
| `pytest` (182 tests) | 178 pass, 4 skipped (the Neo4j-only tests) | 182 pass |
| `ontosvc eval` SaaS and insurance against the committed baselines | pass, no regression | not run (CI runs them on SQLite) |
| `ontosvc eval-temporal --strict` | 17 of 17 gates | 17 of 17 gates |
| `ontosvc eval-knowledge` | pass | pass |
| `ontosvc eval-active --strict` | pass (see the note below) | not run |
| Browser suites (11) | 11 pass | 11 pass (with `SETTLE_MS=2000`) |
| Agents over 15 SaaS calls (discovery + population) | 0.7 s | 5.4 s |
| 40 review tags, one by one | 0.16 s | 1.1 s |

```mermaid
xychart-beta
  title "Time for 40 review tags (s)"
  x-axis ["SQLite", "Neo4j"]
  y-axis "seconds" 0 --> 1.5
  bar [0.16, 1.1]
```

Neo4j is slower than an embedded file for many small writes: each statement is a network round trip (about 1 ms here), and a review tag is about 15 statements. It is fast enough for people clicking; bulk loads go through `insert_many` and `db copy`, which batch.

Two things found on the way:

- With no order asked for, Neo4j returns nodes in no fixed order, while SQLite returns them in insertion order. Code that took "the first" row picked a different one on Neo4j (the alerts demo seed chose another account; a fact's first quote changed). Every node now carries `_ord`, its insertion time in nanoseconds, and an unordered read sorts by it.
- `ontosvc eval-active --strict` gate A4 (calibration error at most 0.05) moves between 0.041 and 0.063 from run to run, on main as well as here. Part of it was fact ids being random (the spot-check lottery orders by a hash of the id); the eval now names facts by content. The rest comes from the agents themselves producing slightly different worlds between runs; not chased here.

## Not built, and limits

- The Neo4j Ontology Graph Specification (November 2026) is a natural export target for the schema; not built.
- One write lock per process: several API processes writing at once are serialised by Neo4j's own locking only, which keeps rows correct but can let two processes allocate op log numbers out of commit order. The service runs as one process today.
- Snapshots of past points live in process memory; a very large graph read at many different past points would want a bound by size, not by count.
- The versions log grows forever, as before; pruning is not built.
- Community edition has one database; namespaces give separate stores inside it.
