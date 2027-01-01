# Argus

**Your company already knows the answer. Argus finds it, shows you who said it, and keeps it true.**

It is in a call from March, on page 14 of a contract, in a ticket that nobody will open again. Argus reads all of it and turns it into one knowledge graph that your team and your agents can ask, trust and correct. There is no schema to design, no queue to work off before you can start, and no answer without its source.

![The graph of a sample knowledge base in the workbench](docs/img/workbench/graph-whole.png)

[Try it in two minutes](#try-it-in-two-minutes), without an API key. Every picture on this page is a screen of the program, and most of them show the sample that comes with it: real documents of NASA about the flights to the Moon.

GitHub shows the links into `docs/pages` as source. The program has the same guides as pages, at [http://localhost:8080/docs/](http://localhost:8080/docs/) once it runs.

## How it works

Files go in at the top, answers come out at the bottom. Argus cuts a document into passages, writes down the facts it finds, checks that the words of each fact are really there, and works out which kinds of things you talk about. A question then searches by words, by meaning and along the links of the graph at once.

![All stages of the pipeline from top to bottom, each with who does it and its main setting, and the settings of the stage Graph beside them](docs/img/pipeline/01-stages.png)

This is the screen [Pipeline](docs/pages/pipeline.html). Each step says who does it and how careful it is, and you change it right there. "No model" in every row is no mistake: all of it runs on rules, and you choose where a language model should help.

Three things hold everywhere:

- **Every fact that Argus reads has a receipt.** It keeps the exact words, who said them and where.
- **Nothing waits for a person.** Results count as soon as they exist, and people fix them when they have time.
- **A person's word is final.** Agents never overwrite it, and they learn from it.

[How it works](https://argus-docs.argus-wiki.workers.dev/docs/how-it-works/) follows one call from the first word to the last fact.

## What it can do

[Bring it in](#bring-it-in) · [Build the graph](#build-the-graph) · [Find answers](#find-answers) · [See the big picture](#see-the-big-picture) · [Go back in time](#go-back-in-time) · [Keep it right](#keep-it-right) · [Put agents to work](#put-agents-to-work) · [Tune it](#tune-it) · [Run it your way](#run-it-your-way)

### Bring it in

![Three files on their way in, above the list of sources](docs/img/drop/02-progress.png)

- **[Drop files](https://argus-docs.argus-wiki.workers.dev/docs/workbench/#adding-files)** onto the window: calls, PDF, Word, slides, spreadsheets, JSON, Markdown and web pages. You watch the facts appear.
- **[Spreadsheets](docs/pages/workbench.html#spreadsheets)** become facts, a thing for each row and a fact for each cell.
- **[Records](docs/pages/records.html)** take JSON of any shape. Filter by any field, and say which fields go to the graph.
- **[Large loads](docs/pages/entries.html)** of a hundred thousand dated entries need one command, which goes on where it stopped.
- **[Kafka](docs/pages/streams.html)**: Argus listens to a topic, and a crash loses no message.

### Build the graph

**The ontology builds itself.** Argus works out the kinds of things in your texts and how they connect, and shows which words led to what. Already have an ontology? Start with it.

![Words in the documents on the left, the classes they became in the middle, and the properties with their facts on the right](docs/img/pipeline/05-ontology.png)

- **[An ontology from your texts](docs/pages/ontology.html)**, with a slider for how much evidence a class needs before it joins.
- **[Facts with receipts](docs/pages/entities-and-facts.html)**. One click opens the source at the sentence a fact came from.
- **[One thing, one entity](docs/pages/algorithms.html#entity-resolution)**. Is "Christina Koch" also "Christina Hammock Koch"? Clear pairs are joined, and close calls are left to you.
- **[Contradictions and changes](docs/pages/algorithms.html#facts-that-repeat-or-change)** end an old fact and never delete it.
- **[Numbers, codes and ids](docs/pages/entities-and-facts.html#numbers-codes-and-ids)** become one line that opens, so ten thousand tickets do not stand in your way.

<table>
<tr>
<td width="50%"><img src="docs/img/pipeline/04-document.png" alt="The facts of one document from step to step"><br><b>Explain a document</b>: what was read, and why some facts are not in use</td>
<td width="50%"><img src="docs/img/pipeline/08-same.png" alt="Pairs of names on a plane, with the limits as lines"><br><b>Same or different</b>: which names are one, and which wait for you</td>
</tr>
</table>

### Find answers

**Ask, and check the answer.** Argus replies in plain words and cites each sentence. When it does not know, it says so.

![An answer about the launch date of Artemis III as it was known in 2021, with what is known today and the sources of both](docs/img/ask/02-a-day-in-the-world.png)

- **[Ask](https://argus-docs.argus-wiki.workers.dev/docs/ask-and-search/)** gives an answer with sources, for today or for any day in the past.
- **[Overview](docs/pages/ask-and-search.html#overview)** takes broad questions, such as "what do customers complain about?", and answers with groups of facts.
- **[Counts and top lists](docs/pages/ask-and-search.html#which-has-the-most)** go through every fact on record: the most, the latest, how many for each.
- **[Reflect](docs/pages/ask-and-search.html#reflect)** looks longer, in several rounds, when one look is not enough.
- **[Search](docs/pages/ask-and-search.html#tune-the-search)** says why each result is there. You choose how many links it follows and what counts how much.
- **[Live documents](docs/pages/live-documents.html)** write themselves. Describe a page once, such as "all open risks by customer", and Argus keeps it current.
- **[The reasoner](https://argus-docs.argus-wiki.workers.dev/docs/reasoner/)** works out what nobody wrote down but follows from the facts, and proves it step by step.

**See why an answer was found, or was not.** Here the right source came in 48th by words, and the reranker put it in second place. On the right is what would have happened with one setting changed.

![A question as a funnel: how many facts and passages each step let through, the time it took, and the way of the right source through them](docs/img/pipeline/02-explain.png)

<table>
<tr>
<td width="50%"><img src="docs/img/pipeline/03-walk.png" alt="A walk in the graph from the names in a question"><br><b>Graph walk</b>: what the links reach from the names in a question</td>
<td width="50%"><img src="docs/img/livedocs/01-a-document.png" alt="A live document with its sources"><br><b>Live document</b>: a page that stays current, with its sources beside it</td>
</tr>
</table>

### See the big picture

**Order in a large pile.** Argus groups documents by wording and by subject, up to a million and more, and shows how the groups split when you want them finer.

![Groups of documents in columns, from few to many, with bands that show where the documents of each group go](docs/img/pipeline/07-levels.png)

- **[Clusters](docs/pages/clusters.html)** find documents with the same wording or about the same thing.
- **[Taxonomies](docs/pages/taxonomies.html)** file every document under a tree of subjects that you own, and say why.
- **[Themes](docs/pages/themes.html)** are groups of closely linked entities, each with a report of its main findings.

<table>
<tr>
<td width="50%"><img src="docs/img/pipeline/06-groups.png" alt="A map of the groups of documents"><br><b>Groups of documents</b>: near means alike, large means many</td>
<td width="50%"><img src="docs/img/themes/one.png" alt="The report of a theme"><br><b>A theme</b>: what hangs together, in findings with their sources</td>
</tr>
</table>

### Go back in time

**What was true in March? What did we believe on 1 April?** [Every fact knows both dates](https://argus-docs.argus-wiki.workers.dev/docs/time/), so an old report can be explained and not only regretted. The clock in the bar takes every screen to another day.

![The timeline of Artemis III: a bar for each fact, for as long as it was true](docs/img/timeline/timeline-world.png)

### Keep it right

**Correct it once.** [Your correction](https://argus-docs.argus-wiki.workers.dev/docs/review/) is locked against the agents and teaches them. The queue shows first what your verdict helps most.

![The review queue with the reason why each fact is in it](docs/img/active/03-queue.png)

- **[Review](docs/pages/review.html)** facts, conflicts, and what agents suggest. Values that nobody confirmed for long come back for a fresh look.
- **[Edit the ontology](docs/pages/ontology.html#three-ways-to-change-it)** on a map: rename, move, [merge](docs/pages/review.html#merging-classes-and-properties), [split](docs/pages/review.html#splitting-a-class-or-property), lock, [phase out](docs/pages/ontology.html#phasing-something-out). The data follows.
- **[The checkup](docs/pages/ontology.html#the-checkup)** finds where the ontology does not fit your facts, and brings the change that settles it.
- **[Alerts](https://argus-docs.argus-wiki.workers.dev/docs/review/#alerts)** tell you when something you watch changes or is contradicted, and [automations](https://argus-docs.argus-wiki.workers.dev/docs/automations/) act on it.
- **[Answer tests](docs/pages/answer-tests.html)** ask your own questions again after every change.
- **[Progress, trust and history](docs/pages/quality-and-history.html)** show how much is checked and how far to trust the rest, with an undo for what was done.

<table>
<tr>
<td width="50%"><img src="docs/img/workbench/ontology-map.png" alt="The ontology as a map"><br><b>Ontology</b>: the map you edit</td>
<td width="50%"><img src="docs/img/workbench/entity.png" alt="Entity page"><br><b>Entity page</b>: every fact with its quote and review status</td>
</tr>
</table>

### Put agents to work

**Give your agents a memory they can trust.** Whatever a person can do, [an agent can do over MCP](docs/pages/agents.html), as far as its role allows, and it never overrides [what a person confirmed](docs/pages/agents.html#whose-work-it-is). An agent can see what a change would do before it makes it, and you can take it back.

![Connecting an agent: where it runs, what it may do, and the lines to paste](docs/img/workbench/connect-agent.png)

The screen **Connect an agent** gives you the lines to paste into Claude, Cursor or Codex.

### Tune it

**Find out what works on your own questions.** Keep settings as [a preset](docs/pages/pipeline.html#presets), try two of them on the same questions, and load the one that finds more. It asks no model.

![Two presets compared: a line for each question, from the place of its source with A to its place with B](docs/img/pipeline/09-compare.png)

- **[Guidance](docs/pages/guidance.html)** tells the models in your own words what matters to you, and shows the whole prompt.
- **[A model for each step](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/)**: Claude, OpenAI, OpenRouter, any server that speaks the OpenAI API, or your own, under a budget that holds.
- **[Algorithms by name](docs/pages/algorithms.html#swap-one)**: swap one, and see what that does to the scores.

### Run it your way

- **One program** on your laptop or your server, with the workbench and the guides inside.
- **[No model needed](https://argus-docs.argus-wiki.workers.dev/docs/without-a-model/)**, from a file to an answer. No key, no cost, and no text leaves your machine.
- **[People and access](docs/pages/people-and-access.html)**: workspaces, teams, roles, and [the sign-in you have already](docs/pages/people-and-access.html#your-own-sign-in).
- **[Take everything with you](docs/pages/query-and-export.html)** as OWL, SHACL, JSON-LD or CSV, its history included, or ask with SPARQL.
- **[Clones](docs/pages/workbench.html#clone-a-namespace)**: copy a whole namespace to try an idea, as it is now or as it was on an earlier day.
- **[Upgrades in one step](docs/pages/upgrades.html)**, and [telemetry](docs/pages/telemetry.html) over OpenTelemetry when you ask for it.
- **Apache 2.0.**

There is more: [every feature on one page](docs/pages/features.html).

## Try it in two minutes

You need Docker. No API key is required: the demo reads its sample calls and pages with rules, offline. Everything else works without a model too.

```bash
git clone https://github.com/gstamatakis95/argus-knowledge-base && cd argus-knowledge-base
docker compose up -d            # Postgres, then the sample data: http://localhost:8080 after a minute
```

To see what Argus does inside, start it [with its dashboards](docs/pages/telemetry.html#dashboards-on-your-machine).

Sign in as `admin` with the password `admin`. It is fine while only your machine can reach Argus. [Change it](docs/pages/people-and-access.html#sign-in) before anybody else can.

With Go 1.26.12 or newer you need nothing else. This keeps everything in memory, until you stop it:

```bash
ARGUS_DATABASE_URL=memory:// go run ./cmd/argus demo     # http://localhost:8080
```

To keep what you do, use Postgres instead, as in [usage](https://argus-docs.argus-wiki.workers.dev/docs/usage/).

The guides are in the program as well: open [http://localhost:8080/docs/](http://localhost:8080/docs/), or "Guides" behind your picture in the workbench. They are the guides of the version you run, and work offline. The [public site](https://argus-docs.argus-wiki.workers.dev/) has them too, with a demo that runs in your browser. `make site site-serve` builds it from this folder.

For a guided tour of every feature, press **Explore a sample** under the namespace menu. Each new Argus comes with [real documents of NASA](https://argus-docs.argus-wiki.workers.dev/docs/samples/) about the flights to the Moon, in a namespace beside your own data.

Then drag your own files onto the window: calls, PDF, Word, slides, spreadsheets, JSON, Markdown, HTML.

To extract with a model, add a provider with its key on the screen Models and start with `--set settings.extraction.backend=model`. Any server that speaks the OpenAI API and your own provider also work. Spend is capped by `models.budget_usd`. See [the LLM Gateway](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/).

## The algorithms

Nearly everything Argus does is a well-known algorithm that runs without a language model. A model can help with most of it, and it never has the last word. [The guide](docs/pages/algorithms.html) explains each one step by step, with its numbers and the reasons for them.

| What | How |
| --- | --- |
| [Fact extraction](docs/pages/algorithms.html#fact-extraction) | Hearst patterns and open relation extraction, or a model that reads three times. Each quote is aligned with its source. Logistic regression turns your reviews into confidence |
| [The ontology](docs/pages/algorithms.html#building-the-ontology) | Extract, define, canonicalize: support counts, union-find for synonyms, weighted parents without circles, a majority over three readings |
| [Entity resolution](docs/pages/algorithms.html#entity-resolution) | Blocking, Ratcliff and Obershelp similarity of names, Adamic-Adar weights for shared neighbours, vetoes |
| [Repeats, contradictions, time](docs/pages/algorithms.html#facts-that-repeat-or-change) | Edit distance, timelines of single values, interval union, bitemporal versions |
| [Search](docs/pages/algorithms.html#search-and-ranking) | Full text search of Postgres with BM25, cosine of vectors with pgvector (HNSW), and distance in the graph, joined with Reciprocal Rank Fusion, then reranked |
| [Graph traversal](docs/pages/algorithms.html#graph-traversal) | Breadth-first search from what the question names, as a recursive query in Postgres, at any point in time |
| [Themes](docs/pages/algorithms.html#themes) | The Leiden method level by level, with modularity, and answers in two stages as in GraphRAG |
| [Clusters: patterns](docs/pages/algorithms.html#patterns) | MinHash with locality-sensitive hashing, weighted Jaccard distance, average linkage |
| [Clusters: topics](docs/pages/algorithms.html#topics) | Spherical k-means with k-means++, merged by Ward's criterion, a silhouette to find their number |
| [Taxonomies](docs/pages/algorithms.html#taxonomies) | The same grouping level by level, then a nearest centroid classifier over TF-IDF that walks down the tree |
| [Review order](docs/pages/algorithms.html#what-to-review-first) | Active learning with Bayesian logistic regression, and random spot checks |
| [The reasoner](docs/pages/algorithms.html#the-reasoner) | OWL 2 EL saturation, OWL 2 RL forward chaining, hitting set trees for the smallest proofs, SHACL |

Each step can be [swapped or tuned by name](docs/pages/algorithms.html#swap-one).

## How good is it

On our own test sets every hard quality gate passes. On public benchmarks Argus is ahead of the best comparable published result on two of six comparisons and behind on four. No real customer data has been measured yet. See [quality](https://argus-docs.argus-wiki.workers.dev/docs/quality/).

## Use it as a library

Core is a Go module. The package `server` puts everything behind one `http.Handler`:

```go
srv, err := server.Open(ctx, server.Options{DatabaseURL: url})
err = srv.Serve(ctx, ":8080")
```

It works like this with nothing else set, and lets in whoever can reach it until you add a `Token` or a sign-in. From there you can replace the parts around it, and tune the steps inside it, without a fork.

### Plug in your own

Each of these is a small Go interface in [`ports/`](ports), handed over when Argus opens. Leave one out and core uses its own.

| What | Core comes with | Yours goes in |
| --- | --- | --- |
| [Model providers](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/#a-provider-of-your-own-in-go) | Anthropic, and any server that speaks the OpenAI API | `Options.Models` |
| Search index | Postgres, or in memory, with `Config.SearchURL` | `Options.Index` |
| [Reranker](https://argus-docs.argus-wiki.workers.dev/docs/ask-and-search/) | several, most without a model | `Options.Reranker`, with `search.reranker: service` |
| [Document store](docs/pages/architecture.html#bring-your-own-document-store) | Postgres | `Options.Documents` |
| [Queues to listen to](docs/pages/streams.html) | Kafka | `Options.Streams` |
| Files that were dropped | a folder | `Options.Blobs` |
| [Sign-in](docs/pages/people-and-access.html#your-own-sign-in) | username and password in `argus serve`, plug-ins | `Options.Providers` |
| Who may do what | roles and teams | `Options.Engine` |
| Secrets of connected apps | encrypted in the database | `Options.Secrets` |
| Your own routes, and what agents can do with them | HTTP and MCP | `Options.Wrap`, `Options.Operations` |
| The workbench page and the guides | both built in | `Options.Static`, `Options.Head`, `Options.Guides` |
| [Telemetry](docs/pages/telemetry.html#your-own-sink) | the log, or OpenTelemetry | `telemetry.Use` |

Model providers and sign-in can also be plug-ins [in any language](examples/llm-plugin/README.md), which run as a process of their own.

### Choose and tune

These need no code. They stand in [`argus.yaml`](https://argus-docs.argus-wiki.workers.dev/docs/configuration/#the-file) or in `Options.Config`.

| What | For example | Can differ per namespace and request |
| --- | --- | --- |
| [Model of each step](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/#choosing-a-model) | a small one reads, a strong one decides on merges | yes |
| Which provider serves it | first your own server, then Anthropic when it fails | the provider, yes. The order to try them in, no |
| [Cost](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/#keeping-the-cost-down) | a budget per run, requests and tokens per minute, prices | the budget, yes. Limits per namespace |
| [Algorithms](docs/pages/algorithms.html#swap-one) | how entities are joined, from which score, or how results are ranked | yes |
| [Guidance](docs/pages/guidance.html) | "Always note prices and deadlines." | yes. For one request, on how answers read |
| [Prompts](https://argus-docs.argus-wiki.workers.dev/docs/llm-gateway/#reading-and-changing-the-prompts) | your own version of any prompt file | no |
| [Review](https://argus-docs.argus-wiki.workers.dev/docs/review/) | whether changes wait for a person, and from which confidence they do not | yes |
| Models at all | [off for one step, or for everything](https://argus-docs.argus-wiki.workers.dev/docs/without-a-model/) | yes |

### Put together

```go
var cfg server.Config
err := server.ReadFile("argus.yaml", nil, &cfg) // models, limits, algorithms, prompts
_, err = cfg.Complete()                         // reads the files with the keys

srv, err := server.Open(ctx, server.Options{
	DatabaseURL: url,
	Config:      cfg,
	Models:      []llmgateway.Provider{myModels},  // its name can stand in models.routes
	Index:       myIndex,
	Providers:   []identity.Provider{mySignIn},
})
```

A few things still need a change in core itself: another database or work queue, a new algorithm for a step, and a new file format. [Swapping a part](docs/pages/architecture.html#swap-a-part) has the interface of each part and the ready-made tests that tell you whether yours works.

See [architecture](https://argus-docs.argus-wiki.workers.dev/docs/architecture/). The hosted service for many teams, with Google sign-in, Cloudflare and AWS, is [argus-platform](https://github.com/gstamatakis95/argus-platform). It is built from this module.

## Learn more

| | |
| --- | --- |
| [How it works](https://argus-docs.argus-wiki.workers.dev/docs/how-it-works/) | From a sentence to a fact, step by step |
| [Every feature](docs/pages/features.html) | All that Argus can do, and the guide for each |
| [Usage](https://argus-docs.argus-wiki.workers.dev/docs/usage/) | Commands, the API, running with a model |
| [All docs](https://argus-docs.argus-wiki.workers.dev/docs/) | Time, review, search, the reasoner, architecture and more |
| [CHANGELOG.md](CHANGELOG.md) | What each version brings |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to report a bug or change something, with the rules of the code in [AGENTS.md](AGENTS.md) |
| [SECURITY.md](SECURITY.md) | How to report a security hole in private |

## License

Apache 2.0.
