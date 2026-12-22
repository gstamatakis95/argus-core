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
- **Standards and exports.** Align the ontology to schema.org and FIBO, then export OWL, SHACL, LinkML, JSON Schema or JSON-LD. Agents can use it as MCP tools.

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

[![Diagram: How it works](docs/diagrams/readme/01-works.svg)](docs/diagrams/readme/01-works.d2)

## Try it in two minutes

You need Docker. No API key is required: the demo reads its sample calls and pages with rules, offline.

```bash
git clone https://github.com/gstamatakis95/argus-core && cd argus-core
docker compose up -d            # Postgres, then the sample data: http://localhost:8080 after half a minute
```

With Go 1.26 or newer you can run the binary yourself. Its only dependency is a Postgres database:

```bash
docker compose up -d postgres
export ARGUS_DATABASE_URL="postgres://argus:argus@localhost:5432/argus?sslmode=disable"
go run ./cmd/argus demo         # or `serve`, for an empty knowledge base
```

Then drag your own files onto the window: calls, PDF, Word, slides, Markdown, HTML.

To extract with Claude, set `ARGUS_BACKEND=llm` and `ANTHROPIC_API_KEY`. Amazon Bedrock, any server that speaks the OpenAI API, and your own provider as a plug-in also work. Spend is capped by `ARGUS_BUDGET_USD`. See [Running with a model](docs/usage.md#running-with-a-model).

## How good is it

Scores so far come from synthetic gold data and five public benchmarks, not from real customer calls. On synthetic data with the Claude backend, every hard release gate passes and strict triple F1 is 0.99 to 1.00. On public benchmarks, zero-shot results match or beat the published baselines on Text2KGBench (0.42 against 0.30) and Re-DocRED (0.27 against 0.19). Details: [evaluation report](docs/05-evaluation-report.md) and [public benchmarks](docs/07-public-benchmarks.md).

## Use it as a library

Core is a Go module. The package `server` runs every domain behind one `http.Handler`, and the packages under `ports/` are where a host plugs in its own search index, file storage, job queue, model providers, telemetry and access rules:

```go
srv, err := server.Open(ctx, server.Options{DatabaseURL: url})
err = srv.Serve(ctx, ":8080")
```

[Embedding core](docs/23-go-port.md#embedding-core) shows the options. Every row carries a tenant and a namespace, enforced by Postgres row-level security.

## Status

The extraction, the workbench, the reasoner and the evaluations are built and tested here, on Postgres with search in process. The hosted, multi-tenant service (OpenSearch, Google sign-in, bring-your-own-key, Cloudflare and AWS) lives in [argus-platform](https://github.com/gstamatakis95/argus-platform), which builds its own binary from this module.

Core was written in Python until 22 December 2026. [The Go port](docs/23-go-port.md#the-python-version) says where to find that version.

## Learn more

| | |
| --- | --- |
| [Docs index](docs/README.md) | Every design note, from the algorithm survey to each feature: start here |
| [Platform](https://github.com/gstamatakis95/argus-platform) | The hosted service, its design overview and its infrastructure |
| [Workbench](docs/06-workbench.md) | The screens, and how corrections feed back to the agents |
| [Bitemporal model](docs/13-bitemporal.md) | Valid time and transaction time on every fact |
| [The Go port](docs/23-go-port.md) | The domains, their contracts, the shared kit, model providers, settings per namespace |
| [The reasoner](docs/24-reasoner.md) | "Is A part of B", why, why not, and what a change would do |
| [Commands and API](docs/usage.md) | Every command, the API by task, evaluations, models and their credentials, code layout |
| [Settings](docs/configuration.md) | Every environment variable |

## Contributing

[AGENTS.md](AGENTS.md) has the layout, the checks CI runs and the rules for changing the code.

## License

Apache 2.0.
