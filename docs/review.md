# Review

People do not approve facts before they appear. Facts are live from the start, and people correct them when they have time.

<picture><source media="(max-width: 1199px)" srcset="diagrams/review-phone.svg">
<img src="diagrams/review.svg" alt="Unreviewed facts are live. A person accepts, corrects or rejects, and from then on agents leave it alone."></picture>

The same four statuses apply to facts, entities and the ontology itself. Each correction also teaches the agents:

- a rejected fact is not added again
- two entities you keep apart are not joined again
- a wording you corrected is read the new way next time. What you teach about "works for" does not touch "doesn't work for" or "no longer works for"

You can see what was learned under **Prompts and guidance**, and take it back. There you can also say things [in your own words](guidance.md) before anything goes wrong.

Only people confirm and teach. A change that [an agent](agents.md#whose-work-it-is) makes is live as well, but it stays unreviewed, locks nothing and teaches nothing.

A relation can turn out to join other kinds of things than it was made for. Such facts are kept and used in answers, but they wait for review. The list of doubts shows only one of them for each relation and pair of kinds, because they all ask the same question. If you widen the relation in the ontology, all of them fit at once.

<!-- site:dispute -->

## What to look at next

A team has minutes, and agents write thousands of facts. The queue puts the facts first where a verdict helps most.

<picture><source media="(max-width: 1199px)" srcset="diagrams/learning-phone.svg">
<img src="diagrams/learning.svg" alt="Score the open facts, show the most useful one, a person decides, learn, and score again."></picture>

Reject three facts with the same wording and the others with that wording move to the top. Every fifth fact is picked at random. Without these spot checks the queue would only ever see suspects, and would come to believe that everything is wrong.

![The review queue. It says why it shows each fact.](img/active/03-queue.png)

What puts a fact near the front:

| Part | Weight | What it asks |
| --- | --- | --- |
| Fix | 70% | How likely is the fact wrong, and how much hangs on it? |
| Learn | 20% | How much would one verdict tell about the facts that are still open? |
| Known trouble | 10% | Is there a conflict, a broken rule, or only one source? |

The first page is picked so that it does not ask the same thing fifteen times. You can change the weights, see [Swapping an algorithm](algorithms.md).

The **Trust** tab of Quality shows how often the service saw a verdict coming, and how many wrong facts it thinks are left.

## Facts your agents suggest

An agent that uses Argus over MCP or the API can find a gap or a mistake. It can say so without changing the graph, and you choose whether to accept it. An agent whose role lets it edit can also [make the change itself](agents.md).

<picture><source media="(max-width: 1199px)" srcset="diagrams/suggestions-phone.svg">
<img src="diagrams/suggestions.svg" alt="An agent suggests a fact. It waits apart from the graph. You accept it and it goes in, or reject it and nothing changes."></picture>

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
- An agent can have the right to suggest (`facts.suggest`) without the right to edit. The [role](people-and-access.md#roles) for that is contributor.
- If the property was merged since, an accepted suggestion goes to the one that stayed. If it was retired, accepting is refused with the reason.
- An accepted fact is locked like any other you confirmed, and shows which agent suggested it.

## Merging classes and properties

Two teams say "subscriber" and "account" and mean the same. **Merge**, a tab of **Ontology**, makes one of them.

<picture><source media="(max-width: 1199px)" srcset="diagrams/merging-phone.svg">
<img src="diagrams/merging.svg" alt="You see two classes side by side. Merge them into one, or keep them apart. Undo puts it all back."></picture>

The screen lists the pairs that are likely the same, with the reason. No model is asked. The signs are a similar name, the same entities in both, the same properties, a definition in nearly the same words, or the same facts. You can also choose any two yourself.

![Two classes side by side, with what the merge would do on the right.](img/workbench/merge.png)

| Before you merge, you see | For example |
| --- | --- |
| What moves | 3 entities move to "account", which then has 17 |
| What comes along | The property "billing email" |
| What both have | "seats" and "seat count". Tick it and the two are merged as well |
| What needs care | Two entities of the same name, or facts that will not fit |

- Pick which one stays, and take the name and the wording from either.
- The old name still finds it, in search and when agents read.
- **Undo** brings the class or property back with its entities and facts. Those you moved elsewhere since stay where you put them. Undoing the change under **History** does the same.
- **They are different** saves a rule, and nobody is asked about the two again. You find it under **Prompts and guidance**.
- **Propose** sends the merge to the others first. If some of its changes can no longer be made when it is applied, the rest is, and the answer and the message to the author say what was refused and why.
- A link and a plain value cannot be merged, and neither can a property and its opposite.

Agents do the same with `list_ontology_duplicates`, `preview_ontology_merge`, `edit_ontology` and `revert_change_set`, see [For agents](agents.md). Saying that two are different, and undoing what a person did, is left to people.

One namespace has one ontology. The ontologies of two namespaces cannot be merged into one.

## Alerts

Watch an entity, a class or a property, and Argus tells you when it changes.

<picture><source media="(max-width: 1199px)" srcset="diagrams/alerts-phone.svg">
<img src="diagrams/alerts.svg" alt="A change is sorted by kind, then sent to those who watch, confirmed or own it."></picture>

| Kind | You hear that |
| --- | --- |
| Contradiction | A newer source denies or replaces a fact, or two sources disagree and a person has to choose |
| Ending | A fact ends soon, 14 days ahead unless you set another notice, or it has just ended |
| Change | A value changed, a fact was added, withdrawn, corrected or brought back, or the entity was renamed, moved to another kind or merged |

You get an alert about what you watch. You also hear when a fact ends or is contradicted that you confirmed, that is assigned to you, or whose kind you own. Each of these three can be switched off. A watch on a kind covers everything of that kind. If a fact that ended still holds, say so on the alert, and the agents leave it alone from then on.

Each alert shows the old and the new value, the quote behind it, and why you got it. From there you can decide a contradiction, keep a fact that was about to end, or snooze. A watch follows its entity when that is merged into another. Merging entities is no change to the facts that name them.

Alerts are personal. Someone who signed in reads and changes only their own alerts, watches, preferences and notifications. Naming another member is refused (403, or permission denied over RPC), in whatever case the name is written.

| How Argus runs | Whose alerts a caller reaches |
| --- | --- |
| As it comes, with a password or a personal token | Their own |
| With `sign_in.open` | Whoever the request names. Nobody signs in, so people choose who they are |
| With the `ARGUS_API_TOKEN` | Whoever the request names. The token is for programs you trust to act for the team |

The panel of a watched item still shows who else watches it. An agent reaches alerts by the same rules, as a [member of the workspace](agents.md).

## Working as a team

The workbench has roles, a shared queue and discussions. Every kind, link, entity and fact can be talked about, and `@` brings in a colleague.

- **Hand over.** Assign an item to someone, and it closes by itself when it is reviewed. An owner looks after a whole kind.
- **Two people at once.** If someone else changed the same item after you opened it, your edit is stopped with who, when and what. You can take theirs or save yours on top. Both stay in the history.
- **Proposals.** A change to the ontology can be proposed first. The page shows what it would do and how many facts it touches. Votes are advice, and somebody who may edit the ontology decides.
- **Conflicts.** Values that cannot all be true, a statement that is both made and denied, and entities or kinds that look like the same thing are listed in one place, each with the ways to settle it. What the agents could not settle themselves is at the top.
