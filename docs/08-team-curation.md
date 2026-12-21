# Curating as a team: product spec and what was built

The [workbench](06-workbench.md) lets one person browse and correct what the agents extracted. This document asks the next question: what does a **team** need to view and curate its ontology together? It is written as a short product spec (who, what they are trying to get done, which features and in what order), followed by how each feature works as built.

One rule shapes everything here and is not up for trade: **review never blocks**. Agent output is usable the moment it lands. Everything below helps people correct it incrementally, find where their minute is best spent, and not step on each other.

```bash
pip install -e core
ontosvc demo            # sample data plus a five-person team with work in flight, at http://127.0.0.1:8000
```

![The review queue ordered by score](img/team/02-review-next.png)

## 1. The problem

A single reviewer with a list of facts does not need much. A team does, because five new problems appear the moment a second person joins:

[![Diagram: 1. The problem](diagrams/08-team-curation/01-1-problem.svg)](diagrams/08-team-curation/01-1-problem.d2)

| Problem | Without help | Feature that answers it |
| --- | --- | --- |
| Who looks at what | Duplicate effort, orphaned classes | Ownership, assignment, inbox, a queue scoped to "mine" |
| Where do we disagree | Decisions made in chat, no record next to the data | Discussion threads with mentions on every item |
| Who may change the schema | Surprise renames, or a schema nobody dares touch | Roles, proposals with a preview, votes and a decision |
| Did someone change this under me | Silent overwrite | Stale-edit check, presence, live refresh |
| Are we getting anywhere | Nobody knows what is trustworthy | Quality dashboard, version comparison, activity feed |

## 2. Who uses it

Four personas, named after the role they hold in the product.

| Persona | Who they are | What they care about | Role |
| --- | --- | --- | --- |
| **Lena, the consumer** | Analyst or product manager who uses the ontology in reports and queries. Reads far more than she writes. | Can I trust this number? What does this term mean? Who do I ask? | Viewer |
| **Tomás, the curator** | Support lead who knows the customers. Spends 30 minutes a day correcting facts and merging duplicates. | What should I look at first? What is mine? Did my fix stick? | Curator |
| **Maria, the steward** | Owns the meaning of the model. Decides what a class is and whether two are the same. | Is the schema coherent? Who wants to change it and why? What did the agents add overnight? | Steward |
| **George, the admin** | Runs the deployment. | Who has access, with which role? Is review keeping up? Can I get the data out? | Admin |

[![Diagram: 2. Who uses it](diagrams/08-team-curation/02-2-who-uses.svg)](diagrams/08-team-curation/02-2-who-uses.d2)

## 3. Jobs to be done

| # | When | I want to | So that | Persona |
| --- | --- | --- | --- | --- |
| J1 | I open the workbench in the morning | see what is waiting for me, and only me | I start working in ten seconds | Tomás, Maria |
| J2 | I have twenty minutes | be handed the items where my look removes the most doubt | review effort goes where it matters | Tomás |
| J3 | a fact looks wrong but I am not sure | ask the person who knows, on the fact itself | the answer stays with the data | Tomás, Lena |
| J4 | I own a class | hear when someone changes it or asks about it | I stay accountable without watching a log | Maria |
| J5 | I think the schema should change | show exactly what would change and why, and let others weigh in | a rename is a decision, not a surprise | Lena, Maria |
| J6 | two sources disagree, or two entities look the same | see every such case in one list and settle each in one click | contradictions do not sit in the data | Tomás |
| J7 | I save a correction | be told if someone else changed it since I opened it | nobody's work is overwritten silently | everyone |
| J8 | I report on the knowledge base | know how much has been checked and how often the agents were right | I can say how far to trust the unchecked rest | Lena, George |
| J9 | I come back after a week | see what changed between then and now | I do not re-read the whole ontology | Maria, Lena |
| J10 | I need a term explained | read a plain definition, and fix it if it is unclear | the team shares one vocabulary | Lena, Maria |
| J11 | I use the same filter every day | keep it under a name and share it | a view is one click, for everyone | Tomás |
| J12 | I need the data elsewhere | export exactly what the screen shows | I do not write a script for a spreadsheet | Lena, George |
| J13 | I set up the deployment | decide who may do what | mistakes are contained | George |

## 4. Features and priorities

Priority is by how many jobs a feature unblocks and whether other features depend on it. Everything in the table is built and in this release; the priority says what a team should adopt first and what we would protect first if something had to give.

