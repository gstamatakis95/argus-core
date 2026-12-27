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

## Sign in

Open the workbench and sign in as `admin` with the password `admin`. Every new Argus starts like that, and `admin` owns the workspace `default`.

<picture><source media="(max-width: 1199px)" srcset="diagrams/getting-in-phone.svg">
<img src="diagrams/getting-in.svg" alt="You sign in with a username and password and own everything. An agent has a token of its own and does what its role allows. A script sends your username and password and may do what you may"></picture>

![The first page asks for a username and a password](img/workbench/sign-in.png)

- **Change your password** with "Password" under your name. Argus keeps only a slow hash of it.
- **Add a colleague** under People, with a username and a first password that you tell them. Ask them to change it, since you know it too. Once somebody left every workspace, their username is free again.
- **Connect an agent** with [a token of its own](agents.md#connect-an-agent). It never needs your password.
- **Call the API** with `curl -u admin:admin`, or with a token.
- **Lost the password?** `argus access password` makes it `admin` again, and `argus access password maria secret` sets that of somebody else. Whoever can open the database can do this.

**Before others can reach it, change the password.** With `admin` as the password, whoever can reach the address of your Argus owns it: they read, change and delete everything. `argus serve` listens to your own machine only, so nobody else can. Before you change `addr`, publish the port or put a proxy in front, change the password. Argus warns you in its log and in the workbench until you do.

A new Argus that is given an `ARGUS_API_TOKEN` never opens with `admin`: the token is the first password of `admin`.

To let everybody in without a question, set `sign_in.open: true` in [`argus.yaml`](configuration.md#the-file). To use the sign-in your company has, [plug it in](identity-providers.md), and passwords are off.

You manage all of it in the workbench under **People**, or with [calls](#everything-is-a-call). There you add people and agents, put them in teams, give them roles and read who changed what.

## Roles

<picture><source media="(max-width: 1199px)" srcset="diagrams/access-roles-phone.svg">
<img src="diagrams/access-roles.svg" alt="Member, viewer, contributor, reviewer, editor, admin and owner. Each can do what the one before can, and more"></picture>

An agent that builds the graph is an editor, and one that answers and suggests is a contributor. [Connect an agent](agents.md#connect-an-agent) asks what it is for. Whatever its role, an agent does not confirm anything and does not override [what a person confirmed](agents.md#whose-work-it-is). It works for whoever added it, and the list of people and the history say so.

A member can open the workspace and nothing in it. Pick it for somebody who should see one namespace only, and give them a role there.

Make your own role when none of these fits. It is a list of rights, such as `review.decide` or `sources.upload`. `ListRoles` names them all.

Whoever may edit the ontology of a namespace can also make it, by adding it or by writing into it. For everybody else a namespace that nobody made is empty, and a comment or a file there is refused with 404.

You can only give away rights that you have yourself. A workspace always keeps at least one owner.

## How a right is decided

<picture><source media="(max-width: 1199px)" srcset="diagrams/access-check-phone.svg">
<img src="diagrams/access-check.svg" alt="A call says who it is from. Their roles and those of their teams decide. No role with the right means that the call is refused"></picture>

Every way in asks the same question: the workbench, REST, the contracts and the agent tools at `/mcp`. A request that stays open is asked about again every 30 seconds, so somebody who loses a right is out within that time.

A request works in the workspace of its token. It may name one in the `Argus-Tenant` header, and a token for another workspace is refused.

Roles add up. Nothing takes a right away again, so somebody who may read everywhere and edit in one namespace does exactly that. `Effective` lists what somebody may do and which role gives it to them.

## Everything is a call

Each thing you can do for people and rights is a call of `argus.access.v1.AccessService`, over JSON or gRPC. An agent with the right role makes the same calls as a person, with the same refusals.

```bash
api() { curl -s -u admin:admin localhost:8080/argus.access.v1.AccessService/$1 -H 'content-type: application/json' "${@:3}" -d "$2"; }

api CreateTeam '{"tenant": "default", "name": "Claims"}'
api AddMember '{"tenant": "default", "name": "Support bot", "kind": "agent", "role": "contributor"}'
```

The second one answers with a token, once. The agent sends it with every call:

```bash
curl -s localhost:8080/argus.access.v1.AccessService/WhoAmI -H 'content-type: application/json' \
  -H 'Authorization: Bearer argus_...' -d '{"tenant": "default"}'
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
| Set a password | `SetPassword` |
| Manage tokens | `ListTokens`, `CreateToken`, `RevokeToken` |
| Manage workspaces | `CreateWorkspace`, `RenameWorkspace`, `PauseWorkspace`, `ResumeWorkspace`, `DeleteWorkspace` |

The full contract is [access.proto](../proto/argus/access/v1/access.proto).

## Who has to say who they are

| A request with | Is from |
| --- | --- |
| A username and password, or the session of a browser | That person |
| An [access token](#tokens) | The agent or person it was made for |
| The `ARGUS_API_TOKEN` | Whoever runs Argus. They may do everything, or act for the member they name in the `X-Argus-Actor` header |
| None of these | Nobody, and it is refused. With `sign_in.open` it is from whoever runs Argus |

After 20 wrong passwords in a minute a username has to wait for the rest of that minute. Whoever is signed in already does not notice. When very many people sign in with a password at once, some have to try again a moment later. Argus answers 429 to both.

## Tokens

- A token is shown once. Argus keeps only a hash of it.
- It opens one workspace, and does what its owner may do there. When their role changes, so does the token.
- It lasts as long as you say, and a token never makes one that outlives it.
- An agent cannot make tokens for itself. Somebody who manages people does.
- A token that you made for somebody else ends when they get a right that you could not give them. Once you left you can give none, so it ends with the first right they gain. A role that adds no right ends no token. The history says which tokens ended.
- When you leave, the tokens you made for others go on working. The history names them, so that an owner can end them.

`argus access init "Maria"` prints a token for the owner of the workspace `default`. Use it where people sign in with a provider: for the first way in, or when an owner lost theirs. It works on the machine that has the database, and nowhere else.

## Leaving

A paused workspace keeps everything and lets nobody work in it. A deleted one closes at once, and a background job erases its namespaces, files, people and queued work. Its key is free for a new workspace only after that. What was spent on models stays on the bill. The workspace `default` cannot be deleted.

Whoever may manage a workspace's settings can also say how much it may ask of models in a minute, under Workspaces, Model limits. See [Limits](llm-gateway.md#limits).
