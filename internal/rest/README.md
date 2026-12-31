# Calls over several domains

The calls that need several domains, over `internal/core`, and the few routes for files. There is no REST API: the folder keeps its name from the time when there was one.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/ways-in-phone.svg">
<img src="../../docs/diagrams/ways-in.svg" alt="The ways into Argus"></picture>

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `rest` | What happens around every call, the calls over several domains, and the files that go in and out |  |  |

## Rules

- A call reads its message, asks the domains and shapes the answer. It decides nothing.
- What one domain can answer alone is a call in the service of that domain, not here.
- A route is for files only. Its refusals become a status in one place, `rest.go`.

## Read more

- [Usage](../../docs/pages/usage.html)
