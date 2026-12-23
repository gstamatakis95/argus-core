# Review

People do not approve facts before they appear. Facts are live from the start, and people correct them when they have time.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/review-phone.svg">
  <img src="diagrams/review.svg" alt="Unreviewed facts are live. A person accepts, corrects or rejects, and from then on agents leave it alone.">
</picture>

The same four statuses apply to facts, entities and the ontology itself. Each correction also teaches the agents:

- a rejected fact is not added again
- two entities you keep apart are not joined again
- a wording you corrected is read the new way next time. What you teach about "works for" does not touch "doesn't work for" or "no longer works for"

You can see what was learned under **Guidance**, and take it back.

## What to look at next

A team has minutes, and agents write thousands of facts. The queue puts the facts first where a verdict helps most.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/learning-phone.svg">
  <img src="diagrams/learning.svg" alt="Score the open facts, show the most useful one, a person decides, learn, and score again.">
</picture>

Reject three facts with the same wording and the others with that wording move to the top. Every fifth fact is picked at random. Without these spot checks the queue would only ever see suspects, and would come to believe that everything is wrong.

![The review queue. It says why it shows each fact.](img/active/03-queue.png)

The **Learning** screen shows how often the service saw a verdict coming, and how many wrong facts it thinks are left.

## Facts your agents suggest

An agent that uses Argus over MCP or the API can find a gap or a mistake. It can say so, but it cannot change the graph. You choose whether to accept it.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/suggestions-phone.svg">
  <img src="diagrams/suggestions.svg" alt="An agent suggests a fact. It waits apart from the graph. You accept it and it goes in, or reject it and nothing changes.">
</picture>

| The agent calls | To say | If you accept |
| --- | --- | --- |
| `suggest_fact` | A fact is missing | The fact is added |
| `report_wrong_answer` with the right value | A fact is wrong | The value is replaced |
| `report_wrong_answer` with an end day | A fact stopped being true | The fact ends on that day |
| `report_wrong_answer` with only a fact | A fact was never true | The fact is removed |
| `report_wrong_answer` with a question and an answer | An answer was wrong, and no single fact is to blame | The report is closed |
| `suggestion_status` | What did you decide? | |

You find them under **Review**, **Suggested by agents**. Each one says who suggests it, why, and which value it would replace. A quote is checked against its source. If the words are not there, the agent is told and nothing is kept. If the source cannot be read here, the quote is shown as not checked.

![Suggestions waiting on the Review screen, with Accept and Reject.](img/active/04-suggestions.png)

- The same suggestion is kept once, however often it is sent.
- A rejected one stays rejected. The agent reads your note, and you can still accept it later.
- A host can give an agent the right to suggest (`facts.suggest`) without the right to edit.
- An accepted fact is locked like any other you confirmed, and shows which agent suggested it.

## Alerts

Watch an entity, a class or a property, and Argus tells you when it changes.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/alerts-phone.svg">
  <img src="diagrams/alerts.svg" alt="A change is sorted by kind, then sent to those who watch, confirmed or own it.">
</picture>

Each alert shows the old and the new value, the quote behind it, and why you got it. From there you can decide a contradiction, keep a fact that was about to end, or snooze. A watch follows its entity when that is merged into another. Merging entities is no change to the facts that name them.

Alerts are personal. Someone who signed in reads and changes only their own alerts, watches, preferences and notifications. Naming another member is refused (403, or permission denied over RPC), in whatever case the name is written.

| How Argus runs | Whose alerts a caller reaches |
| --- | --- |
| On one machine, `ARGUS_ACCESS=open` | Whoever the request names. Nobody signs in, so people choose who they are |
| `ARGUS_ACCESS=members`, with a personal token | Their own |
| With the `ARGUS_API_TOKEN` | Whoever the request names. The token is for programs you trust to act for the team |
| Inside a host with an `access.Authenticator` | A person: the member whose name is their `Subject`. A caller of the kind `access.Service`: whoever the request names |

The panel of a watched item still shows who else watches it. The agent tools do not reach alerts.

## Working as a team

The workbench has roles, a shared queue, discussions, assignment, and proposals for changes to the ontology. If two people edit the same thing, the second is told before anything is lost.

## Read more

In the archive: [team features](archive/08-team-curation.md), [how the queue learns](archive/21-active-learning.md), [alerts](archive/17-change-alerts.md)
