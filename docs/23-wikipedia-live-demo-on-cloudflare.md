# Plan: a live Wikipedia demo of the bitemporal graph, hosted on Cloudflare

Status: plan only, 21 December 2026. No code and no infrastructure were changed. Every number marked *measured* was measured on 21 December 2026 from this project's cloud container. Every number marked *estimate* still has to be checked in Phase 0.

George's goal (21 December 2026): test the bitemporal graph on a Wikipedia dataset first, then ingest live Wikipedia edits as they happen. Host it on Cloudflare only, if that is possible. Start with a single Postgres instance for the demo and move to Citus later.

Constraints carried over from earlier decisions: no graph database; Postgres is the store; Elasticsearch and Redis are available but not required; Kafka is strongly discouraged; avoid batch jobs; about $3.30 of LLM budget is left.

## The answer in short

1. **Cloudflare can host everything except Postgres itself.** Containers have no persistent disk: the disk is reset when an instance sleeps or restarts. So Postgres has to run somewhere else. The closest thing to "only Cloudflare" is **PlanetScale Postgres created and billed through the Cloudflare dashboard** and reached through Hyperdrive. It costs $5 a month for a single node, which is enough for the demo.
2. **Our Python service runs in Cloudflare Containers, not in Workers.** Python Workers (Pyodide) can run FastAPI now, but `ontosvc` depends on threads, SciPy, rdflib/pySHACL, SQLAlchemy with a database driver, and long extraction calls. Workers suit the thin edge pieces: stream tap, debounce, gating, queue consumers, static UI and read routes.
3. **Kafka is not needed.** Queues and Durable Objects do the job of the event bus. Elasticsearch and Redis are not needed for the demo either: Postgres full-text search and pgvector (both supported on PlanetScale) or Vectorize cover search, and KV, Durable Objects and Hyperdrive's query cache cover caching.
4. **Wikidata first, then infoboxes, and the LLM only for prose.** Wikidata statements carry their own valid time (`P580` start time, `P582` end time, `P585` point in time) and cost nothing to ingest. Calling the LLM on every English Wikipedia edit would cost about $30 a day even when it reads only the changed paragraphs. The demo slice with the gates in this plan costs a few cents a day.
5. **Valid time comes from the world (qualifiers or text). Transaction time is the revision timestamp:** the moment Wikipedia started believing the claim. A revert is a correction on the transaction axis, not a change in the world. This makes "what did Wikipedia say about X on 1 March 2025" a native as-of query.
6. **There is one pipeline, not a batch job plus a stream.** The historical backfill is a replayer that feeds old revisions, in timestamp order, into the same queue the live stream uses.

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
    VEC[("Vectorize<br/>optional")]
  end
  PG[("Postgres<br/>PlanetScale via Hyperdrive<br/>(not on Cloudflare hardware)")]
  ES --> TAP --> DEB --> Q --> GATE --> SVC --> PG
  TAP --> R2
  WD --> GATE
  WP --> SVC
  SVC -.-> VEC
  UI --> PG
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
    VZ[("Vectorize<br/>optional")]
  end
  subgraph Ctr["Cloudflare Containers"]
    SVC["ontosvc (FastAPI, unchanged Python)<br/>extraction, resolution, alerts, Ask,<br/>bitemporal writes"]
  end
  HD["Hyperdrive<br/>pooling + query cache"]
  PG[("PlanetScale Postgres<br/>single node, pgvector, pg_trgm<br/>billed via Cloudflare")]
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
  SVC -- "TCP + TLS" --> PG
  API --> HD --> PG
  API -- "writes, Ask, review actions" --> SVC
  SVC --> AI
  SVC -.-> VZ
