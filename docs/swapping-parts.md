# Swapping a part

Argus reaches everything outside itself through an interface. You can change the database, the file store or the model without touching the code that finds facts.

<picture><source media="(max-width: 1199px)" srcset="diagrams/swapping-phone.svg">
<img src="diagrams/swapping.svg" alt="Nine parts, each with the version argus-platform uses, one that needs no server, and a place for your own"></picture>

This page is about the parts around Argus. For the steps that find and maintain facts, see [swapping an algorithm](algorithms.md).

Core itself comes with Postgres, OpenSearch, the models and the whole middle column. S3, the access service and everything about Datadog are adapters in argus-platform.

The middle column is also what the tests use. They need no server, and nothing has to be mocked by hand.

## Run without a database

```bash
ARGUS_DATABASE_URL=memory:// go run ./cmd/argus demo     # http://127.0.0.1:8080, admin and admin
go test ./...                                            # in memory too, unless ARGUS_TEST_DATABASE_URL is set
```

Everything is gone when the process ends.

## Add your own

| To replace | Write a Go type for | Check it with | Plug it in |
| --- | --- | --- | --- |
| Database (inside core only) | `db.DB` and `db.Tx`, about ten operations on rows | `internal/kit/db/dbtest` | Register its address scheme, as `internal/kit/db/pg` does |
| Work queue (inside core only) | `jobs.Store` | `internal/kit/jobs/jobstest` | Register its address scheme, as `internal/kit/jobs/pg` does |
| Search index | `search.Index` | `ports/search/searchtest` | `server.Options.Index` |
| Reranker | `rerank.Reranker` in `ports/rerank` | `ports/rerank/reranktest` | `server.Options.Reranker`, with `search.reranker` as `service` |
| Document store | `documents.Store` in `ports/documents` | `ports/documents/documentstest` | `server.Options.Documents` |
| Guides at `/docs` | a folder with Markdown and a `site.json` menu | it logs what is wrong and leaves the guides out | `server.Options.Guides` |
| Files | `blob.Store` | the tests in `ports/blob` show what to expect | `server.Options.Blobs` |
| Model provider | `llmgateway.Provider`, or a [plug-in in any language](../examples/llm-plugin/README.md) | | `server.Options.Models` or `models.providers`, then `models.routes` ([the LLM Gateway](llm-gateway.md#choosing-a-provider)) |
| Who somebody is | `identity.Provider`, or a [plug-in in any language](identity-providers.md) | `ports/identity/identitytest` | `server.Options.Providers`, `sign_in.plugins` |
| Who decides about [rights](people-and-access.md) | `access.Engine` in `ports/access` | `ports/access/accesstest` | `server.Options.Engine` |
| A copy of the rights somewhere else, such as a policy service | `access.Follower` in `ports/access` | | `server.Options.Follower` |
| [Telemetry](telemetry.md) | `telemetry.Sink` | | `telemetry.Register`, then `telemetry` |
| The head of the workbench page, for a script of your own | HTML | | `server.Options.Head` |

The interfaces of the database and the queue are in `internal`, so a new one of these is a change to core. Everything else can come from a program that uses core [as a library](../README.md#use-it-as-a-library).

<picture><source media="(max-width: 1199px)" srcset="diagrams/same-tests-phone.svg">
<img src="diagrams/same-tests.svg" alt="The version in memory, the one on a server and yours all have to pass the same tests"></picture>

The database, search and queue checks are ready-made test suites. Run one against your version: when it passes, the rest of Argus works on it.

## Good to know

- The document store is the bigger of these swaps. [Two layers](layers.md) says what a store must give and what happens when it cannot do everything.
- There is no SQL outside the Postgres adapters and the migrations, and the linter keeps it that way. The parts of Argus describe what they want, for example "rows of this table where the status is open", and the adapter turns that into a query.
- That is also why there is no query builder such as Squirrel. It would still produce SQL, so another kind of database could not take its place.
- Walking the graph has a fast version for Postgres and a plain one that works on any database. A test checks that both give the same answer.
