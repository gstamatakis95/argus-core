# Plan: a live Wikipedia demo of the bitemporal graph, hosted on Cloudflare

Status: plan only, 21 December 2026. No code and no infrastructure were changed. Every number marked *measured* was measured on 21 December 2026 from this project's cloud container. Every number marked *estimate* still has to be checked in Phase L.

Revised 21 December 2026, after George asked whether "Postgres-D1" could keep everything on Cloudflare, and said he is happy to pay for Containers and self-host Postgres, and Citus if needed. D1 is still SQLite only, so the plan now self-hosts Postgres in a Cloudflare Container, with its write-ahead log and base backups in R2 (section 3a). PlanetScale is kept as the fallback.

Revised again the same day, after two more decisions from George. First, the demo matches the full system's split: Postgres holds the data and Elasticsearch, in its own Container, does text and vector search. pgvector is dropped. A transactional outbox relay keeps Elasticsearch in step without Kafka (section 3b). Second, the whole stack must first work on a local Kubernetes cluster before it moves to Cloudflare, and it must always stay playable locally (section 3c).

George's goal (21 December 2026): test the bitemporal graph on a Wikipedia dataset first, then ingest live Wikipedia edits as they happen. Host it on Cloudflare only, if that is possible. Start with a single Postgres instance for the demo and move to Citus later.

Constraints carried over from earlier decisions: no graph database; Postgres is the store; Elasticsearch does search; Redis is available but not required; Kafka is strongly discouraged; avoid batch jobs; about $3.30 of LLM budget is left.

## The answer in short

1. **Everything can run on Cloudflare, Postgres included, if we run Postgres ourselves.** Cloudflare has no Postgres product: D1 is SQLite, and its Postgres route (Hyperdrive) only connects to databases hosted elsewhere. Containers have no persistent disk either. But a Container on the `durable_object` scheduling policy can run Postgres. It ships its write-ahead log to R2 continuously and takes base backups and filesystem snapshots, and on restart it restores from them. A crash loses at most the last `archive_timeout` of commits (10 to 60 seconds), and a planned host drain loses nothing. The ingest pipeline replays the lost window from its own R2 archive, so Wikipedia data is not lost at all (section 3a). **Citus on Containers is blocked for now:** a Citus coordinator needs direct TCP to its workers, and Cloudflare does not document any container-to-container networking. PlanetScale Postgres, bought through the Cloudflare dashboard, stays as the fallback if the restore drill fails.
2. **Our Python service runs in Cloudflare Containers, not in Workers.** Python Workers (Pyodide) can run FastAPI now, but `ontosvc` depends on threads, SciPy, rdflib/pySHACL, SQLAlchemy with a database driver, and long extraction calls. Workers suit the thin edge pieces: stream tap, debounce, gating, queue consumers, static UI and read routes.
3. **Kafka is not needed.** Queues and Durable Objects do the job of the event bus. **Elasticsearch runs in its own Container** and does all text and vector search, as in the full system. An outbox table in Postgres, written in the same transaction as the data, is relayed to Elasticsearch by a small process next to Postgres (section 3b). Elasticsearch is a read model: if it is lost, it is rebuilt from its snapshot in R2 plus the outbox. Redis is not needed: KV and Durable Objects cover caching.
4. **Local Kubernetes comes first and always keeps working.** The same images (Postgres with WAL-G, Elasticsearch, ontosvc) run on a local `kind` or `k3d` cluster, MinIO stands in for R2, and the Workers code runs in `workerd` through Miniflare. A recorded event file lets the demo play offline with no Cloudflare account and no model calls (section 3c).
5. **Wikidata first, then infoboxes, and the LLM only for prose.** Wikidata statements carry their own valid time (`P580` start time, `P582` end time, `P585` point in time) and cost nothing to ingest. Calling the LLM on every English Wikipedia edit would cost about $30 a day even when it reads only the changed paragraphs. The demo slice with the gates in this plan costs a few cents a day.
6. **Valid time comes from the world (qualifiers or text). Transaction time is the revision timestamp:** the moment Wikipedia started believing the claim. A revert is a correction on the transaction axis, not a change in the world. This makes "what did Wikipedia say about X on 1 March 2025" a native as-of query.
7. **There is one pipeline, not a batch job plus a stream.** The historical backfill is a replayer that feeds old revisions, in timestamp order, into the same queue the live stream uses.

```mermaid
flowchart LR
  subgraph Sources["Wikimedia"]
    ES["EventStreams<br/>recentchange (SSE)"]
    WD["Wikidata<br/>entity JSON, SPARQL"]
    WP["Wikipedia<br/>revisions, diffs (REST)"]
  end
  subgraph CF["Cloudflare"]
    TAP["Stream tap<br/>Durable Object"]
    DEB["Per-page debounce<br/>Durable Objects"]
    Q["Queues"]
    GATE["Gate Worker<br/>Wikidata, infobox, LLM?"]
    SVC["ontosvc<br/>Container (Python)"]
    UI["Workbench UI<br/>Workers static assets"]
    R2[("R2<br/>raw event archive")]
    PG[("Postgres 18<br/>self-hosted in the same Container,<br/>WAL and backups in R2")]
    OBX["Outbox relay<br/>(in the app Container)"]
    ESC[("Elasticsearch<br/>own Container,<br/>snapshots in R2")]
  end
  ES --> TAP --> DEB --> Q --> GATE --> SVC --> PG
  TAP --> R2
  WD --> GATE
  WP --> SVC
  UI --> SVC
  PG -- "WAL every 15 s" --> R2
  PG -- outbox --> OBX --> ESC
  SVC -- "search" --> ESC
```

## 1. Data sources and the demo slice

### What exists, and what it costs to read

| Source | What it gives | Size or rate | Use in the demo |
| --- | --- | --- | --- |
| EventStreams `recentchange` | every edit on every wiki, as Server-Sent Events, resumable with `Last-Event-ID` | *measured:* 31.7 events/s on all wikis over 108 s; English Wikipedia article edits by people 0.61/s (about 53,000 a day); Wikidata edits by people 1.2/s | live feed, filtered to the slice at the tap |
| EventStreams `mediawiki.page_change.v1` | the same edits with revision ids, sha1, size and parent id | same rate | gives sha1, which detects reverts that restore an earlier text without fetching anything |
| Wikidata entity JSON (`Special:EntityData/Q…json`, also `?revision=`) | statements with qualifiers, references and ranks | one HTTP call per entity or revision | ground truth and free facts |
| Wikidata Query Service (SPARQL) | picks out the slice | *measured:* answered our queries without throttling | choosing the slice |
| Wikipedia REST (`/w/rest.php/v1/revision/{a}/compare/{b}`, page history) | diffs and old revisions | needs an authenticated client (see below) | the text for the LLM |
| Dumps | Wikidata `latest-all.json.gz` *measured* 158 GB; `latest-truthy.nt.gz` 72 GB; enwiki `pages-articles-multistream` 27 GB; `stub-meta-history` 125 GB (metadata only) | twice a month | **not needed for the demo.** Only for a later full-scale load (section 7) |

**Rate limits are a real constraint.** Our very first anonymous request to the Wikipedia API got HTTP 429, even with a descriptive User-Agent. The cloud container shares an egress IP, and Cloudflare Workers will too. Wikimedia's current limits are 10 requests a minute for anonymous clients with nothing to identify them, 200 a minute for a compliant User-Agent or a new OAuth user, and 2,000 a minute for established accounts, with at most 3 requests in flight. The plan therefore uses an **OAuth 2 client-credentials token** for every Wikipedia call, honours `Retry-After`, and keeps concurrency at 3. Wikidata entity JSON and SPARQL answered us without throttling. EventStreams also dropped our connection after about 108 seconds (curl exit 56), so the tap must reconnect with `Last-Event-ID`.