```

| Piece | Cloudflare product | Why it fits | Limits that matter (checked December 2026) |
| --- | --- | --- | --- |
| Hold the EventStreams connection | Durable Object (`StreamTap`) | one long-lived outbound fetch; DO storage keeps `Last-Event-ID` | an outbound connection keeps a DO alive for at most 15 minutes per operation, so the DO re-opens the stream from an alarm; it pays duration while connected (about 128 MB × 2.6 M s a month, inside the included allowance) |
| Filter to the slice | KV watchlist read in the DO | 7,200 ids fit in memory, refreshed hourly | none at this size |
| Raw archive for replay and audits | R2 | cheap, no egress fees | none |
| Debounce per page | one Durable Object per page id | single-threaded per key, alarms, strong storage: exactly a per-key timer | none at this size |
| Event bus instead of Kafka | Queues | at-least-once delivery, retries, dead-letter queue, batching | 128 KB a message, 5,000 msgs/s per queue, batches of up to 100, 15 minutes per consumer call |
| Backfill without a batch job | Replayer Durable Object with alarms | walks a cursor and feeds the same queue in timestamp order, pausable and resumable | Wikimedia rate limits, not Cloudflare's |
| Python service | Containers | runs the existing image unchanged | no persistent disk (stateless only); `basic` instance is 1/4 vCPU and 1 GiB, `standard-1` is 1/2 vCPU and 4 GiB; cold start of a few seconds, so keep one instance warm |
| Postgres | not Cloudflare hardware: PlanetScale Postgres via the Cloudflare dashboard, through Hyperdrive | Workers reach it through Hyperdrive (pooling, caching of reads); the Container connects directly over TLS | Hyperdrive free plan is 100,000 queries a day, paid is unlimited |
| Full-text search | Postgres `tsvector` and `pg_trgm` | one store, transactional, bitemporal filters in the same query | |
| Vector search | pgvector in Postgres (default), Vectorize (option) | pgvector keeps as-of filters in SQL; Vectorize is Cloudflare-native | Vectorize: 10 M vectors an index, metadata filters on at most 10 indexed fields |
| Embeddings | Workers AI `embeddinggemma-2` or `bge-m3` | $0.0017 and $0.012 per million tokens; effectively free here | |
| Cache (instead of Redis) | KV, Hyperdrive query cache, DO memory | enough for a demo | KV is eventually consistent (about 60 s) |
| Durable multi-step jobs (instead of Temporal) | Workflows, only if needed | steps with retries and sleeps | 10,000 steps an instance by default |
| UI | Workers static assets | the workbench is static files plus API calls | |

### Can the Python service run on Workers?

Not as it is, and not for the demo. Python Workers support FastAPI through the runtime's own ASGI server, and Pyodide ships NumPy and SciPy. But `ontosvc`:

- runs extraction with a thread pool (`ONTOSVC_LLM_MAX_CONCURRENCY`, `threading.BoundedSemaphore`), and Pyodide has no threads;
- needs a Postgres driver under SQLAlchemy, which in Workers would have to go through the JavaScript socket API and Hyperdrive rather than psycopg;
- imports rdflib, pySHACL, SciPy and pypdf, which make cold starts slow and the bundle large;
- holds requests open for long model calls and in-memory snapshots for past reads.

So the service runs in a Container, and the Workers are small TypeScript (or Python) programs that need none of those libraries. Moving the read-only routes into Python Workers can come later (Phase 4) if cold starts on the Container become a problem.

### What Cloudflare cannot host, said plainly

| Need | On Cloudflare? | What we do |
| --- | --- | --- |
| Postgres (single node) | **No.** Containers lose their disk on sleep or restart. D1 is SQLite and is not Postgres | PlanetScale Postgres bought through Cloudflare. Neon and Supabase are the alternatives |
| Citus (sharded Postgres, later) | **No**, and PlanetScale does not offer Citus | self-managed Citus on VMs or a managed Citus service outside Cloudflare; or PlanetScale's own sharded Postgres (Neki) if George accepts "sharded Postgres" instead of Citus specifically (open question 3) |
| Elasticsearch | **No** | not needed for the demo; Postgres FTS plus pgvector |
| Redis cluster | **No** | not needed for the demo; KV and DO |
| The LLM | **No** (Claude runs on Anthropic, Bedrock or Vertex) | called from the Container; Workers AI is an option only for embeddings and possibly a cheap extractor (section 4) |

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
2. **Every write is one transaction in Postgres**: the versions rows, the projection rows and an outbox row (the outbox is there so that any read model, Vectorize or a future Elasticsearch, can follow without Debezium or Kafka).
3. **Search lives in Postgres** for the demo: `tsvector` plus `pg_trgm` for names and text, pgvector HNSW for embeddings, both filtered by the time columns in the same query.

```mermaid
flowchart LR
  subgraph Now["Demo (Phases 1 to 3)"]
    A1["ontosvc in Containers"] --> P1[("PlanetScale Postgres<br/>single node, $5/month<br/>pgvector, pg_trgm")]
    W1["Workers"] --> H1["Hyperdrive"] --> P1
  end
  subgraph Later["Scale-out (Phase 4)"]
    A2["ontosvc in Containers"] --> C[("Citus coordinator")]
    C --> S1[("worker 1")]
    C --> S2[("worker 2")]
    C --> S3[("worker n")]
    W2["Workers"] --> H2["Hyperdrive"] --> C
  end
  Now -- "same schema,<br/>create_distributed_table,<br/>copy" --> Later
