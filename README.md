# Argus

**Your company already knows the answer. Argus finds it, shows you who said it, and keeps it true.**

It is in a call from March, on page 14 of a contract, in a ticket that nobody will open again. Argus reads all of it and turns it into one knowledge graph that your team and your agents can ask, trust and correct. There is no schema to design, no queue to work off before you can start, and no answer without its source.

![The graph of a sample knowledge base in the workbench](docs/img/workbench/graph-whole.png)

## Why Argus

**Drop in a file, get a graph.** [PDF, Word, slides, spreadsheets, calls, JSON](https://argus-docs.argus-wiki.workers.dev/docs/workbench/#adding-files): drag them onto the window and watch the facts appear. Bring [a hundred thousand entries](docs/pages/entries.html) with one command, or let Argus [listen to Kafka](docs/pages/streams.html).

**The ontology builds itself.** Argus works out [the kinds of things you talk about](docs/pages/ontology.html) and how they connect, from your own texts. Already have one? Start with it.

**Facts with receipts.** Whatever Argus reads keeps [the exact words, who said them, and where](docs/pages/entities-and-facts.html). One click opens the source at that sentence.

**Ask, and get an answer you can check.** [Ask](https://argus-docs.argus-wiki.workers.dev/docs/ask-and-search/) replies in plain words and cites each sentence. When it does not know, it says so.

**Go back in time.** What was true in March? What did we believe on 1 April? [Every fact knows both dates](https://argus-docs.argus-wiki.workers.dev/docs/time/), so an old report can be explained and not only regretted.

**Correct it once.** Results are usable straight away, and people fix them when they have time. [Your correction](https://argus-docs.argus-wiki.workers.dev/docs/review/) is locked against the agents and teaches them. The review queue shows first what your verdict helps most.

**Pages that write themselves.** Describe [a live document](docs/pages/live-documents.html) once, such as "all open risks by customer". Argus writes it with sources and keeps it current.

**Order in a large pile.** [Clusters](docs/pages/clusters.html) show what up to a million documents and more are about. [Taxonomies](docs/pages/taxonomies.html) file each document under subjects that you own. [Records](docs/pages/records.html) filter JSON of any shape by any field.

**Know what nobody wrote down.** [The reasoner](https://argus-docs.argus-wiki.workers.dev/docs/reasoner/) works out what follows from the facts, and proves it step by step.

**Hear about it first.** [Alerts](https://argus-docs.argus-wiki.workers.dev/docs/review/#alerts) tell you when something you watch changes or is contradicted. [Automations](https://argus-docs.argus-wiki.workers.dev/docs/automations/) act on it.

**Give your agents a memory they can trust.** Whatever a person can do, [an agent can do over MCP](docs/pages/agents.html), as far as its role allows, and it never overrides [what a person confirmed](docs/pages/agents.html#whose-work-it-is). The screen **Connect an agent** gives you the lines to paste into Claude, Cursor or Codex.

**Yours to run, and yours to take away.** One program on your own machine, with any model or [with none at all](https://argus-docs.argus-wiki.workers.dev/docs/without-a-model/). [Export everything](docs/pages/query-and-export.html) as OWL, SHACL, JSON-LD or CSV, its history included. Apache 2.0.

There is more: [every feature on one page](docs/pages/features.html).

GitHub shows the links into `docs/pages` as source. The program has the same guides as pages, at [http://localhost:8080/docs/](http://localhost:8080/docs/) once it [runs](#try-it-in-two-minutes).

<table>
<tr>
<td width="50%"><img src="docs/img/ask/02-a-day-in-the-world.png" alt="Ask screen"><br><b>Ask</b>: cited answers on both time axes</td>
<td width="50%"><img src="docs/img/timeline/timeline-world.png" alt="Timeline screen"><br><b>Timeline</b>: replay the graph as it was, and as we knew it</td>
</tr>
<tr>
<td width="50%"><img src="docs/img/drop/02-progress.png" alt="Dropping files"><br><b>Drop files</b>: PDF, Word, slides, spreadsheets, Markdown, HTML are read and extracted in the background</td>
<td width="50%"><img src="docs/img/workbench/entity.png" alt="Entity page"><br><b>Entity page</b>: every fact with its quote and review status</td>
</tr>
<tr>
<td width="50%"><img src="docs/img/clusters/01-topics.png" alt="Clusters screen"><br><b>Clusters</b>: documents about the same thing, or with the same wording</td>
<td width="50%"><img src="docs/img/taxonomies/01-tree.png" alt="Taxonomies screen"><br><b>Taxonomies</b>: a tree of subjects, with the documents filed under each</td>
</tr>
</table>

## How it works

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/overview-phone.svg">
<img src="docs/diagrams/overview.svg" alt="One sentence of a call becomes three facts. People correct them, and everyone can use them right away."></picture>

Read [how it works](https://argus-docs.argus-wiki.workers.dev/docs/how-it-works/) for the four stages behind this picture.

### The algorithms

Nearly everything Argus does is a well-known algorithm that runs without a language model. A model can help with most of it, and it never has the last word. [The guide](docs/pages/algorithms.html) explains each one step by step, with its numbers and the reasons for them.

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/algorithm-map-phone.svg">
<img src="docs/diagrams/algorithm-map.svg" alt="Six kinds of work, from reading texts to keeping the graph right, and the algorithms of each"></picture>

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

## Try it in two minutes

You need Docker. No API key is required: the demo reads its sample calls and pages with rules, offline. [Everything else works without a model too](https://argus-docs.argus-wiki.workers.dev/docs/without-a-model/).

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

## How good is it

On our own test sets every hard quality gate passes. On public benchmarks Argus is ahead of the best comparable published result on two of six comparisons and behind on four. No real customer data has been measured yet. See [quality](https://argus-docs.argus-wiki.workers.dev/docs/quality/).

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/published-phone.svg">
<img src="docs/diagrams/published.svg" alt="Argus is ahead on two of six comparisons and behind on four."></picture>

## Use it as a library

Core is a Go module. The package `server` puts everything behind one `http.Handler`:

```go
srv, err := server.Open(ctx, server.Options{DatabaseURL: url})
err = srv.Serve(ctx, ":8080")
```

It works like this with nothing else set, and lets in whoever can reach it until you add a `Token` or a sign-in. From there you can replace the parts around it, and tune the steps inside it, without a fork.

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/extending-phone.svg">
<img src="docs/diagrams/extending.svg" alt="Three ways to make Argus your own: write a part in Go, run a service beside it, or choose in the settings. All of them lead into the same core."></picture>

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
| [How it works](https://argus-docs.argus-wiki.workers.dev/docs/how-it-works/) | From a sentence to a fact, in pictures |
| [Every feature](docs/pages/features.html) | All that Argus can do, and the guide for each |
| [Usage](https://argus-docs.argus-wiki.workers.dev/docs/usage/) | Commands, the API, running with a model |
| [All docs](https://argus-docs.argus-wiki.workers.dev/docs/) | Time, review, search, the reasoner, architecture and more |
| [CHANGELOG.md](CHANGELOG.md) | What each version brings |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to report a bug or change something, with the rules of the code in [AGENTS.md](AGENTS.md) |
| [SECURITY.md](SECURITY.md) | How to report a security hole in private |

## License

Apache 2.0.