| Pri | Feature | Jobs | Depends on |
| --- | --- | --- | --- |
| **P0** | People and roles, with every change signed by the acting person | J13, all | |
| **P0** | Review queue ordered by uncertainty, impact and risk; "mine" scope | J1, J2 | Ownership |
| **P0** | Discussion threads with @mentions on classes, properties, entities, facts, proposals | J3, J4 | People |
| **P0** | Ownership of classes and assignment of any item, singly or in bulk | J1, J4 | People |
| **P0** | Inbox and notifications | J1, J4 | Discussion, assignment |
| **P1** | Conflicts: contradicting facts, look-alike entities, overlapping classes | J6 | |
| **P1** | Stale-edit check, presence, live refresh | J7 | People |
| **P1** | Schema change proposals: preview, impact, votes, decision | J5 | Roles, discussion |
| **P1** | Quality dashboard: coverage, measured precision by confidence, throughput, gaps | J8 | |
| **P2** | Compare any two ontology versions, with impact and authors | J9 | |
| **P2** | Glossary with in-place definition editing | J10 | |
| **P2** | Saved views, personal or shared | J11 | |
| **P2** | Export of entities, facts and glossary with the screen's filters | J12 | |
| **P2** | Team page: who owns what, activity feed across corrections and talk | J8, J13 | |

[![Diagram: 4. Features and priorities](diagrams/08-team-curation/03-4-features-priorities.svg)](diagrams/08-team-curation/03-4-features-priorities.d2)

Considered and left out, with the reason:

| Idea | Why not now |
| --- | --- |
| Approval required before agent output is usable | Contradicts the non-blocking rule. Proposals gate only the changes people choose to put up for discussion. |
| Single sign-on | Needs a customer's identity provider. Personal tokens cover the need to know who did what; SSO maps onto the same members table later. |
| Email or chat notifications | Needs outbound infrastructure. The inbox is the source of truth; a webhook can fan it out. |
| Real-time co-editing of one field | Edits are small and short-lived. The stale-edit check covers the real risk at a fraction of the complexity. |
| Per-class permissions | Ownership gives accountability without an access matrix to maintain. Revisit when a team asks to wall off a class. |

## 5. Where everything is

[![Diagram: 5. Where everything is](diagrams/08-team-curation/04-5-where-everything.svg)](diagrams/08-team-curation/04-5-where-everything.d2)

New screens are Inbox, Proposals, Discussions, Quality, Glossary and Team. Review gained two tabs (what to review next, conflicts) and History one (compare). Every existing list and page gained the speech-bubble mark that opens discussion and assignment for that item.

## 6. How each feature works

### 6.1 People and roles

![The team page](img/team/17-team.png)

The first person added becomes the admin. After that an admin adds people and sets roles. There are two access modes:

| Mode | Set by | Who you are | Roles |
| --- | --- | --- | --- |
| **open** (default) | nothing | You pick yourself from the team at the bottom left | Enforced by the service for whoever you say you are. This stops honest mistakes, not a determined colleague. Callers that name nobody (scripts, the agents) are not restricted. |
| **members** | `ONTOSVC_ACCESS=members` | Your personal access token, issued by an admin and shown once | Enforced for every request. A request without a valid token is refused. The deployment token `ONTOSVC_API_TOKEN` still works as the service account. |

In both modes the service writes the acting member's name on every change, whatever name the request body carries. In members mode that makes the audit log trustworthy: a person cannot sign a change as someone else.

[![Diagram: 6.1 People and roles](diagrams/08-team-curation/05-6-1-people-roles.svg)](diagrams/08-team-curation/05-6-1-people-roles.d2)

A refused write says what to do instead:

![A viewer is told to propose instead](img/team/07-role-refused.png)

### 6.2 The review queue: what to look at next

The first tab of Review lists everything nobody has reviewed (facts, entities, classes, properties), ordered by a score from 0 to 100:

```
score = 100 × (0.45 × uncertainty + 0.25 × impact + 0.30 × risk)
```

| Part | Meaning | Fact | Entity | Class or property |
| --- | --- | --- | --- | --- |
| Uncertainty | One minus how sure the agents were | 1 − confidence | 1 − mean confidence of its facts | 1 − confidence of the proposal |
| Impact | How much hangs on it, log scale, 0 to 1 | Facts about its subject | Facts about it | Entities or facts that use it |
| Risk | Known trouble, added up, capped at 1 | Conflicts with another fact 0.7; does not fit the ontology 0.5; held back 0.3; picked for a spot check 0.2; one source only 0.15 | Likely duplicate 0.7; seen under two classes 0.5 | No definition 0.3; nothing uses it 0.3 |

Each card shows the score, the bar of its three parts, and the reasons in words, so the order is never a mystery. "Mine" narrows the queue to what is assigned to you or sits in a class you own.