```

The store code needs a Postgres backend again. `db/backends.py` has `Neo4jBackend`, `SqlBackend` (SQLite only) and `MemBackend`. Bringing `SqlBackend` up on Postgres is the first build task in Phase 1, and it should follow whatever the Citus thread settles.

## 7. Phases

```mermaid
gantt
  title Phases from setup to live ingestion (durations are estimates)
  dateFormat YYYY-MM-DD
  axisFormat %d %b
  section Phase 0: measure, no model calls
  Cloudflare account, PlanetScale DB, OAuth token :p0a, 2027-01-04, 2d
  StreamTap DO to R2, 7-day tap of the slice   :p0b, after p0a, 7d
  section Phase 1: Wikidata only, $0
  Postgres backend (follows the Citus schema)   :p1a, after p0a, 5d
  Wikidata slice and its history via replayer   :p1b, after p1a, 4d
  Workbench on Workers and Containers           :p1c, after p1a, 4d
  section Phase 2: Wikipedia text backfill, about $0.85
  Gates and infobox parser                      :p2a, after p1b, 4d
  Calibration on 100 labelled diffs             :p2b, after p2a, 2d
  Backfill of 100 articles                      :p2c, after p2b, 2d
  section Phase 3: live
  Debouncers, live tap to queue                 :p3a, after p2c, 3d
  72-hour soak, then the demo                   :p3b, after p3a, 3d
  section Phase 4: scale-out, later
  Citus, wider slice, new budget                :p4, after p3b, 10d
