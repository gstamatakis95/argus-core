# People

Who calls, which workspaces they are in, and what they may do. Every call that changes something is checked here first.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/access-model-phone.svg">
<img src="../../docs/diagrams/access-model.svg" alt="People, teams, roles and grants"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Workspace | The home of a team, with a wall around its data. The code also calls it a tenant |
| Member | A person or an agent in a workspace |
| Role | A named list of actions |
| Grant | A role that a member or a team has in a workspace or in one namespace |
| Token | What an agent signs in with. Only its hash is kept |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `people` | Members, teams, roles, grants, invites, tokens, passwords, sign-in and the check of a right | `AccessService` | `access` |
| `people/store` | Where all of that is kept, in Postgres or in memory |  |  |
| `people/store/storetest` | The questions that both ways of keeping it must answer alike |  |  |

## Rules

- A change and its line in the audit log are one transaction.
- Rows belong to a workspace and not to a namespace, so they are not in the bitemporal store of the other domains. Row-level security holds the wall between workspaces.
- No other domain imports this one. They ask `ports/access` whether a caller may do something.
- A new right is an action in `ports/access`, named by the domain that needs it.

## Read more

- [People and access](../../docs/pages/people-and-access.html)
- [Your own sign-in](../../docs/pages/people-and-access.html#your-own-sign-in)
