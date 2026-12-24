# People and access

A workspace is one organization's part of Argus. It has people, agents, teams and namespaces, and roles say who may do what where.

<picture><source media="(max-width: 1199px)" srcset="diagrams/access-model-phone.svg">
<img src="diagrams/access-model.svg" alt="A workspace holds people, agents, teams and namespaces. Roles join a person, an agent or a team to all namespaces or to one"></picture>

| Word | What it is |
| --- | --- |
| Workspace | One tenant. Nobody sees anything of a workspace they are not in |
| Namespace | A part of a workspace with its own ontology, facts and settings |
| Person, agent | Somebody with a role in the workspace. The same rules hold for both, except that an agent never owns a workspace |
| Team | People and agents who get the same roles |
| Role | A set of rights, given on the whole workspace or on one namespace |

On a laptop you need none of this. Whoever runs `argus serve` owns the workspace `default`, and nobody signs in.

## Roles

<picture><source media="(max-width: 1199px)" srcset="diagrams/access-roles-phone.svg">
<img src="diagrams/access-roles.svg" alt="Viewer, reviewer, editor, admin and owner. Each can do what the one before can, and more"></picture>

Make your own role when none of these fits. It is a list of rights, such as `review.decide` or `sources.upload`. `ListRoles` names them all.

You can only give away rights that you have yourself. A workspace always keeps at least one owner.

## How a right is decided

<picture><source media="(max-width: 1199px)" srcset="diagrams/access-check-phone.svg">
<img src="diagrams/access-check.svg" alt="A call says who it is from. Their roles and those of their teams decide. No role with the right means that the call is refused"></picture>

Roles add up. Nothing takes a right away again, so somebody who may read everywhere and edit in one namespace does exactly that. `Effective` lists what somebody may do and which role gives it to them.

## Everything is a call

Each thing you can do for people and rights is a call of `argus.access.v1.AccessService`, over JSON or gRPC. An agent with the right role makes the same calls as a person, with the same refusals.

```bash
api() { curl -s localhost:8080/argus.access.v1.AccessService/$1 -H 'content-type: application/json' "${@:3}" -d "$2"; }

api CreateTeam '{"tenant": "default", "name": "Claims"}'
api AddMember '{"tenant": "default", "name": "Support bot", "kind": "agent", "role": "viewer"}'
```

The second one answers with a token, once. The agent sends it with every call:

```bash
api WhoAmI '{"tenant": "default"}' -H 'Authorization: Bearer argus_...'
```

| To | Call |
| --- | --- |
| See who you are and where you are in | `Me`, `WhoAmI` |
| Manage people and agents | `ListMembers`, `AddMember`, `SetMemberRole`, `RemoveMember` |
| Invite somebody who signs in themselves | `CreateInvite`, `ListSentInvites`, `RevokeInvite`, and for them `ListMyInvites`, `AcceptInvite`, `RejectInvite` |
| Manage teams | `ListTeams`, `CreateTeam`, `UpdateTeam`, `SetTeamMembers`, `DeleteTeam` |
| Give and take roles, on everything or one namespace | `ListGrants`, `Grant`, `Revoke` |
| Make your own roles | `ListRoles`, `CreateRole`, `UpdateRole`, `DeleteRole` |
| See what somebody may do, and why | `Effective`, `Check` |
| Read who changed what | `ListAudit` |
| Manage tokens | `ListTokens`, `CreateToken`, `RevokeToken` |
| Manage workspaces | `CreateWorkspace`, `RenameWorkspace`, `PauseWorkspace`, `ResumeWorkspace`, `DeleteWorkspace` |

The full contract is [access.proto](../proto/argus/access/v1/access.proto).

## Tokens

- A token is shown once. Argus keeps only a hash of it.
- It opens one workspace, and does what its owner may do there. When their role changes, so does the token.
- It lasts as long as you say, and a token never makes one that outlives it.
- An agent cannot make tokens for itself. Somebody who manages people does.

`argus access init "Maria"` prints a token for the owner of the workspace `default`. Use it for the first way in, or when an owner lost theirs. It works on the machine that has the database, and nowhere else.

## Leaving

A paused workspace keeps everything and lets nobody work in it. A deleted one closes at once, and a background job erases its namespaces, files, people and queued work. What was spent on models stays on the bill. The workspace `default` cannot be deleted.
