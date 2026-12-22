# Archive

The long design notes, as they were written while Argus was built in December 2026. They hold the reasoning, the measurements and the limits behind the short [guides](README.md). Nothing here is kept up to date.

Three things to know when reading them:

- Argus was written in Python until 22 December 2026. Commands that start with `ontosvc` and files that end in `.py` belong to that version. [Note 23](23-go-port.md#the-python-version) says where to find it.
- Storage changed several times: Elasticsearch, then Neo4j, then Postgres with OpenSearch, which is what runs today.
- The diagrams are kept as pictures in their old style.

| Note | What is in it | Guide |
| --- | --- | --- |
| [01](01-survey-and-algorithm-design.md) | Survey of papers and frameworks, and the algorithm chosen | [How it works](../how-it-works.md) |
| [02](02-evaluation-criteria.md) | Every metric and release gate, defined | [Quality](../quality.md) |
| [03](03-architecture.md) | The first architecture | [Architecture](../architecture.md) |
| [04](04-implementation.md) | What was built first, and what the evaluations changed | [How it works](../how-it-works.md) |
| [05](05-evaluation-report.md) | Scores on the synthetic test sets | [Quality](../quality.md) |
| [06](06-workbench.md) | The workbench, screen by screen | [Workbench](../workbench.md) |
| [07](07-public-benchmarks.md) | Scores on five public benchmarks | [Quality](../quality.md) |
| [08](08-team-curation.md) | Team features | [Review](../review.md) |
| [09](09-consensus-discovery.md) | Three readings and a vote | [How it works](../how-it-works.md) |
| [10](10-hindsight-graphiti-features.md) | Comparison with Hindsight and Graphiti | |
| [11](11-knowledge-passes.md) | Joining duplicates, ending facts, summaries | [How it works](../how-it-works.md) |
| [12](12-elasticsearch-and-cdc.md) | Elasticsearch with Debezium. Replaced | |
| [13](13-bitemporal.md) | Two kinds of time | [Time](../time.md) |
| [14](14-past-reads-from-elasticsearch.md) | Past reads from Elasticsearch. Replaced | |
| [15](15-valid-time-from-claude.md) | Dates read by a model | [Time](../time.md) |
| [16](16-ask-the-graph.md) | Ask | [Ask and search](../ask-and-search.md) |
| [17](17-change-alerts.md) | Alerts | [Review](../review.md) |
| [18](18-dropping-files.md) | Adding files | [Workbench](../workbench.md) |
| [19](19-standards-alignment.md) | schema.org, FIBO and exports | [Workbench](../workbench.md) |
| [20](20-timeline.md) | The timeline | [Workbench](../workbench.md) |
| [21](21-active-learning.md) | The learning queue | [Review](../review.md) |
| [22](22-neo4j.md) | Neo4j as the only store. Replaced | |
| [23](23-go-port.md) | The move from Python to Go, contracts, retrieval, settings | [Architecture](../architecture.md) |
| [24](24-reasoner.md) | The reasoner in full | [Reasoner](../reasoner.md) |
| [Review of 15 December](review-2026-12-15.md) | Correctness check of notes 01 to 03 | |