[![Diagram: 6.2 The review queue: what to look at next](diagrams/08-team-curation/06-6-2-review-queue-look.svg)](diagrams/08-team-curation/06-6-2-review-queue-look.d2)

The existing queue of the agents' own doubts is still there as the second tab.

### 6.3 Discussion, assignment, ownership

Every class, property, entity, fact and proposal can carry discussion threads. Typing `@` offers the team; a mentioned person is notified. A thread is open until someone resolves it, and a reply reopens it.

![Discussion on a fact, with a mention being typed](img/team/03-discussion-mention.png)

Ownership is for classes: the owner is accountable for the class, its subclasses and its properties unless those have their own owner. Assignment is for single items and is temporary: it closes itself when the item is reviewed.

![Assigning a selection](img/team/05-bulk-assign.png)

[![Diagram: 6.3 Discussion, assignment, ownership](diagrams/08-team-curation/07-6-3-discussion-assignment-ownership.svg)](diagrams/08-team-curation/07-6-3-discussion-assignment-ownership.d2)

### 6.4 Inbox and notifications

![The inbox](img/team/01-inbox.png)

| You are notified when | Who is told |
| --- | --- |
| Someone mentions you | You |
| Something is assigned to you | You |
| Someone replies in a thread you are in | Everyone in the thread |
| Someone comments on what you own or are assigned | Owner, assignee |
| Someone else changes a class or property you own, or an item assigned to you | Owner, assignee |
| A proposal is opened | Stewards, and owners of what it touches |
| Your proposal gets a vote, is applied or declined | Author |
| You are made owner of a class, or your role changes | You |

The bell in the top bar shows the unread count. The inbox also lists your assignments, the classes you own with their unreviewed counts, the proposals waiting for a decision, and the open discussions you are in.

### 6.5 Conflicts

![Conflicts](img/team/04-conflicts.png)

| Kind | Detected as | Settle by |
| --- | --- | --- |
| Values that cannot all be true | Two current values for a property that holds one | Keep one; the others are rejected and the agents learn from it |
| Stated and denied | The same statement both asserted and negated | Keep one |
| Entities that may be the same | Names or aliases alike (0.80 within one class line, 0.93 across); names that differ in a number are never paired | Merge, or mark as different so the agents keep them apart |
| Overlapping classes or properties | Shared name or alias, or labels 0.84 alike | Merge, or open a proposal |
| Agent change against a person's lock | Open lock-conflict items | Decide in the agents' doubts |

A fact that is part of a conflict also rises in the review queue.

### 6.6 Two people at once

![A stale edit is caught](img/team/11-stale-edit.png)

- **Stale-edit check.** Every write carries the time the page last loaded its data. If someone else changed the same item after that, the write is refused with who, when and what. The person can look at the latest or save theirs on top; both stay in the history.
- **Presence.** The top bar shows who else is in the workbench now; clicking an avatar goes to what they are looking at.
- **Live refresh.** A heartbeat every eight seconds picks up other people's changes and reloads the open view, unless you are typing.

### 6.7 Proposals

![Composing a proposal](img/team/08-propose.png)

A proposal is one or more schema changes with a title and a reason. Changes are added from a form or drafted from plain words. Before submitting, and at any time after, the page shows what the proposal would do to the ontology as it stands now, how many entities and facts it touches, and whether it meets a locked element.

![A proposal with its preview, votes and discussion](img/team/09-proposal.png)

[![Diagram: 6.7 Proposals](diagrams/08-team-curation/08-6-7-proposals.svg)](diagrams/08-team-curation/08-6-7-proposals.d2)

Votes are advisory. The decision is a steward's, and it is recorded with their name and note. Stewards can still edit directly; a proposal is for the change that deserves a second opinion, and the way in for people who may not edit.

### 6.8 Quality

![The quality dashboard](img/team/13-quality.png)

![Measured precision by confidence, throughput, weakest properties, gaps](img/team/14-quality-calibration.png)

| Panel | Question it answers |
| --- | --- |
| Headline tiles | How much is checked, how right were the agents when checked, how many terms are defined and owned, what is open |
| Coverage by class | Which classes are reviewed and which are untouched, with the owner next to each |
| Precision by confidence band | Of the facts people checked in each band of agent confidence, what share was confirmed. This is the team's own calibration measurement. |
| Corrections, last 14 days | Is review keeping up, and who is doing it |
| Properties the agents get wrong most | Where to look first and which definitions to sharpen |
| Gaps | Terms without a definition, classes nobody owns, empty classes, unused properties, entities without facts, facts without a source, sources that produced nothing |

