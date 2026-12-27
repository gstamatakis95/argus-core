# The workbench

The workbench is the web UI. Everything on it is live data, and every fix goes through the same rules as the API. `argus demo` starts it with sample data on http://localhost:8080. Sign in as `admin` with the password `admin`.

![The ontology map with a class selected](img/workbench/ontology-map.png)

## The screens

<picture><source media="(max-width: 1199px)" srcset="diagrams/screens-phone.svg">
<img src="diagrams/screens.svg" alt="The screens in five groups: get data in, check it, find an answer, shape the ontology, set up the team"></picture>

| Screen | What it is for |
| --- | --- |
| **Overview** | What needs a look, what to do next, counts, and running the agents, [how they find the ontology](algorithms.md#two-ways-to-find-the-ontology) |
| **Ask** | Questions in plain words |
| **Entities**, **Facts** | Browse, filter, correct, accept or reject, one by one or in bulk. Things with a number for a name are [one row per class](references.md) |
| **Graph** | The facts as a picture you can expand |
| **Timeline** | The graph on another day, played back, and [what changed since a day you pin](time.md) |
| **Sources** | Read a call or a file with its facts marked in the text |
| **Live documents** | Pages you describe once, [written from the graph and kept current](live-documents.md) |
| **Ontology** | The map of kinds and links: rename, move, lock, add |
| Glossary | Every kind and link with its meaning in plain words |
| Merge | Classes and properties that may be the same, [compared before they are merged](review.md#merging-classes-and-properties), and undone |
| Standards | Links to schema.org and FIBO, exports |
| Reasoner | Questions that need a proof |
| **Inbox** | What waits for you: handed to you, yours to look after, or a talk you are in |
| Alerts | What changed among the things you watch |
| Discussions | Every conversation about a kind, a thing or a fact |
| **Review** | What to check next, and why |
| Suggested by agents, Conflicts, Schema changes | What [agents suggest](review.md#facts-your-agents-suggest), what does not fit together or the agents could not settle, and what is new in the ontology |
| Proposals | Changes to the ontology that people discuss before they apply them |
| **Automations** | [Rules](automations.md) that act when the graph changes, and what they did |
| **Quality** | How far the review has got, and where the gaps are |
| Trust | How far to trust what nobody has checked, and whether reviewing helps |
| Answer tests | [Your own questions](answer-tests.md) with what is right, run after every change |
| **History** | Every version, who changed what, what people did, undo |
| **People** | People, agents and teams, [what each may do](people-and-access.md), what they look after, and who changed that |
| **Connect an agent** | A name, a role and a token for [your agent](agents.md#connect-an-agent), and the lines to paste into Claude, Cursor or Codex |
| **Prompts and guidance** | What you [tell the models in your own words](guidance.md), the whole prompt a model gets, rules learned from corrections, and changes asked for in plain words |

The bold ones are in the menu on the left, in groups that fold. The others are tabs of the bold one above them. On a phone the button at the top left opens the menu.

Press `/` to search or to go to any screen by name. `?` shows the keys of the screen you are on. In Review, for example, `a` accepts, `x` rejects, and the next fact is there already.

Most changes happen at once, and the message about them offers **Undo** for ten seconds. **History** undoes older ones. Only what cannot be undone asks first. Controls that change something are missing or switched off on most screens when your role does not allow the change. [Designing the workbench](design.md) says why screens look and behave the way they do.

Click a quote to open the source at that sentence.

![A quote opened in its source](img/workbench/source-drawer.png)

## Namespaces

The menu at the top left says which namespace you are in and switches to another. Each one is a graph of its own, with its own documents, facts and settings. A tab stays in its namespace until you switch it there, whatever other tabs show. **Clone** makes a copy to try things in, as it is now or as it was on an earlier day. See [Cloning a namespace](cloning.md). **Explore a sample** opens one that is filled already, see [Exploring a sample](samples.md).

## Adding files

Drag files or folders onto any screen.

<picture><source media="(max-width: 1199px)" srcset="diagrams/files-phone.svg">
<img src="diagrams/files.svg" alt="Drop, store, read, learn, extract. A file can be refused with a reason or recognised as a duplicate."></picture>

A tray shows how far each file is, and keeps going if you leave the page.

| File | What is kept |
| --- | --- |
| PDF | Headings, paragraphs and tables. There is no OCR, so a scan without text is refused, and so is a file with a password |
| Word (`.docx`) | Headings, lists and tables. Save an old `.doc` as `.docx` or PDF first |
| PowerPoint (`.pptx`) | One section per slide, with its tables. Speaker notes and pictures are not read |
| Markdown, text, web pages | Headings, paragraphs, lists and tables. Menus and scripts of a web page are left out |
| Call transcripts (`.vtt`, `.srt`, `.json`, or `Name: words` in a text file) | Who said what, and when |

Only the text is kept, not the original file. The same file twice is recognised and read once. A changed file with the same name becomes a new revision of the source. Spreadsheets, email files, pictures and sound are not read.

![Three files being read](img/drop/02-progress.png)

## Standards and exports

Customers say "account", other systems say `Organization`. The Standards screen suggests matches in schema.org and FIBO, and a person decides.

<picture><source media="(max-width: 1199px)" srcset="diagrams/standards-phone.svg">
<img src="diagrams/standards.svg" alt="The learned word Account matches Organization, and not FIBO's Account, which means something else."></picture>

You say how close the match is, and the OWL export carries it. "The same thing" becomes an equivalence and "a narrower kind of it" a subclass. Anything weaker is only noted, so no other tool takes it for a fact. Matches that nobody has decided are marked as suggestions.

On a small test set of our own (59 kinds and links, labelled by us) the right term comes first in 80% of the cases, and 86% of the suggestions are right. The shown confidence is only a rough guide, which is why a person decides.

### Edit while you match

Everything about your side can be changed right there: its name, what it means, its other names, what it is a kind of, and for a link what it connects. One click takes the definition or the name of the standard over. Add a note to say why you decided as you did. The mapping table of the export carries it. **History of this match** lists every decision, and an earlier term is one click away.

### Take over what the standard has

Once a match is accepted, the screen lists the properties and kinds that the standard has there. Tick the ones you want.

<picture><source media="(max-width: 1199px)" srcset="diagrams/take-over-phone.svg">
<img src="diagrams/take-over.svg" alt="schema.org has legalName, email and NGO. You tick them, and your Account gets a new legal name, a match for the email it had, and a new kind called NGO."></picture>

All of it is one version of the ontology, so one click takes the additions out again. A match with something you had already stays.

![Properties of schema.org to take over](img/workbench/take-over.png)

### Export

The ontology exports as OWL, SHACL, LinkML, JSON Schema, SSSOM and JSON-LD, with the review status of each part.

## The timeline

Two sliders, one for the world and one for our knowledge. Move either and the graph follows. See [Time](time.md).

To see how one fact came to be, press **Changelog** next to it. It lists [every change, who made it and why](time.md#the-changelog-of-a-fact).

![The timeline of the graph](img/timeline/timeline-world.png)
