# Using ontosvc: commands, review API, evaluation, Claude settings, code layout

The reference that used to live in the top-level README. The hosted, multi-tenant service built on this package is [argus-platform](https://github.com/gstamatakis95/argus-platform).

## Quick start

```bash
python -m venv .venv && . .venv/bin/activate
pip install -e ".[dev,claude,report]"   # the library, the lab and the workbench
pytest -q tests

ontosvc gold generate                 # synthetic gold sets into data/gold
ontosvc ingest path/to/transcripts-or-pages   # also .pdf, .docx, .pptx, .md
ontosvc discover                      # finds schema changes and applies them
ontosvc populate                      # extracts facts, available at once
ontosvc lab                           # the workbench and its API on http://127.0.0.1:8000 (no auth, localhost)
ontosvc demo                          # or: load sample data, run both agents, open the workbench
                                      # then drag files (data/samples/drop) onto the window: docs/18-dropping-files.md
ontosvc export owl                    # owl | shacl | linkml | jsonschema | json | sssom | jsonld-context | instances
ontosvc align run                     # suggest mappings to schema.org and FIBO; review them at #/standards (docs/19)
ontosvc validate                      # tier 3 validity checks, exit 1 on violation
ontoplatform mcp                      # MCP server on stdio (argus-platform; the tools are ontosvc.agent_tools)
```

This repository is `argus-core`, the package `ontosvc`: the logic, the lab and the workbench, on an embedded SQLite store with search in process. It never needs a server. Every row carries a tenant and a namespace (`ONTOSVC_TENANT`, `ONTOSVC_NAMESPACE`, both `default`), and the workbench switches namespaces from its header. The production service, `ontoplatform` in [argus-platform](https://github.com/gstamatakis95/argus-platform), adds Postgres with row-level security, OpenSearch, sign-in, MCP and the hosting. Every setting is listed in [configuration.md](configuration.md).

`docker compose up -d` runs the lab in a container. The production stack runs locally from argus-platform.

The workbench has an **Ask** screen: a question in plain words, an answer made only of facts on record, each with the sentence it came from. It reads time on both axes ("which plan was Acme on in March?", "what did we believe on 1 April?"). No model is called. See [docs/16-ask-the-graph.md](16-ask-the-graph.md).

```bash
ontosvc demo --domain temporal --backdate --db sqlite:///ask.db   # then open http://127.0.0.1:8000/#/ask
ontosvc ask "Which plan was Juniper Retail on in March?" --db sqlite:///ask.db
```

```bash
ontosvc search query "acme renewal" --trace   # hybrid search: BM25 and vectors, fused by reciprocal rank
ontosvc search status                         # search documents against rows, per kind
ontosvc db status                             # which store, what it holds
```

## Workbench

A web UI for browsing and correcting everything: the ontology as a map, entities and facts with links back to the source text, inline edit, merge and resolve, status filters and bulk actions, version history with undo. See [docs/06-workbench.md](06-workbench.md).

![The ontology map](img/workbench/ontology-map.png)

Change alerts tell each person when something they rely on changes: a fact a newer source contradicts, a fact whose end date has come, a detail of an entity they watch. See [docs/17-change-alerts.md](17-change-alerts.md).

The Timeline screen plays the graph, or one entity, back on both time axes (when a fact was true, and when we learned it), with corrections and contradictions marked. See [docs/20-timeline.md](20-timeline.md).

![The timeline](img/timeline/timeline-world.png)

## Review

Review is a set of corrections on live data, not a gate.

| You want to | Call |
| --- | --- |
| Confirm, edit or remove a schema change that is already live | `POST /changesets/{id}/decisions` |
| Edit the schema directly | `POST /ontology/ops` |
| Confirm, edit or reject a fact from the review items | `POST /review/items/{id}/decision` |
| Tag any fact, entity, class or property | `POST /review/tags`, or `POST /review/tags/bulk` for many |
| Read only what people have confirmed | `GET /assertions?review=ACCEPTED` |

Facts under the confidence threshold are available and get a review item. Only facts that would break validity are held. To hold everything for review instead, set `ONTOSVC_REVIEW_MODE=gated`.

## Evaluation

```bash
ontosvc eval --domain saas_support --split test          # offline, free, about 15 s
ontosvc eval --domain insurance_claims --split holdout
ontosvc report                                           # docs/05-evaluation-report.md and charts
```

`ontosvc eval` runs all five tiers (schema, instances, validity, grounding, human edit cost with a simulated reviewer), the ablations and the 21 release gates. It exits 1 when a hard gate fails or when `--baseline` shows a regression.

## Public benchmarks

```bash
ontosvc bench list                                             # the benchmarks, their settings and licences
ontosvc bench run dialogre --split dev --setting standard      # dev for tuning; test once per frozen configuration
ontosvc bench audit runs/bench-full/dialogre-standard-test-claude.json   # second opinion from the judge model
ontosvc bench report                                           # docs/07-public-benchmarks.md and charts
```

Five public benchmarks run through the same pipeline as the service: DialogRE (relations in dialogue), Re-DocRED (relations in documents), Text2KGBench (ontology-driven triples), LLMs4OL 2025 Task C (taxonomy) and Schema-Guided Dialogue (inducing a schema from conversations and filling it). Data is downloaded on first use and never committed. DialogRE and the WebNLG sentences are licensed for non-commercial research only. Results against published numbers: [docs/07-public-benchmarks.md](07-public-benchmarks.md).

## Running with Claude

```bash
ontosvc eval --backend claude --domain saas_support --split test --budget-usd 15
```

The backend uses Haiku 5.5 for extraction, verification and clustering, Opus 5.5 for merge, hierarchy and curation decisions, and Fable 5.2 as the grounding judge. Override per step with `ONTOSVC_MODEL_<STEP>` and `ONTOSVC_EFFORT_<STEP>`.

Credentials are whatever the SDK finds in the environment, so no key needs to be handed to the service:

| `ONTOSVC_LLM_PROVIDER` | Credential | Also set |
| --- | --- | --- |
| `anthropic` (default) | Workload identity federation service account (`ANTHROPIC_FEDERATION_RULE_ID`, `ANTHROPIC_ORGANIZATION_ID`, `ANTHROPIC_SERVICE_ACCOUNT_ID`, `ANTHROPIC_IDENTITY_TOKEN_FILE`), or `ANTHROPIC_API_KEY` | |
| `vertex` | Google service account through application default credentials | `ONTOSVC_GCP_PROJECT`, `ONTOSVC_LLM_REGION`, model ids per step |
| `bedrock` | AWS IAM role | `ONTOSVC_LLM_REGION`, model ids per step |

Spend is capped. Every call is priced before it is sent at its worst case, and the backend raises `BudgetExceeded` instead of sending a call that could cross `ONTOSVC_BUDGET_USD` (default 10). The running total is kept in `.ontosvc/spend.json` and survives restarts, and responses are cached on disk so a rerun does not pay twice.

## What is here

| Path | What it does |
| --- | --- |
| `src/ontosvc/ingest.py` | Transcript and page parsing, segmentation, Confluence sync |
| `src/ontosvc/files.py`, `uploads.py` | Reading PDF, Word, slides, Markdown, text and HTML; files dropped on the workbench are stored and extracted in the background |
| `src/ontosvc/discovery.py` | Open extraction, canonicalisation, hierarchy, constraints, change sets |
| `src/ontosvc/population.py` | Closed extraction, entity resolution, validation, calibrated commit |
| `src/ontosvc/ontology.py`, `store.py` | Event-sourced ontology, semver, locks, instance graph |
| `src/ontosvc/review.py` | Accept, edit, reject, revert, and the rules learned from them |
| `src/ontosvc/backends/` | `heuristic` (offline, deterministic) and `claude` |
| `src/ontosvc/lab/http/app.py`, `static/` | FastAPI service and review UI |
| `src/ontosvc/agent_tools.py` | MCP tools for agents that consume the ontology |
| `src/ontosvc/db/` | The stores behind `store.py`: embedded SQLite, in-memory snapshots of past points, the `ontosvc.backends` entry point for others (argus-platform registers Postgres), and `scoped.py`, the tenant and namespace wall |
| `src/ontosvc/search/` | Hybrid search (full-text and vector, fused by reciprocal rank) in process, or on an index registered under `ontosvc.search_indexes` (OpenSearch in argus-platform), on both time axes |
| `src/ontosvc/export.py`, `validate.py` | OWL, SHACL, LinkML, JSON Schema, and tier 3 checks |
| `src/ontosvc/evals/` | Gold generator, alignment, metrics, reviewer simulation, gates, report |
| `src/ontosvc/evals/bench/` | Public benchmark loaders, metric adapters, judge audit and report |

