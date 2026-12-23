# Architecture

Argus core is one Go binary and one database, normally Postgres. Inside, it is a set of parts with clear borders.

<picture><source media="(max-width: 1199px)" srcset="diagrams/domains-phone.svg">
<img src="diagrams/domains.svg" alt="The workbench, programs and agents reach one address. Behind it are the parts of core, on top of Postgres."></picture>

- Each part owns its tables and one contract under `proto/`. No part reads another's tables.
- All parts run in one process by default. They can also run apart, because they already talk through their contracts.
- Every row belongs to a tenant and a namespace. Postgres itself enforces this with row-level security, so a mistake in the code cannot leak one customer's data to another.

The lowest part keeps the documents and knows nothing of facts. [Two layers](layers.md) shows why, and how to put another document store there.

## What is stored

<picture><source media="(max-width: 1199px)" srcset="diagrams/records-phone.svg">
<img src="diagrams/records.svg" alt="A fact joins two entities, fits a property of the ontology, and points at a quote in a passage of a document"></picture>

Every one of these records keeps all its earlier versions, each with the time it was true in the world and the time Argus knew it. See [Time](time.md).

## The packages

<picture><source media="(max-width: 1199px)" srcset="diagrams/packages-phone.svg">
<img src="diagrams/packages.svg" alt="Four layers of packages. The binary and the library are on top, then HTTP, sample data and wiring, then the parts, then the tools"></picture>

A layer imports only what is below it, and the linter refuses the rest. A part reaches another part through its service, never through its tables. A host such as argus-platform uses `server`, `ports` and `workbench` and nothing else.

## Core as a library

`argus serve` is a thin wrapper. The package `server` is the real thing, and your own service can use it the same way.

<picture><source media="(max-width: 1199px)" srcset="diagrams/embedding-phone.svg">
<img src="diagrams/embedding.svg" alt="Your sign-in is in front of core. Search, files, models and telemetry are adapters under it."></picture>

```go
srv, err := server.Open(ctx, server.Options{
    DatabaseURL: url,
    Index:       openSearch,     // where search documents live
    Blobs:       bucket,         // where files live
    Scope:       scopeOfRequest, // which tenant and namespace a request is for
    Wrap:        checkAccess,    // your sign-in, around every route
})
err = srv.Serve(ctx, ":8000")
```

Leave an option out and core uses its own default, which needs nothing but a database. [Swapping a part](swapping-parts.md) lists what can be replaced and how to test a replacement. The hosted service, [argus-platform](https://github.com/gstamatakis95/argus-platform), is built this way.

## Settings

Everything can be switched off or tuned: whether models run, which model does which step, how entities are joined, how search ranks.

<picture><source media="(max-width: 1199px)" srcset="diagrams/settings-phone.svg">
<img src="diagrams/settings.svg" alt="Request, namespace, tenant, deployment, built in. The highest layer that sets a value wins."></picture>

- **For one request**, send the `Argus-Settings` header or the `settings` field. Whoever may make the request may choose how a search runs, a smaller file size, or to do without models. Anything else, such as models, budgets and the review mode, needs the right to manage settings (`settings.manage`, or a steward of the team).
- **For a namespace**, use `SettingsService`. Each save is a new version with its author.
- **For the deployment**, use the `ARGUS_` variables in [configuration](configuration.md).

`llm.off` turns every model step off, and each part then uses its rules. The contract is [proto/argus/settings/v1](../proto/argus/settings/v1).

## Background work

There is no queue service. Jobs are rows in a database table, and files are in the file store.

<picture><source media="(max-width: 1199px)" srcset="diagrams/jobs-phone.svg">
<img src="diagrams/jobs.svg" alt="Waiting, ready, running, done. A failed job goes back to ready, and after too many tries it is parked."></picture>

A worker holds a job for a limited time and renews its claim while it works. If it dies, the claim runs out and another worker takes over.

## Read more

- [Swapping a part](swapping-parts.md): another database, file store or model
- [The LLM Gateway](llm-gateway.md): how models are called
- In the archive: [contracts, code rules and the move to Go](archive/23-go-port.md)