```

| Phase | What is built | Exit criteria (all must hold) | LLM cost |
| --- | --- | --- | --- |
| **0. Measure** | Cloudflare account on Workers Paid; PlanetScale Postgres from the Cloudflare dashboard; Wikimedia OAuth 2 client; `StreamTap` writing the filtered slice to R2 for 7 days | measured edits a day for the 496 articles and 7,200 items (replaces the 150/day estimate); zero gaps across reconnects, checked against `recentchanges` from the Action API for the same window | $0 |
| **1. Wikidata** | Postgres backend; schema from the Citus thread; replayer over Wikidata revision history; workbench served from Workers static assets and the Container | W1 and W5 below pass; the Timeline screen (doc 20) shows real CEO changes on both axes | $0 |
| **2. Text backfill** | gate Worker, infobox parser, diff windows; calibration of effort and of Workers AI; backfill of 100 articles | W2, W3 and W7 pass; spend recorded per call | about $0.85 |
| **3. Live** | `PageDebouncer`s, live tap to the queue, change alerts on Wikipedia vs Wikidata disagreements, Ask chat over the live graph | W4, W5 and W6 hold over a 72-hour soak; daily spend under $0.10 | about $0.03/day |
| **4. Scale-out (later)** | Citus per the other thread; a wider slice; optional Workers AI first pass; optional read routes on Python Workers | new gates and a new budget agreed with George | new budget |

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

W2 and W3 are a strong test of the extractor: the gold labels come from an independent source, and the valid times have stated precision. The synthetic temporal world cannot offer that.

## 9. Running cost of the infrastructure (estimate, per month)

| Item | Cost |
| --- | --- |
| Workers Paid plan (includes Queues, DO, KV, R2 allowances at this scale) | $5 |
| PlanetScale Postgres PS-5 single node, 10 GB included | $5 |
| One `basic` Container kept warm (1 GiB, 1/4 vCPU, active CPU about 10%) | about $8 |
| Workers AI embeddings for about 50,000 short texts | under $0.10 |
| Hyperdrive, R2 (a few GB of NDJSON), Vectorize if used | about $0 to $1 |
| **Total without the LLM** | **about $19** |

Moving the Container to `standard-1` (4 GiB) for faster snapshots adds about $20.

## 10. Risks

| Risk | Effect | What we do |
| --- | --- | --- |
| Wikimedia rate limits on shared Cloudflare egress IPs | 429s, slow backfill | OAuth 2 token per client, at most 3 requests in flight, honour `Retry-After`; the replayer paces itself |
| EventStreams drops the connection (seen after 108 s) | gaps | `Last-Event-ID`, alarms reconnect, W5 checks completeness |
| DO kept alive only 15 minutes per outbound operation | the tap dies quietly | reconnect from an alarm every 30 seconds if no event arrived; count reconnects |
| Container has no disk and may restart at any time | lost in-memory snapshots | the store is in Postgres; snapshots are caches and are rebuilt |
| Transaction time from `rev_dt` instead of our clock | a late correction to old history cannot be written as "past belief" | keep `ingested_at` and make it queryable; open question 1 |
| The LLM budget runs out mid-phase | stalled Phase 2 or 3 | every call is capped before it is sent (existing `BudgetExceeded`); Wikidata ingestion keeps running at $0 |
| The slice edit rate is far above the estimate | cost | Phase 0 measures it before any model call |
| Licence | Wikipedia text is CC BY-SA 4.0, Wikidata is CC0 | show source links and authors on evidence (the source drawer already does), keep the demo non-commercial or attribute properly |

## 11. Open questions for George

1. **Transaction time**: revision timestamp (recommended, gives "what did Wikipedia say on date X"), or our ingest time with the revision time as a plain attribute?
2. **Slice**: S&P 500 companies and their neighbours (recommended, close to the customer domain), or football (more change, more spectacle)?
3. **Citus specifically, or any sharded Postgres?** Citus cannot run on Cloudflare and PlanetScale does not offer it. PlanetScale's own sharded Postgres (Neki) can be bought through Cloudflare.
4. **Budget**: is $3.30 the limit for the whole demo, or will there be more for Phase 3 and beyond? Is the Batch API acceptable for the one-off text backfill?
5. **Accounts**: does a Cloudflare account on Workers Paid exist, and may we register a Wikimedia OAuth client for the project?

## Sources

- Cloudflare: [Python Workers and FastAPI](https://developers.cloudflare.com/workers/languages/python/packages/fastapi/), [Python packages](https://developers.cloudflare.com/workers/languages/python/packages/), [Containers pricing and instance types](https://developers.cloudflare.com/containers/pricing/), [Containers FAQ (disk)](https://developers.cloudflare.com/containers/faq), [Containers connecting to bindings](https://developers.cloudflare.com/containers/platform-details/workers-connections/), [Hyperdrive](https://developers.cloudflare.com/hyperdrive/) and [pricing](https://developers.cloudflare.com/hyperdrive/platform/pricing/), [PlanetScale through Cloudflare](https://developers.cloudflare.com/hyperdrive/planetscale/) and [the announcement](https://blog.cloudflare.com/deploy-planetscale-postgres-with-workers), [Queues limits](https://developers.cloudflare.com/queues/platform/limits), [Durable Objects outbound connections](https://developers.cloudflare.com/changelog/post/2026-06-19-outbound-connections-keep-dos-alive/), [Vectorize limits](https://developers.cloudflare.com/vectorize/platform/limits), [Workers AI pricing](https://developers.cloudflare.com/workers-ai/platform/pricing/), [Workflows step limits](https://developers.cloudflare.com/changelog/post/2026-03-03-step-limits-to-25k/)
- PlanetScale: [$5 single-node Postgres](https://planetscale.com/blog/5-dollar-planetscale), [pgvector](https://planetscale.com/docs/postgres/extensions/pgvector), [extensions](https://planetscale.com/docs/postgres/extensions)
- Wikimedia: [EventStreams](https://www.mediawiki.org/wiki/EventStreams), [Recent changes stream](https://www.mediawiki.org/wiki/API:Recent_changes_stream), [API rate limits](https://www.mediawiki.org/wiki/Wikimedia_APIs/Rate_limits), [dumps](https://dumps.wikimedia.org/)
- Claude prices: Haiku 5.5 $0.10 / $0.50 per million tokens, as in `src/ontosvc/backends/claude.py`
- This repository: docs 02 (evaluation), 13 (bitemporal), 15 (valid time from Claude), 17 (change alerts), 20 (timeline), 22 (Neo4j), `evals/replay.py`