### The slice: S&P 500 companies and their one-hop neighbourhood

Business entities are the closest match to the customer-call domain the service was built for. They also change in ways that test both time axes: CEOs change, headquarters move, companies are acquired and renamed.

*Measured* on Wikidata (SPARQL, 21 December 2026):

| | Count |
| --- | --- |
| Current S&P 500 members (`P361` = `Q242345`, no end time) | 500 |
| ... with an English Wikipedia article | 496 |
| Statements on those 500 items | 50,986 |
| Statements with a time qualifier (`P580`, `P582` or `P585`) | 26,340 |
| CEO (`P169`) statements | 464, most with a start time |
| Distinct items one hop away (people, cities, parents, subsidiaries, products) | 6,689 |
| Item-to-item edges | 12,741 |

So the demo graph is about 7,200 entities and 13,000 edges at the start, with real history on both axes. The bitemporal store holds this easily on a $5 single node.

The **text** slice is smaller on purpose: the 496 company articles for live edits, and 100 of them for the historical text backfill (Phase 2). The 6,689 neighbours enter through Wikidata only, which is free.

A second slice that could be swapped in is football clubs and their managers and players. It has a much higher rate of change (transfers), but it is further from the customer domain. The slice is a config list of Wikidata ids, so it can change without changing the design.

## 2. How Wikipedia's time maps onto valid time and transaction time

```mermaid
flowchart TB
  subgraph Valid["Valid time: when it was true in the world"]
    V1["Wikidata qualifiers<br/>P580 start, P582 end, P585 point in time<br/>with their precision (year, month, day)"]
    V2["Infobox fields with dates<br/>e.g. 'key_people = Tim Cook (CEO, 2011–)'"]
    V3["Prose: Claude or the rule resolver<br/>'In March 2024 the company moved its HQ to…'"]
    V4["Nothing stated:<br/>valid_from unknown, lower bound = first revision<br/>time_source = assumed"]
  end
  subgraph Tx["Transaction time: when the record believed it"]
    T1["tx_from = timestamp of the revision<br/>that first asserted the claim"]
    T2["tx_to = timestamp of the revision<br/>that removed or corrected it"]
    T3["ingested_at = our wall clock<br/>(audit only, measures lag)"]
  end
  V1 & V2 & V3 & V4 --> F["one fact version<br/>(valid_from, valid_to, tx_from, tx_to)"]
  T1 & T2 & T3 --> F
```

### The rule

- **Valid time** is what the source says about the world. Wikidata qualifiers map one to one, and their precision is kept: precision 9 means year and 11 means day, so "2011" becomes the interval [2011-01-01, 2012-01-01) at year precision, not a fake exact day. Text goes through the extractor that already reads valid times (doc 15), with `time_source` set to `source:wikidata`, `source:infobox`, `backend` or `rules`.
- **Transaction time** is the revision timestamp (`rev_dt`). Our store mirrors what Wikipedia believed, so Wikipedia's revision history is the transaction axis. The existing replay clock (`evals/replay.py` `clock()`) already writes versions with a given transaction time, under the rule that the times arrive in increasing order. The replayer and the debouncer keep that order per page, and the write path takes `max(rev_dt, last_tx + 1 µs)` so that small out-of-order arrivals between Wikimedia's two data centres cannot break it.
- We keep our own wall clock as `ingested_at` on each version. It is for audit and to measure lag, and is never used for as-of reads.

The alternative, using our ingest time as transaction time, is purer but kills the best part of the demo: the backfill would put ten years of history at "today" on the transaction axis. We recommend the revision timestamp, with `ingested_at` beside it. This is a choice George may want to confirm (open question 1).

### What each kind of edit means

| Event | Example | Valid time | Transaction time | Store operation |
| --- | --- | --- | --- | --- |
| New fact about the world | "In 2026 X appointed Y as CEO" | from the text or `P580` | `rev_dt` | insert, with `_effective` date |
| The world changed | CEO statement gets `P582` = 2026-11-30 | closes `valid_to` | `rev_dt` | `update(..., _effective=…)` |
| Correction of a wrong claim | founding year 1977 changed to 1976 | unchanged (it was always 1976) | old version gets `tx_to = rev_dt` | plain `update` (correction) |
| Vandalism, then revert | CEO replaced by a joke for 3 minutes | none | believed for 3 minutes, then `tx_to` | shown on the transaction axis only, or never stored if it happens inside the debounce window |
| Page deleted | article removed | none | `tx_to` on everything derived from it | existing cascade (`cascade.py`) |
| Page moved or renamed | "Facebook, Inc." to "Meta Platforms" | the rename itself is a fact with a valid time | `rev_dt` | alias plus a `name` fact |
| Wikidata items merged | duplicate item redirected | none | `rev_dt` | existing `merged` status, `MERGED_INTO` |

```mermaid
stateDiagram-v2
  [*] --> Pending: edit arrives
  Pending --> Pending: more edits within 15 min (debounce)
  Pending --> Dropped: head sha1 = base sha1 (net no-op, revert inside window)
  Pending --> Extract: quiet for 15 min, or 60 min max
  Extract --> Believed: facts written, tx_from = rev_dt
  Believed --> Corrected: later revert or fix, tx_to = rev_dt of the fix
  Believed --> Ended: world change, valid_to set
  Dropped --> [*]
  Corrected --> [*]
  Ended --> [*]
```

The 15-minute debounce does two jobs. Most vandalism on popular pages is reverted within minutes, so it never reaches the LLM. A burst of edits by one editor becomes one diff from the first base revision to the last head. When the head sha1 equals the base sha1, the burst undid itself and costs nothing.

## 3. How each piece maps onto Cloudflare

```mermaid
flowchart TB
  subgraph Edge["Cloudflare Workers platform"]
    direction TB
    TAP["StreamTap DO<br/>holds the SSE connection,<br/>stores Last-Event-ID,<br/>alarm reconnects every 30 s if dead"]
    WL[("KV: watchlist<br/>~7,200 Wikidata ids,<br/>496 enwiki page ids")]
    ARC[("R2: raw events<br/>NDJSON per hour")]
    PD["PageDebouncer DO<br/>one per page,<br/>alarm after 15 quiet minutes"]
    RP["Replayer DO<br/>walks history cursors<br/>with alarms (backfill)"]
    QI[["Queue: page-jobs"]]
    QD[["Dead-letter queue"]]
    GW["Gate Worker (consumer)<br/>Wikidata diff, infobox parse,<br/>decides whether the LLM is needed"]
    QX[["Queue: text-jobs"]]
    API["API Worker<br/>routes, auth, static UI"]
    AI["Workers AI<br/>embeddings (EmbeddingGemma)"]
    ESR["es.internal route<br/>(Worker binding)"]
  end
  subgraph Ctr["Cloudflare Container (one instance, durable_object policy)"]
    SVC["ontosvc (FastAPI, unchanged Python)<br/>extraction, resolution, alerts, Ask,<br/>bitemporal writes"]
    PG[("Postgres 18<br/>data, versions, outbox<br/>localhost:5432")]
    WALG["WAL-G<br/>archive_command, restore_command"]
    OR["outbox relay process"]
  end
  subgraph Ctr2["Cloudflare Container (Elasticsearch DO)"]
    ESN[("Elasticsearch 9<br/>BM25 + kNN,<br/>versions index")]
  end
  BK[("R2: WAL segments,<br/>base backups,<br/>ES snapshots")]
  LLM["Claude API<br/>Haiku 5.5"]

  TAP -- filter --> WL
  TAP --> ARC
  TAP --> PD --> QI
  RP --> QI
  QI --> GW
  GW -- "structured facts (free)" --> SVC
  GW -- "prose changed" --> QX --> SVC
  QI -. "after 5 failures" .-> QD
  SVC --> LLM
  SVC -- "localhost" --> PG
  PG --> WALG --> BK
  API -- "reads, writes, Ask, review actions" --> SVC
  SVC --> AI
  PG -- "outbox rows" --> OR
  OR -- "_bulk to es.internal" --> ESR
  SVC -- "http://es.internal:9200<br/>interceptOutboundHttp" --> ESR
  ESR -- "getTcpPort(9200).fetch()" --> ESN
  ESN -- "snapshot repository" --> BK
```

