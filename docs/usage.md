# Using argus: commands, API, evaluations, models, code layout

The binary is `argus`. It needs a Postgres database (`ARGUS_DATABASE_URL`) and nothing else. Every setting is in [configuration.md](configuration.md). The hosted, multi-tenant service built on this module is [argus-platform](https://github.com/gstamatakis95/argus-platform).

## Commands

```bash
docker compose up -d postgres
export ARGUS_DATABASE_URL="postgres://argus:argus@localhost:5432/argus?sslmode=disable"

go build -o argus ./cmd/argus     # or a binary from the releases page
argus serve                       # every domain, the API and the workbench on http://127.0.0.1:8080
argus demo                        # the same, with sample data loaded into a fresh database first
argus demo --domain temporal --backdate   # calls that change over time, for the Ask and Timeline screens
argus mcp                         # the agent tools over MCP on standard input and output (also served at /mcp)
argus migrate                     # apply pending migrations and exit (serve does it too)
argus reap                        # return expired job leases, end stale uploads
```

The workbench has no sign-in on one machine: people choose who they are. `ARGUS_ACCESS=members` asks for a personal access token instead. Every row carries a tenant and a namespace, and the workbench switches namespaces from its header.

## The API by task

[![Diagram: from a file to an answer](diagrams/usage/01-api.svg)](diagrams/usage/01-api.d2)

| You want to | Call |
| --- | --- |
| Add a file (PDF, Word, slides, Markdown, HTML, calls) | `curl --data-binary @call.txt "$ARGUS/ui/uploads?name=call.txt"`: it is read and extracted in the background |
| Find schema changes, then extract facts, over every document | `POST /runs/discovery`, then `POST /runs/population` |
| Ask a question | `GET /ask?q=Which plan is Acme on?` |
| Search | `GET /search?q=acme renewal` |
| Export the ontology or the facts | `GET /ontology/export?format=owl` (also `shacl`, `linkml`, `jsonschema`, `json`, `sssom`, `jsonld-context`, `instances`) |
| Check validity | `GET /validate` |
| Match the ontology to schema.org and FIBO | `POST /ui/align/refresh`, then review at `#/standards` |
| Query with SPARQL | `POST /temporal/sparql` with `{"query": "SELECT ..."}` |
| Clone the namespace you are in, now or as it was known at earlier moments | `POST /ui/namespaces/clone` with `{"targets": [{"name": "today"}, {"name": "november", "as_of": "2026-11-30T00:00:00Z"}]}`, then follow `GET /ui/namespaces` |

`contracts/ui-api.openapi.json` lists every route. The same address serves each domain over gRPC and Connect JSON (`proto/`).

Review is a set of corrections on live data, not a gate:

| You want to | Call |
| --- | --- |
| Confirm, edit or remove a schema change that is already live | `POST /changesets/{id}/decisions` |
| Edit the schema directly | `POST /ontology/ops` |
| Confirm, edit or reject a fact from the review items | `POST /review/items/{id}/decision` |
| Tag any fact, entity, class or property | `POST /review/tags`, or `POST /review/tags/bulk` for many |
| Read only what people have confirmed | `GET /assertions?review=ACCEPTED` |

Facts under the confidence threshold are available and get a review item. Only facts that would break validity are held. To hold everything for review instead, set `ARGUS_REVIEW_MODE=gated`.

A clone carries the ontology, sources, facts, reviews and settings of its source with their history up to the chosen moment, and one request makes up to 20 of them. Afterwards the two change apart: deleting or purging a source in one does not touch the other. The team is always today's team, and spend is not carried over.

## The workbench

A web UI for browsing and correcting everything: the ontology as a map, entities and facts with links back to the source text, inline edit, merge and resolve, version history with undo. See [06-workbench.md](06-workbench.md), and for its screens [Ask](16-ask-the-graph.md), [Alerts](17-change-alerts.md), [Standards](19-standards-alignment.md), [Timeline](20-timeline.md), [Learning](21-active-learning.md) and [Reasoner](24-reasoner.md).

![The ontology map](img/workbench/ontology-map.png)

## Evaluations

```bash
argus eval --domain saas_support --split test      # all five tiers and the release gates, a minute, free
argus eval --domain insurance_claims --split holdout
argus eval-knowledge                               # entity resolution, contradictions, summaries
argus eval-temporal --strict                       # both time axes
argus eval-align --strict --known-fail ece         # the standards matcher
argus eval-active --strict --known-fail A4         # the learned review order
argus eval-valid-time --backend heuristic          # valid time read by the rules; by a model without the flag
argus bench list                                   # public benchmarks, their settings and licences
argus bench run dialogre --split dev               # dev for tuning; test once per frozen configuration
argus bench audit runs/bench-full/dialogre-standard-test-model.json   # second opinion from the judge model
```

They work in scratch schemas of the database and drop them. `argus eval` exits 1 when a hard gate fails or when `--baseline` shows a regression. Results so far: [05-evaluation-report.md](05-evaluation-report.md) and [07-public-benchmarks.md](07-public-benchmarks.md). Benchmark data is downloaded on first use and never committed; DialogRE and the WebNLG sentences are licensed for non-commercial research only.

`--backend model` runs `eval`, `eval-temporal` and `bench run` with the configured models, and `--budget-usd` stops a run at that spend. Then stability asks the model afresh for each run, and a stronger model grades a sample of the evidence (`--judge-n`). Answers are kept only for the length of one command, so running it again costs the same again.

## Running with a model

Set `ARGUS_BACKEND=llm` for the whole process, or `extraction.backend` in a namespace's settings, and the credentials of a provider:

| Provider | Credential |
| --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY`, or `ANTHROPIC_AUTH_TOKEN`; `ARGUS_ANTHROPIC_BASE_URL` for a gateway in front of it |
| `bedrock` | an AWS IAM role, with `ARGUS_BEDROCK_REGION` |
| `openai` | `OPENAI_API_KEY`, or `ARGUS_OPENAI_BASE_URL` for any server that speaks the OpenAI API |
| your own | a plug-in that speaks `argus.llm.v1.ProviderService` ([example](../examples/llm-plugin/README.md)) |

By default Haiku 5.5 extracts and verifies, Opus 5.5 decides on merges and hierarchy, and Fable 5.2 grades. Change it per step with `ARGUS_MODEL_<STEP>` and `ARGUS_EFFORT_<STEP>`, per namespace in its settings, or per request ([choosing the model](23-go-port.md#choosing-the-model)). A call is refused once spend has reached `ARGUS_BUDGET_USD` (default 10).

## Code layout

[AGENTS.md](../AGENTS.md) lists the folders and the rules. [23-go-port.md](23-go-port.md) describes the domains and what they share.
