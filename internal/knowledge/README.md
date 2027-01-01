# Knowledge

The facts: things, what is said about them, the words that prove it, and since when it holds. Reading facts out of documents and correcting them belong here too.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/ontology-and-facts-phone.svg">
<img src="../../docs/diagrams/ontology-and-facts.svg" alt="How facts use the ontology"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Entity | A thing, such as one customer |
| Fact | What a document says about a thing. The code also calls it an assertion |
| Evidence | The quote that a fact rests on |
| Merge | Two entities that turned out to be one. It can be undone |
| Contradiction | Two facts that cannot both hold |
| Theme | A group of entities that are closely linked by facts. Themes have levels, from broad to fine |
| Review item | Something a person should look at. Nothing waits for it |
| Run | One pass of extraction over documents |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `knowledge` | Entities, facts, evidence, merges, contradictions, summaries, themes and history | `KnowledgeService` | `knowledge` |
| `knowledge/extraction` | Finds classes and properties in documents, and reads documents into facts | `ExtractionService` | `extraction` |
| `knowledge/review` | What people correct, suggest and discuss, and what Argus learns from it | `ReviewService` | `review` |

## Rules

- Every fact has two times: when it holds, and when Argus knew it. Nothing is overwritten.
- What an agent reads counts at once. People correct it afterwards, and later runs keep to what a person decided.
- `knowledge` does not import `extraction` or `review`. Both build on it.
- Themes are found again on the first read after a change. Their tables hold ids and numbers, never words.
- Documents are read through `ports/documents`.

## Read more

- [Entities and facts](../../docs/pages/entities-and-facts.html)
- [Themes](../../docs/pages/themes.html)
- [Time](../../docs/pages/time.html)
- [Algorithms](../../docs/pages/algorithms.html)
- [Review](../../docs/pages/review.html)
- [Quality and history](../../docs/pages/quality-and-history.html)
