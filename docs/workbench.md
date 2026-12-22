# The workbench

The workbench is the web UI. Everything on it is live data, and every fix goes through the same rules as the API. `argus demo` starts it with sample data on http://localhost:8080.

![The ontology map with a class selected](img/workbench/ontology-map.png)

## The screens

| Screen | What it is for |
| --- | --- |
| Overview | Counts, what needs a look, running the agents |
| Ontology | The map of kinds and links: rename, move, merge, lock, add |
| Entities and Facts | Browse, filter, correct, accept or reject, one by one or in bulk |
| Graph | The facts as a picture you can expand |
| Sources | Read a call or a file with its facts marked in the text |
| Review | What to check next, and why. What [agents suggest](review.md#facts-your-agents-suggest) |
| Ask | Questions in plain words |
| Timeline | The graph on another day |
| Alerts | What changed among the things you watch |
| Reasoner | Questions that need a proof |
| Answer tests | [Your own questions](answer-tests.md) with what is right, run after every change |
| Learning | Whether reviewing helps |
| Standards | Links to schema.org and FIBO, exports |
| History | Every version, who changed what, undo |
| Guidance | Rules learned from corrections, and changes asked for in plain words |

Quotes are always set in a serif face, so you can tell a person's words from the system's. Click a quote to open the source at that sentence.

![A quote opened in its source](img/workbench/source-drawer.png)

## Adding files

Drag files or folders onto any screen.

![Drop, store, read, learn, extract. A file can be refused with a reason or recognised as a duplicate.](diagrams/files.svg)

A tray shows how far each file is, and keeps going if you leave the page. PDFs keep their headings and tables. There is no OCR, so a scan without text is refused.

![Three files being read](img/drop/02-progress.png)

## Standards and exports

Customers say "account", other systems say `Organization`. The Standards screen suggests matches in schema.org and FIBO, and a person decides.

![The learned word Account matches Organization, and not FIBO's Account, which means something else.](diagrams/standards.svg)

The ontology exports as OWL, SHACL, LinkML, JSON Schema, SSSOM and JSON-LD, with the review status of each part.

## The timeline

Two sliders, one for the world and one for our knowledge. Move either and the graph follows. See [Time](time.md).

![The timeline of the graph](img/timeline/timeline-world.png)

## Read more

In the archive: [every screen](archive/06-workbench.md), [files](archive/18-dropping-files.md), [standards](archive/19-standards-alignment.md), [the timeline](archive/20-timeline.md)
