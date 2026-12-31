# Core

Every domain in one process. It opens them over one database, hands each the ports it needs, and holds what takes more than one domain.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/domains-phone.svg">
<img src="../../docs/diagrams/domains.svg" alt="How the parts work together"></picture>

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `core` | Opening and wiring, jobs, agent tools, the graph as RDF, clones, merging and splitting whole ontologies, samples and `argus load` |  |  |

## Rules

- It is the only place where domains meet. A domain that needs another one gets a port, and the port is filled here.
- It knows no routes. `internal/rest` and `server` put it on the network.
- Rules about one domain belong in that domain.

## Read more

- [Architecture](../../docs/pages/architecture.html)
- [Samples](../../docs/pages/samples.html)
- [Entries](../../docs/pages/entries.html)