Precision counts an agent fact as right when a person accepted it unchanged and as wrong when a person rejected or corrected it. It is measured only on what was checked, and the tile says how many that is.

### 6.9 Comparing versions

![Two versions compared](img/team/10-compare-versions.png)

History can compare any two versions, not only neighbours: what was added, changed and retired, who made the changes, and how many entities and facts sit under each changed element today.

### 6.10 Glossary, saved views, export

![The glossary](img/team/15-glossary.png)

- **Glossary.** Every class and property in alphabetical order with its definition, other names, examples, owner and use count. Stewards rewrite a definition in place; others propose one. Exports as Markdown, CSV or JSON Lines.
- **Saved views.** On Entities and Facts, the current filters can be saved under a name, for yourself or shared with the team.
- **Export.** Entities and facts export as CSV or JSON Lines with exactly the filters on screen, including review status, assignee and the first source quote.

![Saved views](img/team/06-saved-views.png)

More screens:

![An entity page with its discussion and assignee](img/team/12-entity-discussion.png)
![All discussions](img/team/16-discussions.png)
![The activity feed](img/team/18-activity.png)
![Presence: who else is here](img/team/19-presence.png)
![The queue in dark mode](img/team/20-review-dark.png)

## 7. How it is built

[![Diagram: 7. How it is built](diagrams/08-team-curation/09-7-built.svg)](diagrams/08-team-curation/09-7-built.d2)

- **One new module, `core/src/ontosvc/team.py`.** It owns eight tables of its own (`team_*`) and never alters the core ones. Every correction still goes through the review module, so locks, learned rules and the audit log behave exactly as for the core API. `api.py` gained two lines that mount it.
- **The gate** is an ASGI middleware in front of every route. It resolves who is acting, checks the role for the path, checks for a stale edit, sets `reviewer` to the member's name in the body and query string, and after a successful write notifies the owner and assignee.
- **Applying a proposal** calls the same `human_ops` as a direct edit. The result is an ordinary version: it appears in History and can be undone there.
- **No build step**, as before: plain ES modules, Preact with htm.

| Feature | Routes |
| --- | --- |
| Identity, heartbeat | `GET /ui/team/me`, `POST /ui/team/pulse` |
| People | `GET`, `POST /ui/team/members`, `PATCH /ui/team/members/{id}`, `POST /ui/team/members/{id}/token` |
| Discussion | `GET`, `POST /ui/team/comments`, `POST /ui/team/comments/{thread}/resolve`, `GET /ui/team/discussions` |
| Assignment, ownership | `POST /ui/team/assign`, `POST /ui/team/assign/{target}/done`, `POST /ui/team/owners`, `GET /ui/team/marks` |
| Inbox | `GET /ui/team/inbox`, `POST /ui/team/notifications/read` |
| Queue, conflicts | `GET /ui/team/queue`, `GET /ui/team/conflicts` |
| Proposals | `GET`, `POST /ui/team/proposals`, `POST /ui/team/proposals/draft`, `GET /ui/team/proposals/{id}`, `POST /ui/team/proposals/{id}/vote`, `.../apply`, `.../decline`, `.../withdraw` |
| Quality, compare, activity | `GET /ui/team/quality`, `GET /ui/team/compare?frm=&to=`, `GET /ui/team/activity` |
| Glossary, views, export | `GET /ui/team/glossary`, `GET`, `POST /ui/team/views`, `DELETE /ui/team/views/{id}`, `GET /ui/team/export/{entities,facts,glossary}?format=csv,jsonl,md` |

All are documented at `/docs` under the tag "team".

## 8. Tests

- `core/tests/test_team.py` (8 tests, part of `pytest`): role enforcement and signed writes, members mode with personal tokens, stale edits, discussion with mentions, assignment, ownership and the inbox, queue ordering and its formula, conflict detection and settlement, the whole proposal life cycle, quality numbers, saved views, glossary and exports.
- `core/tests/ui/team.js` (Playwright, 41 checks, not part of `pytest`): drives the real UI through every feature above as four different people, including two browser sessions at once, and produces the screenshots on this page. `core/tests/ui/smoke.js` still covers the earlier screens.

## 9. Limits

- In open mode identity is declared, not proven. Use members mode where that matters. There is no single sign-on.
- Notifications live in the inbox only. There is no email or chat delivery.
- The stale-edit check covers items that carry an id in the request. It is a guard against overwriting, not a merge tool.
- Queue, conflicts and quality are computed per request in memory, like the other read models. That is comfortable to some tens of thousands of facts.
- Look-alike detection compares names only. It does not use the facts about two entities to judge whether they are the same.
- Screens were exercised on the heuristic backend's output for the synthetic corpus.
