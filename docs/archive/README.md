# Archive

Docs that describe designs which were replaced. They are kept, unchanged apart from their links and diagrams, so
the reasoning behind the current design stays readable. Nothing here describes how the code works today; start at
[00-design-overview.md](https://github.com/gstamatakis95/argus-platform/blob/main/docs/00-design-overview.md) for that. Each doc's banner says what replaced it.

| Doc | What it was | Replaced by |
| --- | --- | --- |
| [12-elasticsearch-and-cdc.md](12-elasticsearch-and-cdc.md) | Elasticsearch read side fed from Postgres by Debezium and Kafka (16 December 2026) | [22](../22-neo4j.md) on 19 December, then [00](https://github.com/gstamatakis95/argus-platform/blob/main/docs/00-design-overview.md) on 21 December: Postgres + OpenSearch with an outbox relay, no Kafka or Debezium |
| [14-past-reads-from-elasticsearch.md](14-past-reads-from-elasticsearch.md) | Time-travel reads answered from Elasticsearch read models (17 December 2026) | The same as 12 |
| [review-2026-12-15.md](review-2026-12-15.md) | Correctness review of docs 01 to 03 on 15 December 2026 | Its fixes are in 01 to 03; later decisions in [00](https://github.com/gstamatakis95/argus-platform/blob/main/docs/00-design-overview.md) |

Moved here on 21 December 2026, when the docs were cleaned up and their Mermaid diagrams were redrawn in D2. A doc
moves here once its design is superseded and no code on `main` follows it any more.
