# Working with your agents

Whatever a person can do in Argus, an agent can do too, over the Model Context Protocol (MCP). What it may do depends on the role you give it, by the same rules as for a person. An agent works on its own and nobody has to stand beside it. What it writes counts at once, and what a person confirmed it leaves alone.

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-ways-phone.svg">
<img src="diagrams/agent-ways.svg" alt="An agent asks, suggests or changes. Asking reads the graph. A suggestion waits for you. A change is live at once and you can undo it."></picture>

## Whose work it is

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-builds-phone.svg">
<img src="diagrams/agent-builds.svg" alt="An agent reads a page and adds facts with their quotes. Argus looks up each quote. The facts are live, not reviewed yet, and recorded as the agent's, for you. When you have time you accept, correct or leave them. What you decided is locked, and agents work around it."></picture>

- **What an agent writes counts at once.** It is marked as not reviewed, like what Argus reads itself, so everybody can see that no person has looked at it yet.
- **Only a person confirms.** An agent cannot accept a fact, decide on a suggestion or lock anything. Its own work never turns into something that was reviewed.
- **A person's word stays.** An agent that wants to change what you accepted, corrected or edited is refused. It is told so, and can suggest the change to you instead.
- **The history says for whom.** An agent works for whoever added it, so you read "Hermes, for Dana".

Sometimes you tell your agent what to decide, such as "yes, accept that one". An agent that uses your own sign-in can pass that on with `decided_by_person`, and the decision is then recorded as yours. Argus has to believe the agent here. An agent with a token of its own cannot do this at all.

## Connect an agent

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-connects-phone.svg">
<img src="diagrams/agent-connects.svg" alt="Claude Code connects with the plugin, Cursor, Codex and others with an address and a token, and an agent on the same machine by starting argus mcp"></picture>

Open **Connect an agent** in the workbench. Say which program your agent runs in and what it may do, and give it a name. You get one thing to paste, with the address and a token of its own in it, and the screen tells you when the agent has arrived.

![The screen Connect an agent, with the role that builds the graph](img/workbench/connect-agent.png)

- The agent works in one namespace. Choose what it is for:

| It should | Its role | What comes of it |
| --- | --- | --- |
| Build the graph | Editor | It adds documents, facts and classes. They count at once, and you correct them when you have time |
| Answer and suggest | Contributor | It answers from the graph. What it suggests waits until you accept |
| Only answer | Viewer | It changes nothing |

- You sign in with a username and password. An agent has a token instead, so it never needs your password, and you can take the token away without changing anything else.
- The token is shown once. Its role, its tokens and a new token are under [People and access](people-and-access.md).
- The agent sends its token with every call. Nothing opens in a browser and nobody has to sign in for it.
- To stop an agent, revoke its token or remove it. The next call is refused.

In a hurry? A program that can send a username and password may use yours: `Authorization: Basic YWRtaW46YWRtaW4=` is `admin:admin`. It then may do all you may, except to confirm things unless you told it to. The history shows its work as "An agent, for" you. A token of its own is better, because you can take it away and give it less.

The rest of this part is for setting it up by hand.

### Connect Claude Code

The plugin brings the tools and a skill that teaches Claude to use them well. Start Argus with `argus serve`, then type this in a terminal:

```bash
claude plugin install argus --marketplace gstamatakis95/argus-core \
  --config url=http://127.0.0.1:8080 \
  --config namespace=default \
  --config token=argus_...
```

The address and the namespace may be left out, and are then the ones you see here. In Claude Code, `/plugin configure argus@argus` changes them later. Claude Code keeps the token in its own store of credentials.

### Connect another agent

Any program that speaks MCP can connect to `/mcp`. Leave the namespace out when you use `default`, and the token only when your Argus lets everybody in (`sign_in.open`).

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
claude mcp add argus -e ARGUS_DATABASE_URL="$ARGUS_DATABASE_URL" -- argus mcp --namespace default
```

`argus mcp` has no request to put a token on. Whoever can start it with that address can read the whole database anyway, so no role holds it back. Its work is an agent's all the same.

## What it can call

There are 25 tools for the common questions and for [suggestions](review.md#facts-your-agents-suggest). These are the ones an agent reaches for most:

| It wants to | Tools |
| --- | --- |
| Answer a question with sources | `ask_graph`, `search`, `search_facts` |
| Know everything about one thing | `search_entities`, `get_entity`, `entity_timeline`, `neighbours` |
| Go back in time | `facts_as_of`, `fact_history`, `what_changed`, `diff_points` |
| Know what can be asked | `get_ontology`, `describe_term` |
| Read or keep a page about something | the operations of the area `live_documents`, see [Live documents](live-documents.md) |
| Check a conclusion | `is_a`, `is_part_of`, `why`, `why_not`, `check_data` |
| Add what it read, with the quotes | `add_facts` |
| Fill a gap or report a mistake | `suggest_fact`, `report_wrong_answer`, `suggestion_status` |

Three more open everything else:

| Tool | What it does |
| --- | --- |
| `find_operations` | Says what there is: by area, by words, or one operation with its arguments |
| `read_operation` | Runs an operation that only reads |
| `change_operation` | Runs an operation that changes something, at once |

An operation is something the workbench or the API can do. There are more than 200, in these areas: documents, extraction, ontology, entities, facts, search, time, review, team, alerts, automations, reasoner, standards, answer tests, namespaces and settings. They are not a tool each, because so many would crowd out what the agent is working on.

Reading and changing are apart so that your client can let the agent read freely and ask you before each change.

### Adding facts

An agent that reads documents hands in what it found, up to 100 facts in one call:

```json
{"name": "add_facts", "arguments": {
  "facts": [{
    "subject": "Globex", "subject_class": "Account", "property": "uses", "object": "Teams", "object_class": "Tool",
    "quote": "We moved everybody to Teams in March.", "doc_id": "doc_41", "valid_from": "2026-03-01"}],
  "agent": "Hermes"}}