| Piece | Cloudflare product | Why it fits | Limits that matter (checked December 2026) |
| --- | --- | --- | --- |
| Hold the EventStreams connection | Durable Object (`StreamTap`) | one long-lived outbound fetch; DO storage keeps `Last-Event-ID` | an outbound connection keeps a DO alive for at most 15 minutes per operation, so the DO re-opens the stream from an alarm; it pays duration while connected (about 128 MB × 2.6 M s a month, inside the included allowance) |
| Filter to the slice | KV watchlist read in the DO | 7,200 ids fit in memory, refreshed hourly | none at this size |
| Raw archive for replay and audits | R2 | cheap, no egress fees | none |
| Debounce per page | one Durable Object per page id | single-threaded per key, alarms, strong storage: exactly a per-key timer | none at this size |
| Event bus instead of Kafka | Queues | at-least-once delivery, retries, dead-letter queue, batching | 128 KB a message, 5,000 msgs/s per queue, batches of up to 100, 15 minutes per consumer call |
| Backfill without a batch job | Replayer Durable Object with alarms | walks a cursor and feeds the same queue in timestamp order, pausable and resumable | Wikimedia rate limits, not Cloudflare's |
| Python service | Containers | runs the existing image unchanged | the disk is fresh on every start unless restored from a snapshot; at most 4 vCPU, 12 GiB and 20 GB of disk an instance; cold start of a few seconds, so keep the instance running |
| Postgres | the same Container as ontosvc, `durable_object` scheduling policy, WAL-G to R2 (section 3a) | Cloudflare-only; ontosvc reaches it on localhost, which matters because containers cannot reach each other directly | 20 GB of disk, so at most about 15 GB of data; restore after a restart takes minutes, not seconds |
| Text and vector search | Elasticsearch 9 in its own Container (section 3b) | the same split as the full system: BM25 plus kNN, with time filters on the documents; reached over HTTP, which is the one protocol a container can send to another (through a Worker) | the free licence has BM25, kNN and snapshots, but not server-side RRF, so fusion stays in Python as before |
| Keeping search in step (instead of Debezium and Kafka) | outbox table in Postgres, relayed by a process in the app container | written in the same transaction as the data; the relay is a loop, not a batch job; the same process runs locally | its traffic to Elasticsearch takes one Worker hop |
| Embeddings | Workers AI `embeddinggemma-2` or `bge-m3` | $0.0017 and $0.012 per million tokens; effectively free here | |
| Cache (instead of Redis) | KV, DO memory | enough for a demo | KV is eventually consistent (about 60 s) |
| Durable multi-step jobs (instead of Temporal) | Workflows, only if needed | steps with retries and sleeps | 10,000 steps an instance by default |
| UI | Workers static assets | the workbench is static files plus API calls | |

### Can the Python service run on Workers?

Not as it is, and not for the demo. Python Workers support FastAPI through the runtime's own ASGI server, and Pyodide ships NumPy and SciPy. But `ontosvc`:

- runs extraction with a thread pool (`ONTOSVC_LLM_MAX_CONCURRENCY`, `threading.BoundedSemaphore`), and Pyodide has no threads;
- needs a Postgres driver under SQLAlchemy, which in Workers would have to go through the JavaScript socket API rather than psycopg;
- imports rdflib, pySHACL, SciPy and pypdf, which make cold starts slow and the bundle large;
- holds requests open for long model calls and in-memory snapshots for past reads.

So the service runs in a Container, and the Workers are small TypeScript (or Python) programs that need none of those libraries. Moving the read-only routes into Python Workers can come later (Phase 4) if cold starts on the Container become a problem.

### What Cloudflare cannot host, said plainly

| Need | On Cloudflare? | What we do |
| --- | --- | --- |
| Managed Postgres | **No.** D1 is SQLite and is not Postgres; Hyperdrive only connects to a Postgres hosted elsewhere | self-host Postgres in a Container with R2 for durability (section 3a); PlanetScale bought through Cloudflare as the fallback |
| Citus (sharded Postgres, later) | **Not today.** The coordinator needs direct TCP to every worker, and containers can only be reached through Workers. Each container also has at most 20 GB of disk | wait for container-to-container networking, or run Citus outside Cloudflare, or use PlanetScale's sharded Postgres (Neki), or shard on Durable Object SQLite (open question 3) |
| Managed Elasticsearch | **No** | self-host it in a Container; it is a read model, so its snapshots in R2 plus the outbox are enough to rebuild it |
| Redis cluster | **No** | not needed for the demo; KV and DO |
| The LLM | **No** (Claude runs on Anthropic, Bedrock or Vertex) | called from the Container; Workers AI is an option only for embeddings and possibly a cheap extractor (section 4) |

## 3a. Postgres on Cloudflare only

### Is there a Postgres version of D1?

No. We checked the current Cloudflare docs and changelog on 21 December 2026. D1 is still SQLite, with no Postgres wire protocol and no Postgres extensions. Cloudflare's Postgres story is Hyperdrive, which pools connections to a Postgres that runs elsewhere, plus the PlanetScale partnership, where PlanetScale runs the database and Cloudflare bills for it. To keep everything on Cloudflare, we have to run Postgres ourselves.

### The options

