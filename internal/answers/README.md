# Answers

What people and agents get out: search, answers with their sources, documents that keep themselves up to date, and tests of how good the answers are.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/ask-phone.svg">
<img src="../../docs/diagrams/ask.svg" alt="From a question to an answer"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Anchor | The entity or class that a question names, where reading starts |
| Citation | A number in an answer that leads to a fact and its quote |
| Reflect | A model that searches several times before it answers |
| Overview | An answer to a broad question: many facts and passages in groups that are made on the spot, or the themes of the graph |
| Live document | A text that is written again when its sources change |
| Dataset | Questions with what a right answer looks like |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `answers/search` | Finds facts, entities and passages by words, by meaning and along relations | `SearchService` | `search`, and the index |
| `answers/search/graphpg` | Walks the graph with statements of Postgres |  |  |
| `answers/search/searchtest` | The dated world that the tests search in |  |  |
| `answers/ask` | Answers a question with a source for every sentence | `AskService` |  |
| `answers/livedocs` | Writes documents and keeps them up to date | `LiveDocsService` | `livedocs` |
| `answers/answertests` | Asks the questions of a dataset and scores the answers | `AnswerTestsService` | `answertests` |

## Rules

- It reads facts and never changes them.
- Every sentence of an answer cites a fact or a passage. An answer that cites something it was not given is thrown away.
- `livedocs` and `answertests` ask through a port, which `internal/core` fills with `ask`.

## Read more

- [Ask and search](../../docs/pages/ask-and-search.html)
- [Live documents](../../docs/pages/live-documents.html)
- [Answer tests](../../docs/pages/answer-tests.html)
