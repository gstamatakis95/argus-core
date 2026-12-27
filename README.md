# Argus

**Turn calls, documents and wiki pages into a living knowledge graph that your team can correct.**

Agents read your sources, work out the ontology (the kinds of things, their properties and how they relate), and fill it with facts. Each fact points back to the sentence it came from. Nothing waits for a person: results are usable straight away, and people fix them whenever they have time. Every correction is locked against the agents and teaches them, so the same mistake is not made twice.

![The graph of a sample knowledge base in the workbench](docs/img/workbench/graph-whole.png)

## What you get

- **An ontology that builds itself.** Classes, relations, attributes and constraints are discovered from the text, with or without a seed schema.
- **Facts with receipts.** Every fact keeps the exact quote, speaker and source it came from.
- **Two kinds of time.** Every fact records when it was true in the world and when we learned it. You can ask "what was true in March?" and "what did we believe on 1 April?".
- **A workbench for people.** Browse, search, edit, merge and review. The review queue learns from every verdict.
- **Answers in plain words.** The Ask screen answers questions using only facts on record, and quotes the source sentence for each one.
- **Standards and exports.** Align the ontology to schema.org and FIBO, then export OWL, SHACL, LinkML, JSON Schema or JSON-LD.
- **Open to your agents.** Whatever a person can do, an agent can do over MCP, [as far as its role allows](docs/pages/agents.html). It can read your documents and build the graph on its own, and it never overrides [what a person confirmed](docs/pages/agents.html#whose-work-it-is). The screen **Connect an agent** gives you the one thing to paste into Claude Code, Cursor or Codex.

<table>
<tr>
<td width="50%"><img src="docs/img/ask/02-a-day-in-the-world.png" alt="Ask screen"><br><b>Ask</b>: cited answers on both time axes</td>
<td width="50%"><img src="docs/img/timeline/timeline-world.png" alt="Timeline screen"><br><b>Timeline</b>: replay the graph as it was, and as we knew it</td>
</tr>
<tr>
<td width="50%"><img src="docs/img/drop/02-progress.png" alt="Dropping files"><br><b>Drop files</b>: PDF, Word, slides, Markdown, HTML are read and extracted in the background</td>
<td width="50%"><img src="docs/img/workbench/entity.png" alt="Entity page"><br><b>Entity page</b>: every fact with its quote and review status</td>
</tr>
</table>

## How it works

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/overview-phone.svg">
<img src="docs/diagrams/overview.svg" alt="One sentence of a call becomes three facts. People correct them, and everyone can use them right away."></picture>

Read [how it works](docs/pages/how-it-works.html) for the four stages behind this picture.

## Try it in two minutes

You need Docker. No API key is required: the demo reads its sample calls and pages with rules, offline. [Everything else works without a model too](docs/pages/without-a-model.html).

```bash
git clone https://github.com/gstamatakis95/argus-core && cd argus-core
docker compose up -d            # Postgres, OpenSearch, then the sample data: http://localhost:8080 after a minute
```

Sign in as `admin` with the password `admin`. It is fine while only your machine can reach Argus. [Change it](docs/pages/people-and-access.html#sign-in) before anybody else can.

With Go 1.26.12 or newer you need nothing else. This keeps everything in memory, until you stop it:

```bash
ARGUS_DATABASE_URL=memory:// go run ./cmd/argus demo     # http://localhost:8080
```

To keep what you do, use Postgres and OpenSearch instead, as in [usage](docs/pages/usage.html).

The guides are in the program as well: open [http://localhost:8080/docs/](http://localhost:8080/docs/), or "Guides" in the menu of the workbench. They are web pages in `docs/pages`, which GitHub shows only as source, so this is the place to read them. It works offline. `make site site-serve` builds the public site, with a demo that runs in your browser.

For a guided tour, press **Explore a sample** under the namespace menu. It opens [28 real press releases of NASA](docs/pages/samples.html) about the flights to the Moon, beside your own data.

Then drag your own files onto the window: calls, PDF, Word, slides, Markdown, HTML.

To extract with Claude, set `ANTHROPIC_API_KEY` and add `--set settings.extraction.backend=model`. Any server that speaks the OpenAI API and your own provider also work. Spend is capped by `models.budget_usd`. See [the LLM Gateway](docs/pages/llm-gateway.html).

## How good is it

On our own test sets every hard quality gate passes. On public benchmarks Argus is ahead of the best comparable published result on two of six comparisons and behind on four. No real customer data has been measured yet. See [quality](docs/pages/quality.html).

<picture><source media="(max-width: 1199px)" srcset="docs/diagrams/published-phone.svg">
<img src="docs/diagrams/published.svg" alt="Argus is ahead on two of six comparisons and behind on four."></picture>

## Use it as a library

Core is a Go module. The package `server` puts everything behind one `http.Handler`, and you plug in your own search index, file storage, models, telemetry and sign-in:

```go
srv, err := server.Open(ctx, server.Options{DatabaseURL: url})
err = srv.Serve(ctx, ":8080")
```

See [architecture](docs/pages/architecture.html). The hosted service for many teams, with Google sign-in, Cloudflare and AWS, is [argus-platform](https://github.com/gstamatakis95/argus-platform). It is built from this module.

## Learn more

| | |
| --- | --- |
| [How it works](docs/pages/how-it-works.html) | From a sentence to a fact, in pictures |
| [Usage](docs/pages/usage.html) | Commands, the API, running with a model |
| [All docs](docs/pages/index.html) | Time, review, search, the reasoner, architecture and more |
| [AGENTS.md](AGENTS.md) | How to change the code |

## License

Apache 2.0.
