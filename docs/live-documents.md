# Live documents

A live document is a page you describe once. Argus writes it from the facts and passages of your namespace, gives every statement its sources, and writes it again when they change.

<picture><source media="(max-width: 1199px)" srcset="diagrams/livedoc-parts-phone.svg">
<img src="diagrams/livedoc-parts.svg" alt="A person describes a document about Globex. Argus writes three sections, each with the facts and passages it rests on"></picture>

Good uses are a brief about one customer, a list of open problems, or answers to the questions colleagues keep asking.

## Make one

Open **Live documents** in the workbench. Start from a template or from your own words, press **Preview** to see a first text, then save.

Over the API, one call does it:

```bash
curl -u admin:admin localhost:8080/argus.livedocs.v1.LiveDocsService/PutDocument \
  -H 'content-type: application/json' -d '{"definition": {
    "name": "About Globex",
    "prompt": "What to know about Globex before a call.",
    "sections": [
      {"title": "In short", "prompt": "Who they are and how things stand today."},
      {"title": "Open points", "prompt": "Problems and requests that are not settled."}]}}'
```

The answer has an id, and the text follows in the background. Read it with `GetDocument`. Without sections, the document is one text.

![A live document with its sections on the left and the quotes they rest on at the right](img/livedocs/01-a-document.png)

What you can set for each document:

| Setting | Field | Without it |
| --- | --- | --- |
| Sections, up to 12 | `sections` | one text |
| Write again on a change, or only when asked | `refresh` | on a change |
| Time between two refreshes that a change starts | `min_minutes` | 30 minutes with a model, none without |
| The most one refresh may spend | `budget_usd` | 0.25 dollars |
| What it may rest on | `include`, as in a [question](ask-and-search.md) | everything on record |
| The day it is about | `as_of` | today |
| Never ask a model | `rules_only` | a model writes, if one is set up |

A namespace holds up to 200 documents.

## How it stays current

<picture><source media="(max-width: 1199px)" srcset="diagrams/livedoc-refresh-phone.svg">
<img src="diagrams/livedoc-refresh.svg" alt="A change waits half a minute, then the sources of each section are compared. Sections that differ are marked and written again, your own words stay"></picture>

Argus remembers the sources that each section was written from. After a change it looks them up again and compares. Only sections that differ are written again, and the page says what was new, changed or gone.

A day that passes can also end a fact. A document that was last checked before today is checked again when somebody opens it.

The page also says what the last refresh spent on models, even when the text stayed the same.

If a model fails or the budget is used up, the text from before stays and the page says why. A refresh that fails halfway is tried again. The sections it has written stay, and what every try cost counts toward the same budget.

## How it reads

The prompt of a document says what goes in. How all documents of a namespace read, such as the language or the length, is part of [Guidance](guidance.md) under **Live Documents**. The button **Prompts** on this screen opens it, with the whole prompt a model gets. New guidance counts from the next refresh of a document, which then writes its sections anew. Press **Refresh now** to have it at once.

## Your own words

Press **Change** beside a section to word it yourself. Argus never overwrites your words. When their sources change, the section is marked as out of date, and you decide. Empty your text to give the section back.

![The page lists which sources changed since a section was worded by hand](img/livedocs/02-out-of-date.png)

## Look back

<picture><source media="(max-width: 1199px)" srcset="diagrams/livedoc-versions-phone.svg">
<img src="diagrams/livedoc-versions.svg" alt="Three versions on a line of time. One question reads a kept version, the other has the text written about an earlier day"></picture>

- **What it said then.** Every refresh keeps the text from before. Pick one under **versions**, or read it with `GetDocument` and `known_at`.
- **How it would read about another day.** Set the day in the clock of the workbench, or call `PreviewDocument` with `as_of`.

See [Time](time.md) for the difference between the two.

## When sources contradict each other

Two sources can both be on record although one denies what the other says. Argus finds such pairs before it writes, puts both into the section and tells the model to report both with their dates.

A model can still misread a source. Every statement names what it rests on, so check the ones that matter before you pass them on.

## In answers

[Reflect](ask-and-search.md#reflect) reads live documents too, and cites the section it used. Add `documents` to `include` to have a plain question read them, or to `exclude` to leave them out. Sections that are out of date are not used, and a live document never rests on another one.

## Who may do what

Whoever may ask questions may read and preview documents. Changing, refreshing and deleting them needs the right to review. Agents have the same operations and the same limits, see [Working with your agents](agents.md).

## When a source is deleted

Statements that rest on a deleted source leave the current text at once, and the section is written again. When a source is purged, its words are erased from every earlier version as well, and from the list of what changed.

## Without a model

Rules list the facts that fit each section, with what holds today first. The sources, the comparison and the versions are the same. The text is a list instead of prose.
