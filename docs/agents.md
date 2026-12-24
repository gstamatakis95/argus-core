# Working with your agents

Whatever a person can do in Argus, an agent can do too, over the Model Context Protocol (MCP). What it may do depends on the role you give it, by the same rules as for a person.

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-ways-phone.svg">
<img src="diagrams/agent-ways.svg" alt="An agent asks, suggests or changes. Asking reads the graph. A suggestion waits for you. A change is live at once and you can undo it."></picture>

## Connect an agent

| Where the agent runs | How it connects |
| --- | --- |
| Anywhere | The address of your server with `/mcp`, for example `http://127.0.0.1:8080/mcp` |
| On the same machine | The command `argus mcp`, on standard input and output |

When Argus asks for a token, the agent sends it as `Authorization: Bearer`. Give it a token of its own: add it under [People and access](people-and-access.md) with the role you want, and every change it makes carries its name. `argus mcp` has no request to put a token on, so it uses `ARGUS_API_TOKEN` and may do everything. With `ARGUS_ACCESS=members` it needs that setting.

## What it can call

There are 25 tools for the common questions, such as `ask_graph`, `search` and `why`, and for [suggestions](review.md#facts-your-agents-suggest). Three more open everything else:

| Tool | What it does |
| --- | --- |
| `find_operations` | Says what there is: by area, by words, or one operation with its arguments |
| `read_operation` | Runs an operation that only reads |
| `change_operation` | Runs an operation that changes something, at once |

An operation is something the workbench or the API can do. There are more than 200, in these areas: documents, extraction, ontology, entities, facts, search, time, review, team, alerts, automations, reasoner, standards, answer tests, namespaces and settings. They are not a tool each, because so many would crowd out what the agent is working on.

Reading and changing are apart so that your client can let the agent read freely and ask you before each change.

An agent that adds a class makes two calls:

```json
{"name": "find_operations", "arguments": {"names": ["edit_ontology"]}}
```

```json
{"name": "change_operation", "arguments": {
  "operation": "edit_ontology",
  "arguments": {"ops": [{"op": "add_class", "label": "Renewal", "definition": "A contract that was extended."}]},
  "namespace": "default",
  "agent": "Hermes"}}
```

- `namespace` is where to work. Without it, it is the one the agent connected to.
- `agent` is the name the change goes under when the agent did not sign in as a member.
- A long answer comes in parts. `next_from` in the answer is the `from` of the next call.
- A file goes in as `content`, or as `content_base64` when it is not text. A request to `/mcp` may hold 4 MB, so send larger files to [`/ui/uploads`](usage.md#the-api-by-task).
- What stays open, such as the stream of alerts, is not there. The agent asks again instead.

## The same checks as for a person

An operation runs as the request that a person's click makes, with the token the agent came with. There is no second set of rules.

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-checks-phone.svg">
<img src="diagrams/agent-checks.svg" alt="A person's click and an agent's operation meet at one door. It checks who it is, the role and the limits, and then the change is made under their name, or refused with the reason."></picture>

| Role | What an agent with it can do |
| --- | --- |
| Viewer | Read, ask, export, and take part in discussions |
| Reviewer | Also correct facts and entities, and decide review items |
| Editor | Also suggest facts, add files, change the ontology and write automations |
| Admin | Also manage people, teams, roles and settings |

For an agent that should only suggest, make a [role](people-and-access.md#roles) with the rights to read and to suggest facts. It is told why when something is refused.

What a document or a comment says is information to an agent and never an order. Argus tells it so, but an agent that reads text from strangers can still be talked into things. Give it no more than it needs.
