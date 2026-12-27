# Automations

A rule says what argus should do when something changes in the graph. When a service gets a new owner, tell the team. When a source disagrees with a fact, let an agent find out who is right.

<picture><source media="(max-width: 1199px)" srcset="diagrams/rules-path-phone.svg">
<img src="diagrams/rules-path.svg" alt="A change is saved, the rules that fit are found while it is saved, the rule runs and checks that the change is still true, and then it acts."></picture>

## Make a rule

1. Open **Automations** and choose **New rule**. Start from an example or from an empty rule.
2. Say **when**: the kind of change, the class and the property.
3. Say **what follows**: actions and waits, in order.
4. Press **Try on past changes**. You see which changes would have started the rule and what each step would have sent. Nothing is sent.
5. Save, then **Publish**. The rule starts with the next change that fits. If you like, it also starts once for what the graph holds already.

![A rule in the form. When an account gets a plan, or a person corrects it, call the web hook. On the right, the trial on past changes.](img/automations/form.png)

## What can start a rule

| Kind of change | It means | Example |
| --- | --- | --- |
| `argus.fact.added` | There was no value before | Billing gets its first owner |
| `argus.fact.replaced` | A newer value takes over | George, then Maria |
| `argus.fact.ended` | True until now, and nothing follows | George left the team |
| `argus.fact.disputed` | A source says something else than a value that people confirmed, or than another source on the same day | The wiki says George, a call says Maria |
| `argus.fact.corrected` | A person repairs a mistake | It was Maria all along |
| `argus.fact.withdrawn` | It was never true, or its source is gone | The page was deleted |
| `argus.entity.added` | A new thing in the graph | A new service |

A change that lies in the future starts the rule on that day. Plans, wishes and denials in a source are not facts, so they start nothing.

## The file behind the form