| Option | Only Cloudflare? | Real Postgres (recursive CTEs, transactions, extensions)? | Path to Citus | Commits lost on a crash | Time to recover | Effort | Cost a month (*estimate*) |
| --- | --- | --- | --- | --- | --- | --- | --- |
| D1 | yes | no, SQLite (FTS5, no vectors); 10 GB a database | none | none (managed) | none | low, but `ontosvc` would talk to it over an HTTP API | about $5 |
| Durable Object SQLite, one shard per group of entities | yes | no, SQLite; 10 GB a Durable Object | it *is* sharding, but graph queries across shards become scatter-gather in code | none (managed) | none | high: new storage layer | about $5 to $10 |
| **Postgres in a Container, WAL and backups in R2 (recommended)** | **yes** | **yes** | blocked until containers can reach each other (below) | ≤ `archive_timeout` (we set 15 s) on a crash; 0 on a planned drain | minutes (snapshot restore, then WAL replay) | medium: a supervisor, WAL-G, a restore drill | about $55 |
| Same, plus a warm standby container replaying WAL from R2 | yes | yes | same | same as above (the standby lags by `archive_timeout`) | under a minute (promote the standby) | higher: two Durable Objects and a promotion rule | about $100 |
| PlanetScale Postgres bought through Cloudflare (fallback) | billed by Cloudflare, run by PlanetScale | yes | Neki (PlanetScale's sharded Postgres), not Citus | none (managed) | none | low | $5 to $13 |

### The recommended design

```mermaid
flowchart TB
  subgraph DO["Database Durable Object (one, named 'db')"]
    CTL["controller<br/>start / restore, alarms,<br/>snapshot handles in DO storage"]
  end
  subgraph C["Container: durable_object policy, standard-2 (1 vCPU, 6 GiB, 12 GB disk)"]
    SUP["supervisor (s6 or tini)"]
    PG[("Postgres 18<br/>data, versions, outbox<br/>on local disk")]
    APP["ontosvc<br/>(FastAPI)"]
    WG["WAL-G"]
    SUP --> PG
    SUP --> APP
    APP -- "localhost:5432" --> PG
    PG -- "archive_command<br/>every segment or 15 s" --> WG
  end
  subgraph R2["R2 bucket (S3 API)"]
    WAL[("WAL segments,<br/>compressed")]
    BB[("base backups,<br/>delta")]
  end
  SNAP[("Container snapshot<br/>filesystem, 30-day TTL,<br/>renewed on restore")]
  CTL -- "start(containerSnapshot)" --> C
  CTL -- "alarm every 6 h or 1 GB of WAL:<br/>exec wal-g backup-push" --> WG
  CTL -- "after each base backup:<br/>snapshotContainer()" --> SNAP
  WG --> WAL
  WG --> BB
  W["Workers (API, Gate)"] -- "getTcpPort(8000).fetch()<br/>HTTP to ontosvc" --> APP
  W -. "getTcpPort(5432).connect()<br/>raw TCP, read-only role (optional)" .-> PG
```

Why ontosvc and Postgres share one container: Workers can open HTTP and raw TCP connections into a container through its Durable Object (`getTcpPort(port).fetch()` and `.connect()`). But Cloudflare documents no way for one container to open a TCP connection to another. A container's outbound intercepts cover HTTP only, so HTTP can be routed to another container through a Worker (that is how ontosvc reaches Elasticsearch, section 3b), but the Postgres wire protocol cannot. So ontosvc talks to Postgres over localhost. The Workers talk to ontosvc over HTTP. A read-only Worker can open a raw TCP connection to Postgres through the Durable Object if we ever need one. Hyperdrive does not apply here, because it needs a database reachable on a network address.

Settings that matter:

| Setting | Value | Why |
| --- | --- | --- |
| `archive_mode`, `archive_command` | `on`, `wal-g wal-push %p` | every finished WAL segment goes to R2 |
| `archive_timeout` | 15 s | caps how many commits a crash can lose; costs at most 4 small R2 writes a minute when the database is quiet |
| `restore_command` | `wal-g wal-fetch %f %p` | a restore replays WAL straight from R2 |
| base backup | `wal-g backup-push` with delta backups, started by the Durable Object's alarm every 6 hours or after 1 GB of WAL | keeps replay short; this is upkeep of the store, not a data batch job |
| snapshot | `snapshotContainer()` right after each base backup | a restart starts from a recent filesystem instead of downloading the whole backup |
| SIGTERM handler | `pg_ctl stop -m fast`, then push the last WAL segment | Cloudflare sends SIGTERM and waits up to 15 minutes before a host drain, so a planned stop loses nothing |
| `synchronous_commit` | `on` | the local disk is the only copy until the WAL reaches R2 |

### What happens when the container goes away

```mermaid
sequenceDiagram
  autonumber
  participant CF as Cloudflare host
  participant C as Container (Postgres + ontosvc)
  participant D as Database DO
  participant R as R2
  participant P as Ingest pipeline (Queues, StreamTap)
  Note over CF,C: Planned drain (host restart, rollout)
  CF->>C: SIGTERM, up to 15 min grace
  C->>C: stop ontosvc, pg_ctl stop -m fast
  C->>R: push last WAL segment
  C-->>D: monitor() settles
  D->>C: start(containerSnapshot) on a new host
  C->>R: wal-fetch from the snapshot's backup point to the end
  C->>C: Postgres opens, nothing lost
  Note over CF,C: Crash (OOM, host failure)
  CF--xC: container dies without warning
  D->>C: start(containerSnapshot)
  C->>R: wal-fetch to the last archived segment
  Note over C: commits from the last ≤ 15 s are gone
  C->>P: read ingest_cursor (last applied job id)
  P->>C: queues re-deliver unacked jobs, StreamTap replays R2 events after the cursor
  Note over C,P: Wikipedia and Wikidata data is complete again
```

The pipeline makes the crash window harmless for ingested data. Each job writes its facts and the job's `(page, head_rev)` key into an `ingest_cursor` table in the same transaction. A job whose transaction was lost was never acked from the queue, so the queue delivers it again. And because writes are idempotent by `(page, head_rev, fact key)`, replaying anything twice writes nothing new. The only things a crash can lose for good are human review actions from the last 15 seconds. To protect those too, the API Worker puts review actions on a Queue before ontosvc applies them, so they are delivered again in the same way (an op id makes them idempotent).

One limit to know: the disk. An instance has at most 20 GB, so Postgres can hold about 15 GB of data and WAL. The demo slice needs under 3 GB (*estimate*: 7,200 entities, about 50,000 statements, a few hundred thousand versions). The `standard-2` instance (12 GB disk) is enough. A custom instance goes to 20 GB.

### Citus on Containers: why it is blocked

```mermaid
flowchart LR
  CO["Citus coordinator<br/>container A"] -- "needs Postgres TCP<br/>to every worker" --x W1["Citus worker<br/>container B"]
  CO --x W2["Citus worker<br/>container C"]
  WK["Worker / Durable Object"] -- "getTcpPort().connect()<br/>works into one container" --> CO
  WK --> W1
  WK --> W2
```

Citus needs the coordinator to open many Postgres connections to every worker node, and the workers need them to each other for repartition joins. A Worker can open TCP into any container, but a container cannot open TCP to another container. Inbound TCP to Workers through Spectrum is in private beta. It might one day allow a container to dial a Worker that relays to another container, but relaying every shard query through a Worker would be slow and fragile. Running all Citus nodes in one container is possible, but pointless: one machine with 4 vCPUs and 20 GB of disk is not scale-out.

So for scale-out on Cloudflare only, the choices today are:

1. **Wait** for container-to-container networking. Track the Containers changelog. The single-node schema is already Citus-ready (section 6), so nothing is lost by waiting.
2. **Shard on Durable Object SQLite**, which is Cloudflare-native. But cross-shard graph queries would have to be written in application code. That works against George's expectation of near-arbitrary graph queries, which is what the Citus thread is testing.
3. **Leave Cloudflare for the database tier only**: Citus on VMs, or PlanetScale Neki, with everything else staying on Cloudflare.


## 3b. Elasticsearch in a Container, kept in step by an outbox relay

George decided (21 December 2026) that the demo should have the same split as the full system: Postgres (later Citus) holds the data, and Elasticsearch does text and vector search. pgvector is dropped.

```mermaid
flowchart LR
  subgraph App["Container: Postgres + ontosvc + relay"]
    W["ontosvc write<br/>one transaction"]
    T[("data tables<br/>versions")]
    O[("outbox<br/>id, txid, kind, key, vid, doc")]
    R["relay process<br/>(supervised, same image)"]
    W --> T
    W --> O
    R -- "rows with txid below<br/>pg_snapshot_xmin" --> O
  end
  ROUTE["Worker route<br/>es.internal"]
  subgraph ESC["Container: Elasticsearch 9, own Durable Object"]
    IDX[("current index per kind<br/>versions index<br/>_relay position doc")]
  end
  SNAP[("R2: ES snapshot repository<br/>hourly via SLM")]
  R -- "_bulk, version_type=external_gte<br/>plus the new relay position" --> ROUTE --> IDX
  IDX --> SNAP
  Q["ontosvc search<br/>BM25 + kNN,<br/>fusion in Python"] --> ROUTE
```

How it works:

- **Outbox in the same transaction.** Every write puts its rows (versions and projection) and one outbox row per changed document into Postgres in one transaction. Each outbox row records `pg_current_xact_id()`.
- **No gaps from concurrent transactions.** The relay reads only rows whose transaction id is below `pg_snapshot_xmin(pg_current_snapshot())`, ordered by (txid, id). A transaction that is still open can therefore never be skipped. This is the known fix for outboxes keyed by a sequence, where ids commit out of order.
- **Idempotent and order-safe.** The document id is the row key (for the versions index, the version id). The ES version is the transaction time in microseconds, with `version_type=external_gte`, so a replayed or late bulk request never overwrites newer data.
- **The relay's position lives in Elasticsearch.** It goes in the same bulk request as the documents, so an Elasticsearch snapshot and the position it was taken at always match. After a restore, the relay reads the position back from Elasticsearch and carries on from there.
- **A loop, not a batch job.** ontosvc wakes the relay after each commit (a local signal, or `LISTEN/NOTIFY`), and the relay also polls every second when idle. Target lag is p95 under 2 seconds. The relay is a process in the app container, under the same supervisor. That keeps one code path for Cloudflare and for local Kubernetes. On Cloudflare, the Database Durable Object's alarm restarts the relay if it stalls.
- **Read your writes.** A write returns its outbox id. A read that must see it waits until the relay position reaches that id, for at most 2 seconds, and otherwise is answered from Postgres. This brings back the sync marker idea from the earlier Elasticsearch work (PR 11).
- **Pruning.** Outbox rows are deleted once they are below the relay position and older than two snapshot intervals, so a restore from the previous snapshot can still replay. This is upkeep of the store, not a data job.
- **Rebuild from nothing.** If the snapshot is also lost, a reindex walks the Postgres tables into a fresh index. This is the only bulk operation, and it is for disaster recovery only.

How containers reach each other here: ontosvc and the relay call `http://es.internal:9200`. On Cloudflare, the app container's `interceptOutboundHttp("es.internal", …)` sends that to a Worker binding, which forwards it to the Elasticsearch Durable Object's `getTcpPort(9200).fetch()`. Elasticsearch speaks HTTP, so this works, and it adds one Worker hop (a few milliseconds) per request. Locally, `es.internal` is just the Kubernetes Service name.

Sizing and limits for the demo:

| | Value |
| --- | --- |
| Instance | `standard-2` (1 vCPU, 6 GiB, 12 GB disk), heap 3 GiB, single node, no replicas (`number_of_replicas: 0`) |
| Data (*estimate*) | 7,200 entities, about 50,000 facts, a few hundred thousand version documents, 768-dimension EmbeddingGemma vectors (int8 quantised HNSW): under 3 GB |
| Licence | the free basic licence has BM25, kNN, snapshots and snapshot lifecycle management. Server-side RRF is paid, so fusion stays in Python, as it was in PR 11 |
| Durability | hourly snapshots to R2 (`repository-s3` with the R2 endpoint, to be checked against MinIO first and then R2); Container filesystem snapshot after each one; a planned drain flushes and snapshots on SIGTERM |
| Code | the document builders and hybrid search from PRs 11 and 13 (`search/elastic.py`, `search/core.py`, removed in PR 22) are in git history at `629e69b` and can be brought back; the Debezium and Kafka parts are not |

## 3c. Local Kubernetes first, and always playable locally

George's rule (21 December 2026): the stack must first work on a local Kubernetes cluster before it moves to Cloudflare, and the demo must always be playable locally. So every Cloudflare piece has a local stand-in, the images are the same, and the Cloudflare-specific code sits behind small adapters.

```mermaid
flowchart TB
  subgraph Local["Local: kind or k3d cluster (laptop or CI)"]
    direction TB
    LE["edge Deployment<br/>workerd via Miniflare (wrangler dev)<br/>StreamTap, PageDebouncer, Replayer DOs,<br/>Queues, KV, Gate Worker, API Worker, UI"]
    LA["app StatefulSet (PVC)<br/>Postgres 18 + ontosvc + relay<br/>same image"]
    LS["es StatefulSet (PVC)<br/>Elasticsearch 9, same image"]
    LM[("MinIO<br/>stands in for R2:<br/>WAL, base backups,<br/>ES snapshots, event archive")]
    LX["embedder: EmbeddingGemma<br/>on CPU (open weights)"]
    LF[("recorded events<br/>NDJSON fixture")]
    LE -- "SVC_URL (k8s Service)" --> LA
    LA -- "es.internal Service" --> LS
    LA --> LM
    LS --> LM
    LF --> LE
    LA --> LX
  end
  subgraph CFP["Cloudflare"]
    direction TB
    CE["Workers, Durable Objects, Queues, KV,<br/>static assets"]
    CA["Container: same app image<br/>(Database DO)"]
    CS["Container: same ES image<br/>(Elasticsearch DO)"]
    CR[("R2")]
    CX["Workers AI<br/>EmbeddingGemma"]
    CE -- "container binding" --> CA
    CA -- "es.internal via intercept" --> CS
    CA --> CR
    CS --> CR
    CA --> CX
  end
  Local == "same images, same Worker code,<br/>adapters choose the binding" ==> CFP
```

| Cloudflare piece | Local stand-in | Adapter needed |
| --- | --- | --- |
| Workers, Durable Objects, alarms, Queues, KV | `workerd` through Miniflare (`wrangler dev`), state on a PVC | none: the same TypeScript runs |
| Container bindings (`getTcpPort`, `start`, snapshots) | Kubernetes Services and StatefulSets | `svc(env)` returns the container stub on Cloudflare and `fetch(env.SVC_URL)` locally; snapshots and the restore controller only exist on Cloudflare, so locally a persistent volume does their job |
| R2 for WAL-G, ES snapshots and the archive | MinIO (S3 API) | endpoint and keys in config only |
| `interceptOutboundHttp` to reach Elasticsearch | the `es.internal` Service name | none: the same URL |
| Workers AI embeddings | EmbeddingGemma on CPU through `sentence-transformers` (`ONTOSVC_EMBEDDER=st:…`) | one setting; the same model, so the same vectors in both places |
| Claude | the same API, or the heuristic backend at $0 | `ONTOSVC_BACKEND` |
| EventStreams | live from the laptop, or the recorded fixture played by the Replayer at any speed | a source setting on the Replayer |

What "always playable locally" means, as checks:

1. `make local-demo` (one command) creates the cluster, loads the Wikidata slice from a pinned fixture, plays a recorded day of events, and opens the workbench. It needs no network, no Cloudflare account and no model calls (heuristic backend and Wikidata only). With a network, it can switch to the live stream.
2. A CI job runs the same thing on `kind` on every pull request and checks gates W1, W4, W9 and W10 (section 8) on the fixture. The demo cannot silently stop working locally.
3. The restore drill (W8) runs locally too: delete the app pod and its volume, and it must come back from MinIO alone. This tests the same WAL-G path that Cloudflare will use.

The fixture is cut from the R2 (or MinIO) event archive in Phase L. It is small: one day of the slice is a few hundred events.


## 4. LLM cost per edit, and how to get it down

### Basis

The repository's own SaaS evaluation run made 242 model calls with 1,064,861 input and 298,811 output tokens, about 4,400 input and 1,200 output tokens a call (`eval_results/saas_support-test-claude.json`). Claude Haiku 5.5 costs $0.10 per million input tokens and $0.50 per million output tokens; a cached prompt prefix is read at a tenth of the input price, and the Batch API halves both prices. Thinking tokens count as output.

### Options per edit

| Option | What the model reads | Tokens per edit (in / out) | $ per edit | All English Wikipedia article edits (*measured* 53,000/day) | The slice (*estimate:* 150 edits/day) |
| --- | --- | --- | --- | --- | --- |
| A. Re-read the whole article | whole article in about 3 chunks | 13,000 / 3,600 | $0.0031 | $165/day | $0.47/day |
| B. Read only the changed paragraphs | diff plus one paragraph of context; schema and instructions cached | 2,000 new + 3,000 cached / 800 | $0.0006 | $32/day | $0.09/day |
| C. B behind the gates below | about 1 edit in 3 reaches the model (*estimate*) | as B | $0.0002 on average | $11/day | $0.03/day |
| D. Wikidata statements and infobox fields | no model, parsed | 0 | $0 | $0 | $0 |
| E. B on Workers AI `qwen3-30b-a3b` | as B | 2,000 / 800 | $0.0004, and the first ~290 calls a day fit in the 10,000 free neurons | $20/day | $0 within the free allocation |
| F. B through the Batch API (backfill only) | as B | as B | $0.0003 | not for live | backfill only |

```mermaid
xychart-beta
  title "LLM cost per day if every English Wikipedia article edit were read ($)"
  x-axis ["A whole article", "B changed paragraphs", "C B + gates", "E Workers AI", "D Wikidata only"]
  y-axis "US dollars per day" 0 --> 180
  bar [165, 32, 11, 20, 0]
```

The whole firehose is out of reach on the current budget whatever the option. The slice with option C costs about 3 cents a day.

### The gates, in order

```mermaid
flowchart TD
  E["debounced page job<br/>(base rev to head rev)"] --> S{"head sha1 = base sha1?"}
  S -- yes --> X1["drop: the burst undid itself"]
  S -- no --> W{"Wikidata item?"}
  W -- yes --> WD["diff statements and qualifiers<br/>write facts, no model ($0)"]
  W -- no --> B{"bot, or only categories,<br/>references, templates, whitespace?"}
  B -- yes --> X2["record the revision, no extraction"]
  B -- no --> IB{"infobox changed?"}
  IB -- yes --> IP["parse infobox fields<br/>(mwparserfromhell), map to properties ($0)"]
  IB -- no --> P{"prose changed by more than<br/>a sentence in a section we care about?"}
  IP --> P
  P -- no --> X3["done"]
  P -- yes --> K{"does the changed text mention<br/>a slice entity or a watched property?"}
  K -- no --> X3
  K -- yes --> L["LLM extraction on the diff window<br/>Haiku 5.5, schema in a cached prefix"]
  L --> V["verify against Wikidata where it overlaps:<br/>agree = confidence up, disagree = change alert"]
```

Further levers, roughly in order of value:

1. **Wikidata first.** About half of the slice's statements (26,340 of 50,986) already carry a time qualifier. Text extraction only adds what Wikidata lacks or contradicts, and the contradictions make a good demo (change alerts, doc 17).
2. **Debounce and sha1 no-op detection** (section 2): free and large on busy pages.
3. **Diff windows, not whole articles**: five times cheaper than option A.
4. **Cache the stable prefix** (instructions, schema, few-shot examples) so it is billed at a tenth.
5. **Effort `low` and a short output schema** for extraction from small diffs: fewer thinking tokens. Needs a check against the current `medium` default on 100 labelled edits before switching.
6. **Workers AI as the first pass** (option E), Haiku only when the cheap model is unsure. Only if it passes the same evaluation; its quality on our prompts is unknown.
7. **Batch API at half price for the backfill.** It is asynchronous (results within 24 hours), so it does not suit the live path. It only suits the one-off text backfill, and only if George accepts that as not being a "batch job" in the sense he meant.

### What the remaining $3.30 buys

| Use | Calls | Cost |
| --- | --- | --- |
| Calibration: 100 labelled diff windows, `medium` vs `low` effort, Haiku vs Workers AI | 200 Haiku | $0.12 |
| Text backfill: 100 articles × quarterly snapshots over 3 years (12 diffs each), option B | 1,200 | $0.72 (or $0.36 via Batch API) |
| Live slice for two weeks, option C | about 50 a day | $0.45 |
| Reserve for reruns and Ask chat answers | | $2.00 |

This fits, but there is no room for a second large run. Every live run that calls Claude still needs George's go-ahead, as agreed. Anything bigger, such as the 6,689 neighbours' articles, or English Wikipedia beyond the S&P 500, needs a new budget.

## 5. The live path, step by step

```mermaid
sequenceDiagram
  autonumber
  participant ES as EventStreams
  participant TAP as StreamTap DO
  participant PD as PageDebouncer DO
  participant Q as Queue page-jobs
  participant G as Gate Worker
  participant WM as Wikimedia APIs
  participant S as ontosvc Container
  participant PG as Postgres
  ES->>TAP: SSE event (id, wiki, page, rev, sha1, bot)
  TAP->>TAP: in watchlist? else drop
  TAP->>PD: append(rev, sha1, rev_dt)
  Note over TAP: every 100 events or 5 s:<br/>save Last-Event-ID, append to R2
  PD->>PD: set alarm now + 15 min (cap 60 min after first)
  PD->>Q: job(page, base_rev, head_rev, revs[])
  Q->>G: batch of jobs
  G->>WM: Wikidata entity JSON at base and head
  G->>S: structured facts (no model)
  G->>WM: Wikipedia compare(base, head) with OAuth token
  G->>S: diff windows that pass the gates
  S->>S: extract (Haiku), resolve, verify against Wikidata
  S->>PG: one transaction: versions with tx_from = rev_dt, ingested_at = now
  S-->>G: ack
  G-->>Q: ack (or retry, dead-letter after 5)
```

Properties this gives:

- **No lost events.** `Last-Event-ID` is saved only after the events are in the debouncers and R2. A crash replays a few seconds of events, and the debouncers ignore revisions they have seen (idempotent by `rev_id`).
- **Idempotent writes.** A version is keyed by (page, head_rev, fact key). A retried job writes nothing new.
- **Order per page.** One debouncer per page and one job in flight per page keep the transaction times increasing for that page's facts. Facts about one entity that come from two pages (the Wikipedia article and the Wikidata item) are ordered by the `max(rev_dt, last_tx + 1 µs)` rule.
- **Freshness.** The target is p95 under 20 minutes from edit to as-of query: 15 minutes of debounce plus a few minutes of work.

### The backfill uses the same path

```mermaid
flowchart LR
  subgraph Hist["History (Phase 1 and 2)"]
    WDH["Wikidata revisions<br/>of the 7,200 items"]
    WPH["Wikipedia snapshots<br/>of 100 articles, quarterly"]
  end
  RP["Replayer DO<br/>cursor per page,<br/>oldest first, alarms pace it<br/>to the rate limit"]
  LIVE["StreamTap DO<br/>(Phase 3)"]
  Q[["Queue page-jobs"]]
  REST["gates, ontosvc, Postgres<br/>(identical for both)"]
  WDH --> RP
  WPH --> RP
  RP --> Q
  LIVE --> Q
  Q --> REST
```

The replayer finishes a page's history before that page goes live, so transaction times stay in order. There is one code path to test, and "rebuild from scratch" is "reset the cursors".

## 6. Storage: single Postgres now, Citus later

The current `main` stores everything in Neo4j (doc 22). George has since ruled out graph databases (21 December 2026). Postgres is the store again, with Citus as the scale-out target. The thread "Test Citus-only storage for graph queries" is designing the Citus schema (bitemporal, distribution keys, colocation) and benchmarking traversal, as-of reads, full-text, vectors, read replicas and a Redis adjacency cache. This plan does not repeat that work. It only asks three things of the schema:

1. **The single-node schema is the Citus schema with distribution switched off.** Same tables, same keys (`entity_id` as the distribution column), ids made by the application (ULIDs, not sequences), no foreign keys that cross distribution keys. Moving to Citus is then `create_distributed_table` plus a data copy, not a redesign.
2. **Every write is one transaction in Postgres**: the versions rows, the projection rows and an outbox row, which the relay carries to Elasticsearch (section 3b) without Debezium or Kafka.
3. **Search lives in Elasticsearch**, as in the full system: BM25 and kNN on documents that carry both time axes, so as-of searches are filters. Postgres needs no search indexes and no pgvector.

```mermaid
flowchart LR
  subgraph Now["Demo (Phases 1 to 3): Cloudflare only"]
    A1["ontosvc"] -- localhost --> P1[("Postgres 18 in the same Container")]
    P1 -- "outbox relay" --> E1[("Elasticsearch<br/>Container")]
    A1 -- "search" --> E1
    P1 -- "WAL-G" --> R1[("R2")]
    W1["Workers"] -- "HTTP via the Durable Object" --> A1
  end
  subgraph Later["Scale-out (Phase 4), once containers can reach each other"]
    A2["ontosvc"] --> C[("Citus coordinator<br/>container")]
    C --> S1[("worker 1<br/>container")]
    C --> S2[("worker 2<br/>container")]
    C --> S3[("worker n<br/>container")]
    C & S1 & S2 & S3 -- "WAL-G each" --> R2b[("R2")]
  end
  Now -- "same schema,<br/>create_distributed_table,<br/>copy" --> Later
```

Each Citus node in that picture would be the single-node design from section 3a: its own Durable Object, its own WAL in R2. The only missing piece is the network between the containers.

The store code needs a Postgres backend again. `db/backends.py` has `Neo4jBackend`, `SqlBackend` (SQLite only) and `MemBackend`. Bringing `SqlBackend` up on Postgres is the first build task in Phase 1, and it should follow whatever the Citus thread settles.

## 7. Phases

```mermaid
gantt
  title Phases from a local cluster to live ingestion on Cloudflare (durations are estimates)
  dateFormat YYYY-MM-DD
  axisFormat %d %b
  section Phase L: local Kubernetes, no model calls
  kind cluster, images, MinIO, Miniflare edge    :l1, 2027-01-04, 4d
  Postgres + WAL-G, Elasticsearch + relay, drills :l2, after l1, 4d
  StreamTap from the laptop, 7-day tap, fixture  :l3, after l1, 7d
  section Phase 1: Wikidata only, $0 (local)
  Postgres backend (follows the Citus schema)    :p1a, after l2, 5d
  Wikidata slice and its history via replayer    :p1b, after p1a, 4d
  section Phase 2: text backfill, about $0.85 (local)
  Gates and infobox parser                       :p2a, after p1b, 4d
  Calibration and backfill of 100 articles       :p2b, after p2a, 4d
  section Phase 3: live (local)
  Debouncers, live tap, 72-hour soak             :p3, after p2b, 5d
  section Phase C: move to Cloudflare
  Workers, DOs, Queues, two Containers, R2       :c1, after p3, 4d
  Restore drills and gates on Cloudflare         :c2, after c1, 3d
  section Phase 4: scale-out, later
  Citus, wider slice, new budget                 :p4, after c2, 10d
```

| Phase | What is built | Exit criteria (all must hold) | LLM cost |
| --- | --- | --- | --- |
| **L. Local Kubernetes** | `kind` cluster from one `make` target; app image (Postgres 18, WAL-G, ontosvc, relay, supervisor) as a StatefulSet; Elasticsearch StatefulSet; MinIO; the Worker code under Miniflare; Wikimedia OAuth 2 client; `StreamTap` run from the laptop for 7 days, recording the slice into MinIO; the offline fixture cut from it | measured edits a day for the 496 articles and 7,200 items (replaces the 150/day estimate); zero gaps across reconnects, checked against `recentchanges` for the same window; W8 and W9 pass locally; W10 runs in CI | $0 |
| **1. Wikidata** | Postgres backend; schema from the Citus thread; Elasticsearch document builders brought back from PR 11 and 13; replayer over Wikidata revision history | W1, W5 and W9 pass; the Timeline screen (doc 20) shows real CEO changes on both axes | $0 |
| **2. Text backfill** | gate Worker, infobox parser, diff windows; calibration of effort and of Workers AI; backfill of 100 articles | W2, W3 and W7 pass; spend recorded per call | about $0.85 |
| **3. Live (local)** | `PageDebouncer`s, live tap to the queue, change alerts on Wikipedia vs Wikidata disagreements, Ask chat over the live graph | W4, W5 and W6 hold over a 72-hour soak; daily spend under $0.10 | about $0.03/day |
| **C. Cloudflare** | Workers Paid account; the same Worker code deployed with `wrangler`; the app and Elasticsearch images as two Containers on the `durable_object` policy; R2 for WAL, backups, snapshots and the archive; Workers AI embeddings | W8 and W9 pass on Cloudflare; W10 gives the same answers as local; W5 and W6 hold for 72 hours. If W8 fails on Cloudflare, use PlanetScale bought through Cloudflare for Postgres | as in Phase 3 |
| **4. Scale-out (later)** | Citus per the other thread, once containers can reach each other (or outside Cloudflare for the database tier); a wider slice; optional Workers AI first pass; optional read routes on Python Workers | new gates and a new budget agreed with George | new budget |

Local stays a first-class target after Phase C: W10 runs on every pull request, so the demo can always be played on a laptop.

A full-scale load from the dumps (158 GB of Wikidata JSON) is not in any phase. It is a long sequential read, which is a batch job in all but name. If it is ever needed, the friendlier route is the replayer reading the dump from R2 inside a Container, in slices, through the same queue.

## 8. Hard evaluation criteria for the demo

These extend the gates in doc 02 and the temporal gates in doc 13. Thresholds marked *proposed* are first guesses, to be set from the Phase 2 calibration.

| Id | What | How it is measured | Gate |
| --- | --- | --- | --- |
| W1 | Wikidata replay fidelity | for 200 random (item, revision) pairs, the as-of read at `tx = rev_dt` equals the item's statements at that revision | 100% (deterministic) |
| W2 | Text extraction against Wikidata | precision and recall of facts extracted from text for properties Wikidata also has (`P169` CEO, `P159` headquarters, `P571` founded, `P749` parent, `P355` subsidiary, `P452` industry), Wikidata as gold | precision ≥ 0.85, recall ≥ 0.60 (*proposed*) |
| W3 | Valid-time accuracy | share of text facts whose `valid_from` matches `P580` at the precision Wikidata states | ≥ 0.80 (*proposed*) |
| W4 | Revert handling | inside the debounce window: no version is written; after it: the reverted version gets `tx_to` = the revert's `rev_dt` and keeps its valid time | 100% on a set of 50 known reverts |
| W5 | Stream completeness | revisions seen by the tap compared with `recentchanges` for the slice over the same 72 hours | ≥ 99.9% |
| W6 | Freshness | edit `rev_dt` to the fact being readable, p95 | ≤ 20 minutes |
| W7 | Cost | dollars per accepted text fact, and per day | ≤ $0.002 per fact (*proposed*), ≤ $0.10 a day |
| W8 | Restore drill for the self-hosted Postgres (locally in Phase L, again on Cloudflare in Phase C) | 20 runs on a 5 GB copy: kill the container (`destroy()`) while 50 writes a second run, and 20 runs of a planned stop (SIGTERM); then restore and compare with the acked writes, and re-run the queue | a kill loses at most 15 s of commits and none after queue replay; a planned stop loses none; restore takes ≤ 10 minutes (*proposed*) |
| W9 | Search in step with Postgres | lag from commit to searchable, p95; and after a kill of the Elasticsearch container plus restore from the snapshot, every current row and version in Postgres is in the index with the same version | p95 ≤ 2 s; 100% equal after restore and relay catch-up |
| W10 | Local parity | `make local-demo` on a clean `kind` cluster, offline, with the recorded fixture: W1, W4 and W9 pass, and the as-of answers to 20 fixed questions equal those from the Cloudflare deployment on the same fixture | passes on every pull request in CI; the 20 answers are identical |

W2 and W3 are a strong test of the extractor: the gold labels come from an independent source, and the valid times have stated precision. The synthetic temporal world cannot offer that.

## 9. Running cost of the infrastructure (estimate, per month)

| Item | Cost |
| --- | --- |
| Workers Paid plan (includes Queues, DO, KV, R2 allowances at this scale) | $5 |
| One `standard-2` Container running all the time with Postgres, ontosvc and the relay (1 vCPU, 6 GiB, 12 GB disk; active CPU about 25%): memory about $39, CPU about $13, disk about $2 | about $54 |
| One `standard-2` Container running all the time with Elasticsearch (3 GiB heap; active CPU about 15%) | about $50 |
| R2: WAL, base backups, ES snapshots and the raw event archive (a few GB; writes well inside the free operations) | about $0 to $1 |
| Container snapshots | not priced on the docs pages we read; check in Phase L |
| Workers AI embeddings for about 50,000 short texts | under $0.10 |
| **Total without the LLM** | **about $110** |

The local Kubernetes stage costs nothing beyond the laptop or the CI minutes. A warm standby for Postgres would add about $54. The PlanetScale fallback would replace the app container with a $5 database plus an $8 `basic` container for ontosvc alone, about $70 in total with Elasticsearch.

## 10. Risks

| Risk | Effect | What we do |
| --- | --- | --- |
| Wikimedia rate limits on shared Cloudflare egress IPs | 429s, slow backfill | OAuth 2 token per client, at most 3 requests in flight, honour `Retry-After`; the replayer paces itself |
| EventStreams drops the connection (seen after 108 s) | gaps | `Last-Event-ID`, alarms reconnect, W5 checks completeness |
| DO kept alive only 15 minutes per outbound operation | the tap dies quietly | reconnect from an alarm every 30 seconds if no event arrived; count reconnects |
| The Postgres container restarts at any time (Cloudflare promises no minimum run time) | downtime while it restores; up to 15 s of commits lost on a crash | WAL-G to R2, snapshots after each base backup, SIGTERM handler; the queues and the `ingest_cursor` replay the lost window; W8 measures it |
| Snapshots are a public beta (since 30 September 2026) | a snapshot restore could fail | the restore falls back to `wal-g backup-fetch` plus WAL replay, which is slower but needs only R2 |
| The Elasticsearch container is lost | search is stale or down until restore | it is a read model: restore the hourly snapshot from R2, the relay replays the outbox from the position stored in the snapshot (W9); full reindex from Postgres as the last resort |
| Local and Cloudflare drift apart | something works in one place only | same images, same Worker code, adapters only at the bindings; W10 compares answers on the same fixture |
| A 20 GB disk an instance | the database cannot grow past about 15 GB | enough for the demo; beyond it is Phase 4 and needs Citus, so it needs networking between containers |
| Transaction time from `rev_dt` instead of our clock | a late correction to old history cannot be written as "past belief" | keep `ingested_at` and make it queryable; open question 1 |
| The LLM budget runs out mid-phase | stalled Phase 2 or 3 | every call is capped before it is sent (existing `BudgetExceeded`); Wikidata ingestion keeps running at $0 |
| The slice edit rate is far above the estimate | cost | Phase L measures it before any model call |
| Licence | Wikipedia text is CC BY-SA 4.0, Wikidata is CC0 | show source links and authors on evidence (the source drawer already does), keep the demo non-commercial or attribute properly |

## 11. Open questions for George

1. **Transaction time**: revision timestamp (recommended, gives "what did Wikipedia say on date X"), or our ingest time with the revision time as a plain attribute?
2. **Slice**: S&P 500 companies and their neighbours (recommended, close to the customer domain), or football (more change, more spectacle)?
3. **Scale-out when it comes:** Citus cannot run in Containers until containers can reach each other. Wait for that, shard on Durable Object SQLite (Cloudflare-native, but cross-shard queries in code), or put only the database tier outside Cloudflare (Citus on VMs or PlanetScale Neki)?
4. **Budget**: is $3.30 the limit for the whole demo, or will there be more for Phase 3 and beyond? Is the Batch API acceptable for the one-off text backfill?
5. **Accounts**: does a Cloudflare account on Workers Paid exist, and may we register a Wikimedia OAuth client for the project?
6. **Self-hosted Postgres in a Container** (recommended, about $110 a month with Elasticsearch, up to 15 s of commits at risk on a crash, replayed by the pipeline) **or PlanetScale bought through Cloudflare** (about $70 with Elasticsearch, managed, but PlanetScale runs it)?
7. **Local Kubernetes flavour**: `kind` (recommended for CI) or `k3d`, and is a laptop with 16 GB of memory the target for `make local-demo`?

## Sources

- Cloudflare: [Python Workers and FastAPI](https://developers.cloudflare.com/workers/languages/python/packages/fastapi/), [Python packages](https://developers.cloudflare.com/workers/languages/python/packages/), [Containers pricing and instance types](https://developers.cloudflare.com/containers/pricing/), [Containers FAQ (disk)](https://developers.cloudflare.com/containers/faq), [Containers limits](https://developers.cloudflare.com/containers/platform-details/limits/), [scheduling policy](https://developers.cloudflare.com/containers/configuration/scheduling-policy/), [snapshots](https://developers.cloudflare.com/containers/guides/snapshots/) and [their launch](https://developers.cloudflare.com/changelog/post/2026-09-30-snapshots/), [Durable Object Container API (`getTcpPort`, `connect`)](https://developers.cloudflare.com/containers/api/durable-object-container/), [inbound TCP for Workers (private beta)](https://blog.cloudflare.com/grpc-workers/), [Containers connecting to bindings](https://developers.cloudflare.com/containers/platform-details/workers-connections/), [Hyperdrive](https://developers.cloudflare.com/hyperdrive/) and [pricing](https://developers.cloudflare.com/hyperdrive/platform/pricing/), [PlanetScale through Cloudflare](https://developers.cloudflare.com/hyperdrive/planetscale/) and [the announcement](https://blog.cloudflare.com/deploy-planetscale-postgres-with-workers), [Queues limits](https://developers.cloudflare.com/queues/platform/limits), [Durable Objects outbound connections](https://developers.cloudflare.com/changelog/post/2026-06-19-outbound-connections-keep-dos-alive/), [Vectorize limits](https://developers.cloudflare.com/vectorize/platform/limits), [Workers AI pricing](https://developers.cloudflare.com/workers-ai/platform/pricing/), [Workflows step limits](https://developers.cloudflare.com/changelog/post/2026-03-03-step-limits-to-25k/)
- Local stand-ins and tools: [Miniflare and local development with Wrangler](https://developers.cloudflare.com/workers/development-testing/), [workerd](https://github.com/cloudflare/workerd), [WAL-G](https://github.com/wal-g/wal-g), [Elasticsearch S3 snapshot repository](https://www.elastic.co/docs/deploy-manage/tools/snapshot-and-restore/s3-repository), [Postgres snapshot functions (`pg_snapshot_xmin`)](https://www.postgresql.org/docs/current/functions-info.html)
- PlanetScale: [$5 single-node Postgres](https://planetscale.com/blog/5-dollar-planetscale), [pgvector](https://planetscale.com/docs/postgres/extensions/pgvector), [extensions](https://planetscale.com/docs/postgres/extensions)
- Wikimedia: [EventStreams](https://www.mediawiki.org/wiki/EventStreams), [Recent changes stream](https://www.mediawiki.org/wiki/API:Recent_changes_stream), [API rate limits](https://www.mediawiki.org/wiki/Wikimedia_APIs/Rate_limits), [dumps](https://dumps.wikimedia.org/)
- Claude prices: Haiku 5.5 $0.10 / $0.50 per million tokens, as in `src/ontosvc/backends/claude.py`
- This repository: docs 02 (evaluation), 13 (bitemporal), 15 (valid time from Claude), 17 (change alerts), 20 (timeline), 22 (Neo4j), `evals/replay.py`
