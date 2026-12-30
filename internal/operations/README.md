# Operations

What agents can do over MCP, and the guides that they and people read inside the program.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/agent-ways-phone.svg">
<img src="../../docs/diagrams/agent-ways.svg" alt="The ways an agent works with Argus"></picture>

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `operations` | The catalogue of operations, the MCP server and the guides at `/docs` |  |  |

## Rules

- Every route and every call is in `catalogue.json`. A test fails when one is missing.
- An operation runs as the request that a click makes, with the rights of the agent.

## Read more

- [Agents](../../docs/pages/agents.html)