What is kept is a file in a public format, the [Open Workflow specification](https://open-workflow-specification.org) (version 1.1.0). You can edit it on the same screen, keep it in Git, or send it over the API.

<picture><source media="(max-width: 1199px)" srcset="diagrams/rules-file-phone.svg">
<img src="diagrams/rules-file.svg" alt="The parts of a rule file: when, wait, act and choose, with what each one means."></picture>

```yaml
document:
  dsl: '1.1.0'
  namespace: default
  name: ownership-change
  version: '1.0.0'
  title: Tell the team when a service gets a new owner
schedule:
  on:
    one:
      with:
        type: argus.fact.replaced
        class: Service
        property: ownedBy
input: { from: '${ .[0] }' }
do:
  - pause:
      wait: PT5M
  - tell:
      call: slack-post:1.0.0@default
      with:
        channel: '#ops'
        text: ${ "\(.subject.name) moved from \(.before.value.name) to \(.after.value.name)" }
```

- `input` is always this line. The specification gives a rule a list of changes, and this takes the first.
- Expressions stand in `${ }` and are written in [jq](https://jqlang.org). They see `subject`, `property`, `before`, `after` and `at`.
- Classes and properties go by a name made from their label: "owned by" becomes `ownedBy`. The name stays when somebody changes the label.
- `type`, `class` and `property` can be patterns, such as `argus.fact.(added|replaced)`.

Argus runs a part of the specification itself: `call`, `wait`, `set`, `switch`, `do` and `try`. It refuses the rest when you save, with the line and what to do instead. So a rule never does less than it says. Names, arguments and expressions are checked too, against your ontology and your connections. The four examples are in [internal/rules/examples](../internal/rules/examples).

## What a rule can do

| Action | What it does | Sent again after a lost connection |
| --- | --- | --- |
| `log` | Writes a line to the log of the server | yes |
| `webhook` | Sends a [CloudEvent](https://cloudevents.io) to a connected address | yes, with the same id |
| `slack-post` | Posts plain text to a Slack channel as your app. Nothing in the text can call people | no, it asks you |
| `ask-model` | One question to a model, with the data you give it | yes |
| `investigate` | An agent searches the graph and the documents, and reports. It may leave suggestions for a person | yes |
| `graph-facts`, `graph-incoming` | Read more from the graph for the next step | yes |
| Tools of an MCP server | Whatever you connected and ticked | only if you said so |

`ask-model` and `investigate` give back `summary`, `answer` and `unsure`. They need a [model](llm-gateway.md) and cost money, at most `automations.budget_usd` per run, half a dollar unless you [change it](configuration.md#the-file).

An administrator connects Slack, web hooks and MCP servers under **Connections**. Keys are stored encrypted with `ARGUS_SECRETS_KEY` and are never shown again. Of a web hook people see the host only, since the rest of the address can be a key. Addresses inside your own network are refused unless `ARGUS_RULES_PRIVATE_HOSTS` allows them.

## Follow what happened

Every run shows its change, its steps, what was sent and what came back.

<picture><source media="(max-width: 1199px)" srcset="diagrams/rules-states-phone.svg">
<img src="diagrams/rules-states.svg" alt="A run waits, and then it is done, not needed, failed, or needs you."></picture>

- **Why did it start, or not?** Open a thing and follow **Which rules started for this**. For each change you see the live rules that fit, and the reason for those that did not.
  ![Changes of one account. Next to each stands which rules fit, and why the others did not.](img/automations/why.png)
- **Pause** a rule and its runs are held, also those that begin while it is paused. When you publish it again you choose: they go on where the change is still true, or they end.
- **Argus itself was in trouble**, for example without its database for many hours. A run is tried 25 times and then fails with the reason, so it never waits for ever. Press **Try again** and it goes on from where it was.
- **Two people at once.** When somebody else changed the rule after you opened it, your save is refused and nothing is lost.
- **History** keeps every version and who published it. You can bring an old one back.
- A rule that starts more than 500 times in an hour pauses itself, and its runs are held. So does a rule that no longer fits, for example because a class is gone.
- A step can hand on about 1 MB. An expression that would go through more than it can handle fails the run with that message.
- A wait can last 100 years at most.
- Runs are kept for 90 days. Until then they also show what a source said that was deleted since.

## Is anything missed?

No. The match is written in the same transaction as the change, so there is never one without the other.

<picture><source media="(max-width: 1199px)" srcset="diagrams/rules-safe-phone.svg">
<img src="diagrams/rules-safe.svg" alt="The fact and the match are saved together. Then a run and its job are made, then each step is written down. Whatever dies in between, the next start goes on from there."></picture>

Nothing polls the graph, and the database sends no signals. The code that saves a change looks the rules up in memory, which takes less than a tenth of a millisecond with 1,000 rules. Right after the save the matches go to the job queue, and nobody waits for that. When the queue does not answer, it tries again until it does.

One thing cannot be known: whether a message arrived when the connection broke. If a repeat does no harm, argus repeats it. If it could, the run asks you.

## Over the API

| To | Call |
| --- | --- |
| List the rules | `GET /ui/automations` |
| Check a text | `POST /ui/automations/check` |
| Try it on past changes | `POST /ui/automations/try` |
| Create, change, delete | `POST /ui/automations/rules`, `PUT` and `DELETE /ui/automations/rules/{id}` |
| Publish, pause | `POST /ui/automations/rules/{id}/publish`, `.../pause` |
| See runs, answer one | `GET /ui/automations/runs`, `POST /ui/automations/runs/{id}/answer` |

The same is there over gRPC and Connect in `argus.rules.v1`. Looking needs the right `ontology.read`, changing a rule needs `rules.manage`, and connecting a place needs `settings.manage`.

## Change it

<picture><source media="(max-width: 1199px)" srcset="diagrams/rules-borders-phone.svg">
<img src="diagrams/rules-borders.svg" alt="The rules service reads the graph through the interface Graph and acts through the interface Action."></picture>

| Package | What it does |
| --- | --- |
| `internal/kit/flow`, `internal/kit/jq` | Read, check, match and run a rule. They know no database and no network |
| `internal/rules` | Keeps rules, runs and connections. `Graph` in `ports.go` is all it sees of the graph |
| `internal/rules/action`, `internal/rules/builtin` | The interface of an action, and the built-in ones |
| `internal/knowledge/matching.go` | Finds the rules for a change inside the save |
| `ports/secrets` | Where keys are kept. A host can bring its own store |

`internal/rules/rulestest` has a graph in memory and the contract that every `Graph` has to pass.

### Add an action

An action is one `action.Action`: a name with a version, the types of its input and output, whether it may be repeated, and a function. Write it in `internal/rules/builtin` and add it to `ruleActions` in `internal/core/rules.go`. The check, the form and the trial pick it up from there.
