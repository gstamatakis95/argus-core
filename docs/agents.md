# Working with your agents

Whatever a person can do in Argus, an agent can do too, over the Model Context Protocol (MCP). What it may do depends on the role you give it, by the same rules as for a person.

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-ways-phone.svg">
<img src="diagrams/agent-ways.svg" alt="An agent asks, suggests or changes. Asking reads the graph. A suggestion waits for you. A change is live at once and you can undo it."></picture>

## Connect an agent

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-connects-phone.svg">
<img src="diagrams/agent-connects.svg" alt="Claude Code connects with the plugin, Cursor, Codex and others with an address and a token, and an agent on the same machine by starting argus mcp"></picture>

When Argus asks for a token, give the agent one of its own: add it under [People and access](people-and-access.md) with the role you want, and every change it makes carries its name.

### Connect Claude Code

The plugin brings the tools and a skill that teaches Claude to use them well. Start Argus with `argus serve`, then type this in Claude Code:

```
/plugin install argus --marketplace gstamatakis95/argus-core
```

It expects Argus at `http://127.0.0.1:8080` and works in the namespace `default`. For another address, another namespace or a token, run `/plugin configure argus@argus`. Claude Code keeps the token in its own store of credentials.

### Connect another agent

Any program that speaks MCP can connect to `/mcp`. Leave the token out when your Argus asks for none, and the namespace when you use `default`.

**Cursor**, in `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "argus": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer ${env:ARGUS_TOKEN}",
        "X-Argus-Namespace": "default"
      }
    }
  }
}
```

**Codex**, in `~/.codex/config.toml`:

```toml
[mcp_servers.argus]
url = "http://127.0.0.1:8080/mcp"
bearer_token_env_var = "ARGUS_TOKEN"
http_headers = { "X-Argus-Namespace" = "default" }
```

The [skill](../plugins/argus/skills/argus/SKILL.md) is plain Markdown. Give it to any agent as instructions.

### Without a server

An agent on the same machine can start Argus itself and talk to it over standard input and output. `ARGUS_DATABASE_URL` names the database that your `argus serve` uses, so both see the same facts.

```bash
claude mcp add argus -e ARGUS_DATABASE_URL="$ARGUS_DATABASE_URL" -e ARGUS_NAMESPACE=default -- argus mcp
```

`argus mcp` has no request to put a token on. Whoever can start it with that address can read the whole database anyway, so it may do everything. With `ARGUS_ACCESS=members` it needs `ARGUS_API_TOKEN` as well.

## What it can call

There are 25 tools for the common questions and for [suggestions](review.md#facts-your-agents-suggest). These are the ones an agent reaches for most:

| It wants to | Tools |
| --- | --- |
| Answer a question with sources | `ask_graph`, `search`, `search_facts` |
| Know everything about one thing | `search_entities`, `get_entity`, `entity_timeline`, `neighbours` |
| Go back in time | `facts_as_of`, `fact_history`, `what_changed`, `diff_points` |
| Know what can be asked | `get_ontology`, `describe_term` |
| Check a conclusion | `is_a`, `is_part_of`, `why`, `why_not`, `check_data` |
| Fill a gap or report a mistake | `suggest_fact`, `report_wrong_answer`, `suggestion_status` |

Three more open everything else:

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

## Docs that agents can read

| Address | What it holds |
| --- | --- |
| `/llms.txt` | Every guide with one sentence on each, in the form of [llmstxt.org](https://llmstxt.org) |
| `/docs/llms-full.txt` | Every guide in one text |
| `/docs/time.md?format=md` | One guide as Markdown, with words in place of the diagrams |

They come from the running program, so they fit its version and need no network. A program that sends `Accept: text/markdown` gets Markdown from the usual address of a guide.

## Does it work?

`make bench S=agents` gives 13 everyday jobs to an agent, on sample data and in under a second. It checks that each answer is right and rests on facts that were really read, and counts the calls and the tokens. [The benchmarks](../benchmarks/README.md#an-agent-at-work) explain how, and how to run it with a real model.
