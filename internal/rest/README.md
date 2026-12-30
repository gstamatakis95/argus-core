# REST

The routes that the workbench uses, over `internal/core`.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/ways-in-phone.svg">
<img src="../../docs/diagrams/ways-in.svg" alt="The ways into Argus"></picture>

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `rest` | One handler for every path, with the right it needs |  |  |

## Rules

- A handler reads the request, calls a domain and shapes the answer. It decides nothing.
- A refusal of a domain becomes a status in one place, `errors.go`.

## Read more

- [Usage](../../docs/pages/usage.html)
