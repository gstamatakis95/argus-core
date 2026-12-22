# Docs

These are the docs of **argus-core**: the extraction algorithm, its evaluation, the workbench and every feature of the lab. The hosted service built on it, with its design overview, storage (Postgres and OpenSearch), tenancy, sign-in and infrastructure, is documented in [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/README.md).

[![Diagram: Docs](diagrams/docs-index/01-docs.svg)](diagrams/docs-index/01-docs.d2)

Docs 04 to 22 were written while core was in Python. What they say about behaviour still holds, and [23](23-go-port.md#where-it-differs-from-the-python-version) lists the differences. Read their file names and `ontosvc` commands as history: [usage.md](usage.md) has today's commands.

Docs 01 to 03 are Markdown snapshots of the three design docs, exported after the correctness review of 15 December 2026. The live, editable versions are linked in each row.

| Doc | Snapshot | Live doc |
| --- | --- | --- |
| Using `argus`: every command, the API by task, evaluations, models and their credentials, code layout | [usage.md](usage.md) | |
| Survey and algorithm design | [01-survey-and-algorithm-design.md](01-survey-and-algorithm-design.md) | [link](https://claude.ai/artifact/Sp3aVWZMKSLCFPeVzVeB3A) |
| Formal evaluation criteria (authority on metrics and gates) | [02-evaluation-criteria.md](02-evaluation-criteria.md) | [link](https://claude.ai/artifact/AfTpZnqvtcjXtPfkyFdvry) |
| Architecture (its storage section is history: see the platform's design overview) | [03-architecture.md](03-architecture.md) | [link](https://claude.ai/artifact/8Yamxr1exRUpgG9oYx8wAi) |
| (Archived) Review notes of 15 December: what was checked and changed | [archive/review-2026-12-15.md](archive/review-2026-12-15.md) | |
| Implementation as built, deviations from the design, what is not built | [04-implementation.md](04-implementation.md) | |
| Evaluation report: scores and release gates (runs of the Python version) | [05-evaluation-report.md](05-evaluation-report.md) | |
| The workbench UI: screens, review statuses, how fixes feed back, how it is built | [06-workbench.md](06-workbench.md) | |
| Public benchmark evaluation: DialogRE, Re-DocRED, Text2KGBench, LLMs4OL, Schema-Guided Dialogue against published numbers (runs of the Python version) | [07-public-benchmarks.md](07-public-benchmarks.md) | |
| Team curation: product spec (personas, jobs, priorities) and the features as built: roles, discussion, assignment, work queue, conflicts, proposals, quality, glossary | [08-team-curation.md](08-team-curation.md) | |
| Consensus discovery: why the schema changed between runs, the vote over three readings that fixed it, the less noisy stability measurement | [09-consensus-discovery.md](09-consensus-discovery.md) | |
| Features to adopt from Hindsight and Graphiti: comparison with what is built, our storage layer against theirs, prioritized list with value and effort | [10-hindsight-graphiti-features.md](10-hindsight-graphiti-features.md) | |
| Knowledge passes as built: entity resolution beyond the name, contradiction handling for any fact, entity summaries backed by quotes; the scenario evaluation and its gates | [11-knowledge-passes.md](11-knowledge-passes.md) | |
| (Archived; superseded by 22, then by the platform's design overview) Elasticsearch read side and the Debezium change stream: what lives where and why, the read models, hybrid search, both time axes, freshness, operations, what was not moved | [12-elasticsearch-and-cdc.md](archive/12-elasticsearch-and-cdc.md) | |
| The bitemporal graph: valid time and transaction time on every row, the versions log, corrections against changes in the world, timelines, time read from text, source deletion, duplicate merging, time-travel reads, the temporal gates | [13-bitemporal.md](13-bitemporal.md) | |
| (Archived; superseded by 22, then by the platform's design overview) Past reads from Elasticsearch: how a request with `valid_at` / `tx_at` is answered without Postgres, exactness to the microsecond, read models per point, what it costs, what still reads Postgres | [14-past-reads-from-elasticsearch.md](archive/14-past-reads-from-elasticsearch.md) | |
| Valid time read by Claude during extraction: the prompt, the checks, who is believed, live results against the rule reader | [15-valid-time-from-claude.md](15-valid-time-from-claude.md) | |
| Ask the graph: questions in plain words answered with cited facts and source quotes, how a time in the question is read on each axis, the chat screen, the optional model writer, limits | [16-ask-the-graph.md](16-ask-the-graph.md) | |
| Change alerts: what raises one (contradicted, ended, changed), who is told and why, watches and their scope, how the scan reads the versions log, end dates, the alerts screen | [17-change-alerts.md](17-change-alerts.md) | |
| Dropping files on the workbench: drag and drop of PDF, Word, slides, Markdown, text and HTML, how each is read, the background worker and its stages, dates, duplicates and revisions, the empty-ontology case, what is not built | [18-dropping-files.md](18-dropping-files.md) | |
| Aligning the ontology to standards and exporting it: the offline matcher against schema.org and FIBO, how good it is on a labelled set, the Standards review screen, review status and mappings in OWL, SHACL, SSSOM and JSON-LD exports | [19-standards-alignment.md](19-standards-alignment.md) | |
| The timeline screen: the graph and one entity on both time axes, two sliders, what is highlighted (corrections, denials, contradictions), the film route behind it, how to demo it | [20-timeline.md](20-timeline.md) | |
| Active learning for review: the learner, the review order with spot checks, what a verdict changes, the Learning screen, the offline benchmark and its gates | [21-active-learning.md](21-active-learning.md) | |
| (History: Neo4j was removed on 21 December 2026) Neo4j as the only store: why, the data model (rows as nodes, references as relationships), how SQLAlchemy queries become Cypher, both time axes, search on Neo4j indexes, paths, how it is tested. Replaces the storage in 12 and 14 | [22-neo4j.md](22-neo4j.md) | |
| Core in Go: core split into domains that talk gRPC, the shared kit (bitemporal store, scope, Postgres migrations), the Postgres job queue, the pluggable LLM domain, code rules, the order of the port and how it is accepted | [23-go-port.md](23-go-port.md) | |
| The reasoner: "is A a kind of B", "is A a component of B", why, why not and what a change would do, over the ontology, added statements and the knowledge graph; checking data against SHACL shapes; importing OWL documents; the Reasoner screen and the agent tools; what the rules cover and how they are checked | [24-reasoner.md](24-reasoner.md) | |
| Every setting (`ARGUS_*`), checked by a test | [configuration.md](configuration.md) | |
| Datadog on pull requests: static analysis, SCA, Test Optimization and coverage comments, opt-in through the `DD_API_KEY` secret | [datadog-on-pull-requests.md](datadog-on-pull-requests.md) | |

Every diagram is a D2 or chart source under [diagrams/](diagrams/) with its SVG next to it; click a diagram to open its source. `python3 tools/diagrams.py --write` redraws them and `python3 tools/diagrams.py` (CI job `docs`) checks them. Superseded docs are in [archive/](archive/README.md).
