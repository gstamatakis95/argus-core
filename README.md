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

You need Python 3.11 or newer. No API key and no database are required: the demo uses an offline extraction backend and an embedded SQLite file.

```bash
git clone https://github.com/gstamatakis95/argus-core && cd argus-core
python -m venv .venv && . .venv/bin/activate
pip install -e .
ontosvc demo            # loads sample calls and pages, runs both agents, opens http://127.0.0.1:8000
```

Then drag your own files onto the window, or feed it a folder:

```bash
ontosvc ingest path/to/transcripts-or-pages   # .json .vtt .srt .txt .md .html .pdf .docx .pptx
ontosvc discover && ontosvc populate
ontosvc lab
```

To use Claude for extraction, run `pip install -e ".[claude]"` and set `ONTOSVC_BACKEND=claude` with your Anthropic credentials. Vertex and Bedrock also work. Spend is capped by `ONTOSVC_BUDGET_USD`. See [Running with Claude](docs/usage.md#running-with-claude).

## How good is it

Scores so far come from synthetic gold data and five public benchmarks, not from real customer calls. On synthetic data with the Claude backend, every hard release gate passes and strict triple F1 is 0.99 to 1.00. On public benchmarks, zero-shot results match or beat the published baselines on Text2KGBench (0.42 against 0.30) and Re-DocRED (0.27 against 0.19). Details: [evaluation report](docs/05-evaluation-report.md) and [public benchmarks](docs/07-public-benchmarks.md).

## Use it as a library

`pip install "argus-core @ git+https://github.com/gstamatakis95/argus-core@v0.2.0"` gives you the `ontosvc` package and command. Its ports are entry points: a store backend per URL scheme (`ontosvc.backends`), a search index (`ontosvc.search_indexes`) and a telemetry sink (`ontosvc.telemetry_sinks`). Every row carries a tenant and a namespace; `ontosvc.scope.Scope` and `ontosvc.db.scoped.ScopedBackend` keep reads and writes inside one. The model client is passed in, so a host can bring its own key, gateway or base URL (`ONTOSVC_LLM_BASE_URL`).

## Status

The extraction, the workbench, the evaluations and the namespaces are built and tested here, on SQLite. The hosted, multi-tenant service (Postgres with row-level security, OpenSearch, Google sign-in, bring-your-own-key, MCP, Cloudflare and AWS) lives in [argus-platform](https://github.com/gstamatakis95/argus-platform), which pins a tagged release of this repository and runs this test suite against its stores.

## Learn more

| | |
| --- | --- |
| [Docs index](docs/README.md) | Every design note, from the algorithm survey to each feature: start here |
| [Platform](https://github.com/gstamatakis95/argus-platform) | The hosted service, its design overview and its infrastructure |
| [Workbench](docs/06-workbench.md) | The screens, and how corrections feed back to the agents |
| [Bitemporal model](docs/13-bitemporal.md) | Valid time and transaction time on every fact |
| [Commands and settings](docs/usage.md) | Every CLI command, the review API, evaluations, Claude and cloud credentials, code layout |
| [Implementation](docs/04-implementation.md) | CLI commands, backends, settings, what is not built |

## Contributing

[AGENTS.md](AGENTS.md) has the layout, the checks CI runs and the rules for changing the code.

## License

Apache 2.0.
