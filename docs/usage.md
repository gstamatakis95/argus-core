# Usage

The binary is `argus`. It needs a Postgres database (`ARGUS_DATABASE_URL`) and OpenSearch, and `docker compose` starts both. For a quick try, `memory://` in place of the database keeps everything in the process, search too.

<picture><source media="(max-width: 1199px)" srcset="diagrams/on-one-machine-phone.svg">
<img src="diagrams/on-one-machine.svg" alt="Argus writes to Postgres, which keeps everything, and copies what is searched to OpenSearch, which can be built again."></picture>

 Every setting is in [configuration.md](configuration.md). The hosted, multi-tenant service built on this module is [argus-platform](https://github.com/gstamatakis95/argus-platform).

## Commands

```bash
docker compose up -d postgres opensearch
export ARGUS_DATABASE_URL="postgres://argus:argus@localhost:5432/argus?sslmode=disable"

go build -o argus ./cmd/argus     # or a binary from the releases page
argus serve                       # every domain, the API and the workbench on http://127.0.0.1:8080
argus demo                        # the same, with sample data loaded into a fresh database first
argus demo --team                 # its five invented people become members, to try working as several
argus demo --domain temporal --backdate   # calls that change over time, for the Ask and Timeline screens
argus load entries.jsonl          # many dated entries at once, see entries.md
argus mcp                         # the agent tools over MCP on standard input and output (also served at /mcp)
argus migrate                     # apply pending migrations and exit (serve does it too)
argus access password             # a lost password: admin signs in with admin again
argus version                     # print the version
```

Sign in as `admin` with the password `admin`, and [change it](people-and-access.md#sign-in) before others can reach your Argus. A script sends the same with `curl -u admin:admin`. An agent gets a token of its own and sends it as `Authorization: Bearer` to `/mcp`. It can do [whatever a person can](agents.md), as far as its role allows, and that guide has the lines to paste into Claude, Cursor and Codex. A role holds in the whole workspace or in [one namespace](people-and-access.md), and a call works in the namespace of its `Argus-Namespace` header. When `argus serve` is told to stop, it lets open requests and then running jobs finish, for up to [23 seconds together](configuration.md#stopping). While it runs it clears its queue once an hour: finished jobs go after a week, and an upload that never came is given up after a day. Every row carries a tenant and a namespace, and the workbench switches namespaces from its header.

## Ways in

<picture><source media="(max-width: 1199px)" srcset="diagrams/ways-in-phone.svg">
<img src="diagrams/ways-in.svg" alt="A person uses the workbench, an agent MCP, a program REST and gRPC, an exact question SPARQL, another system the exports. All see the same live data."></picture>

## The API by task

| You want to | Call |
| --- | --- |
| Add a file (PDF, Word, slides, Markdown, HTML, calls) | `curl -u admin:admin --data-binary @call.txt "$ARGUS/ui/uploads?name=call.txt"`: it is read and extracted in the background |
| Find schema changes, then extract facts, over every document | `POST /runs/discovery`, then `POST /runs/population` |
| Ask a question | `GET /ask?q=Which plan is Acme on?` |
| Search | `GET /search?q=acme renewal` |
| Export the ontology or the facts | `GET /ontology/export?format=owl` (also `shacl`, `linkml`, `jsonschema`, `json`, `sssom`, `jsonld-context`, `instances`) |
| Check validity | `GET /validate` |
| Match the ontology to schema.org and FIBO | `POST /ui/align/refresh`, then review at `#/standards` |
| Query with SPARQL | `POST /temporal/sparql` with `{"query": "SELECT ..."}` |
| Load a [sample](samples.md) to look around in | `POST /ui/samples` with `{"id": "artemis"}`, then follow `GET /ui/samples` |
| Clone the namespace you are in, now or as it was known at earlier moments | `POST /ui/namespaces/clone` with `{"targets": [{"name": "today"}, {"name": "november", "as_of": "2026-11-30T00:00:00Z"}]}`, then follow `GET /ui/namespaces` |

`contracts/ui-api.openapi.json` lists every route. The same address serves each domain over gRPC and Connect JSON (`proto/`).

Review is a set of corrections on live data, not a gate:

| You want to | Call |
| --- | --- |
| Confirm, edit or remove a schema change that is already live | `POST /changesets/{id}/decisions` |
| Edit the schema directly | `POST /ontology/ops` |
| Confirm, edit or reject a fact from the review items | `POST /review/items/{id}/decision` |
| Read what agents suggest | `GET /review/suggestions` |
| Accept or reject a suggestion | `POST /review/suggestions/{id}/decision` |
| Tag any fact, entity, class or property | `POST /review/tags`, or `POST /review/tags/bulk` for many |
| Read only what people have confirmed | `GET /assertions?review=ACCEPTED` |

`GET /assertions` and `GET /entities` answer with 200 rows, or as many as `limit` asks for, up to 500. `offset` leads to the next ones.

A person can write names of up to 300 characters and values of up to 10,000. A class or property that was retired takes nothing new. An error on the server is answered with 500 and the id of the request (`X-Request-Id`), and the log says under that id what went wrong. 503 means that the same request may work in a moment.

Facts under the confidence threshold are available and get a review item. Only facts that would break validity are held. To hold everything for review instead, set `review.mode` to `gated`.

What a clone holds, and what deleting means for it, is in [Cloning a namespace](cloning.md).

## Benchmarks

```bash
make bench          # the quick suites against the committed results, about 5 seconds
make bench-full     # every offline suite and gate, about a minute
make bench-model    # the same scores with a real model reading, at most BUDGET=1 dollars
```

They need Go and nothing else, and call no model unless you ask. [benchmarks/README.md](../benchmarks/README.md) explains the suites, the output and the public benchmarks. The results so far are in [quality](quality.md).

## Running with a model

Nothing here is needed to use Argus. [Without a model](without-a-model.md) shows what runs instead.

Set `extraction.backend` to `model`, in the settings of a namespace or for the whole process with `--set settings.extraction.backend=model`, and give one provider its credentials, for example `ANTHROPIC_API_KEY`. [The LLM Gateway](llm-gateway.md) lists the providers and shows how to pick a model.

A call is refused once spend has reached `models.budget_usd`, which is 10 dollars unless you change it.
