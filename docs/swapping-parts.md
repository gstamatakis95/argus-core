# Swapping a part

Argus reaches everything outside itself through an interface. You can change the database, the file store or the model without touching the code that finds facts.

![Seven parts, each with a version for a server, one for your laptop, and a place for your own](diagrams/swapping.svg)

This page is about the parts around Argus. For the steps that find and maintain facts, see [swapping an algorithm](algorithms.md).

The middle column is also what the tests use. They need no server, and nothing has to be mocked by hand.

## Run without a database

```bash
ARGUS_DATABASE_URL=memory:// go run ./cmd/argus demo     # http://127.0.0.1:8080
go test ./...                                            # in memory too, unless ARGUS_TEST_DATABASE_URL is set
```

Everything is gone when the process ends.

## Add your own

| To replace | Write a Go type for | Check it with | Plug it in |
| --- | --- | --- | --- |
| Database | `db.DB` and `db.Tx`, about ten operations on rows | `internal/kit/db/dbtest` | Register its address scheme, as `internal/kit/db/pg` does |
| Work queue | `jobs.Store` | `internal/kit/jobs/jobstest` | Register its address scheme, as `internal/kit/jobs/pg` does |
| Search index | `search.Index` | `ports/search/searchtest` | `server.Options.Index` |
| Document store | `documents.Store` in `ports/documents` | `ports/documents/documentstest` | `server.Options.Documents` |
| Files | `blob.Store` | the tests in `ports/blob` show what to expect | `server.Options.Blobs` |
| Model provider | `llmgateway.Provider`, or a [plug-in in any language](../examples/llm-plugin/README.md) | | `ARGUS_LLM_ROUTES` ([the LLM Gateway](llm-gateway.md)) |
| Who may call | `access.Authenticator` and `access.Authorizer` | | `server.Options` |
| Telemetry | `telemetry.Sink` | | `ARGUS_TELEMETRY` |

The database, search and queue checks are ready-made test suites. Run one against your version: when it passes, the rest of Argus works on it.

## Good to know

- Argus has two layers. The document store keeps documents, their text and passages, finds passages for a question, and needs no model. A store that cannot search gets a search index of ours in front of it. The knowledge layer finds facts in them. It reads documents through `documents.Store` only, and hears of new, changed and deleted ones from the store's change feed, or by comparing when the store has none. What was read from a deleted document goes with it.
- There is no SQL outside the Postgres adapters and the migrations, and the linter keeps it that way. The parts of Argus describe what they want, for example "rows of this table where the status is open", and the adapter turns that into a query.
- That is also why there is no query builder such as Squirrel. It would still produce SQL, so another kind of database could not take its place.
- Walking the graph has a fast version for Postgres and a plain one that works on any database. A test checks that both give the same answer.
