# Documents

What comes in, and how it is put in order. The lower layer, `ingest`, turns every source into a document and needs no model. The other three group documents and read their fields.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/layers-phone.svg">
<img src="../../docs/diagrams/layers.svg" alt="Documents below, knowledge above"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Document | The text of one source, kept as it was. A new text is a new revision |
| Passage | A piece of a document that search finds and a fact can quote |
| Record | A document with many fields, such as a large JSON object |
| Kind | Records with about the same fields |
| Item | An object in a list of a record, which can be a thing of its own in the graph |
| Pattern | Documents with the same wording |
| Topic | Documents that mean about the same |
| Subject | A place in a taxonomy, a tree from broad to narrow |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `documents/ingest` | Reads files, pages and streams into documents, and tells others what changed | `IngestService` | `ingest` |
| `documents/records` | Keeps the fields of records where they can be filtered, and maps them to facts | `RecordsService` | `records` |
| `documents/clusters` | Groups documents by wording and by meaning | `ClustersService` | `clusters` |
| `documents/taxonomies` | Drafts trees of subjects and files documents under them | `TaxonomiesService` | `taxonomies` |

## Rules

- `ingest` knows no model and no fact. It can be replaced by another store that answers `ports/documents`.
- `records`, `clusters` and `taxonomies` read documents through `ports/documents` and never import `ingest` or each other.
- What they add to the graph goes through a port called `Graph`, which `internal/core` fills.

## Read more

- [The two layers](../../docs/pages/architecture.html#two-layers)
- [Records](../../docs/pages/records.html)
- [Clusters](../../docs/pages/clusters.html)
- [Taxonomies](../../docs/pages/taxonomies.html)
- [Streams](../../docs/pages/streams.html)