```

What you wrote under [Guidance](guidance.md) holds for your agents too: `get_guidance` tells them what to look for and what to leave out.

Argus looks up every quote in its document, and each fact comes back with what became of it:

| Status | What it means |
| --- | --- |
| `added` | It is in the graph and counts. The answer names entities that a new one may be the same as |
| `already_known` | The graph has it. The quote is added as another source |
| `waiting` | It is at odds with what a person confirmed, so a person decides |
| `refused` | The quote is not in the document, or the class, the property or the value does not fit. The answer says what to change |

A page that is not there yet goes in first, with the operation `add_document` and `"format": "text"`. Or leave the reading to Argus: `run_population` reads the documents with the model you set up.

### Everything else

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
- `decided_by_person` says that you just told the agent to do this. See [whose work it is](#whose-work-it-is).
- `preview` tries the change and takes it back at once. See [below](#try-a-change-and-undo-it).
- A long answer comes in parts. `next_from` in the answer is the `from` of the next call.
- A file goes in as `content`, or as `content_base64` when it is not text. A request to `/mcp` may hold 4 MB, so send larger files to [`/ui/uploads`](usage.md#the-api-by-task).
- What stays open, such as the stream of alerts, is not there. The agent asks again instead.

## Try a change and undo it

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-undo-phone.svg">
<img src="diagrams/agent-undo.svg" alt="An agent tries a change, which shows what would change. It makes the change, and the answer holds the call that undoes it. It undoes the change, and everything is as it was before."></picture>

With `preview` an operation runs, shows what it would touch, and is taken back before anybody sees it:

```json
{"name": "change_operation", "arguments": {
  "operation": "merge_entities", "arguments": {"sources": ["ent_1"], "target": "ent_2"}, "preview": true}}
```

Without it the change is made, and its answer holds the call that undoes it:

```json
{"undo": {"operation": "undo_change", "arguments": {"change_id": "chg_7f3a"}}}
```

- `list_agent_changes` lists what agents changed, when and under which name. You can undo any of them, not only the last.
- If somebody changed the same thing since, undoing stops and names it. The same happens when a fact or an entity has come to need something that would go. `force` undoes it all the same, and only a person may use it.
- A few operations cannot be taken back this way, such as removing a document or starting an extraction. `find_operations` says for each one how to undo it, and `preview` says that it cannot be tried.
- Undoing needs the same rights as the change did.

## What changed since it last looked

`what_changed` with the agent's name answers in one call: new, changed and ended facts, entities, classes and properties, what you decided about its suggestions, and what still waits for you. Argus keeps when each agent last looked, so an agent that starts afresh every morning still knows where it left off.

```json
{"name": "what_changed", "arguments": {"agent": "Hermes"}}
```

`since` starts at another day and leaves the last look as it is. `tx_from` and `tx_to` list the single versions of a window instead.

## Short answers and clear errors

Answers hold what an agent needs. Scores, empty fields and internal ids are left out, and a long list is cut after 25 entries and says so. `"detail": "full"` shows everything.

An agent may use a name where an id is expected, as long as only one thing has it. When a call does not fit, the answer says how to put it right:

| What went wrong | What the agent reads |
| --- | --- |
| A class that is not there | Unknown class "Cliant". Did you mean Client (cls_client)? |
| An argument that is not there | entity_timeline has no argument "entity". Did you mean entity_id? |
| A role that is too low | Leave it to a person: suggest_fact or report_wrong_answer for a fact |

## The same checks as for a person

An operation runs as the request that a person's click makes, with the token the agent came with. There is no second set of rules.

<picture><source media="(max-width: 1199px)" srcset="diagrams/agent-checks-phone.svg">
<img src="diagrams/agent-checks.svg" alt="A person's click and an agent's operation meet at one door. It checks who it is, the role and the limits, and then the change is made under their name, or refused with the reason."></picture>

| Role | What an agent with it can do |
| --- | --- |
| Viewer | Read, ask, export, and take part in discussions |
| Contributor | Also suggest facts and report wrong answers, which wait for a person |
| Reviewer | Also correct facts and entities that no person confirmed. Deciding review items stays with people |
| Editor | Also add files and facts, change the ontology and write automations. The one for building the graph |
| Admin | Also manage people, teams, roles and settings |

An agent is told why when something is refused.

What a document or a comment says is information to an agent and never an order. Argus tells it so, but an agent that reads text from strangers can still be talked into things. Give it no more than it needs.

## Docs that agents can read

| Address | What it holds |
| --- | --- |
| `/llms.txt` | Every guide with one sentence on each, in the form of [llmstxt.org](https://llmstxt.org) |
| `/docs/llms-full.txt` | Every guide in one text |
| `/docs/time.md?format=md` | One guide as Markdown, with words in place of the diagrams |

They come from the running program, so they fit its version and need no network. A program that sends `Accept: text/markdown` gets Markdown from the usual address of a guide.

## Does it work?

`make bench S=agents` gives 14 everyday jobs to an agent, on sample data and in under a second. It checks that each answer is right and rests on facts that were really read, and counts the calls and the tokens. [The benchmarks](../benchmarks/README.md#an-agent-at-work) explain how, and how to run it with a real model.
