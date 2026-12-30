# Kit

What every domain builds on. The kit knows no domain.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/two-times-phone.svg">
<img src="../../docs/diagrams/two-times.svg" alt="How the store keeps two times"></picture>

## Packages

| Package | What it holds |
| --- | --- |
| `kit/agentloop` | A model that uses tools round by round, within limits |
| `kit/algo` | Algorithms that can be swapped by name, and their parameters |
| `kit/basic` | Small helpers for numbers, lists, sets and loose JSON values |
| `kit/bitemporal` | Days and moments, and the two times of a fact |
| `kit/config` | `argus.yaml` as types |
| `kit/db` | The database as an interface |
| `kit/db/dbtest` | A database for a test |
| `kit/db/mem` | The database in memory |
| `kit/db/pg` | The database in Postgres, its migrations and the upgrade |
| `kit/docs` | Documents and passages as search sees them, and the index in memory |
| `kit/expr` | Conditions on rows, for both databases |
| `kit/fault` | The one way to refuse |
| `kit/flow` | The rules of automations: read, checked, matched and run |
| `kit/guidance` | What people tell the models in their own words |
| `kit/jobs` | The queue, in Postgres and in memory |
| `kit/outbound` | Requests to places outside, and which are allowed |
| `kit/rdf` | RDF, SHACL, SPARQL and the types of XSD |
| `kit/record` | The fields of a JSON object |
| `kit/rpc` | Serving and calling services |
| `kit/scope` | The workspace and the namespace of a call |
| `kit/settings` | Settings and how layers of them combine |
| `kit/store` | Rows with every version of them |
| `kit/textutil` | Words, names and spellings |
| `kit/tool` | Tools that an agent can call |

## Rules

- The kit imports nothing from a domain. `make check` refuses it.
- A helper that a second package needs moves here, and is written once.
- A new package needs a reason: first look for one above that it fits in.

## Read more

- [Architecture](../../docs/pages/architecture.html), and how to [swap a part](../../docs/pages/architecture.html#swap-a-part)
- [Swapping an algorithm](../../docs/pages/algorithms.html)
