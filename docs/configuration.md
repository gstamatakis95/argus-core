# Configuration

Argus runs with one setting: the address of its database. Everything else has a default. It searches in OpenSearch on the same machine unless `search_url` says otherwise.

<picture><source media="(max-width: 1199px)" srcset="diagrams/settings-phone.svg">
<img src="diagrams/settings.svg" alt="Request, namespace, tenant, deployment, built in. The highest layer that sets a value wins."></picture>

This page is about the layer called deployment. [Settings](architecture.md#settings) explains the others. The platform's own settings are in [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/configuration.md).

## Where a value goes

| What | Where |
| --- | --- |
| Secrets, and the address of the database | the environment |
| Everything else | an optional file, `argus.yaml` |
| What changes from run to run, such as `--addr` | a flag, see `argus <command> -h` |

Argus reads all of it once, when it starts. A name that does not exist stops the start, so a typo cannot go unnoticed.

## The environment

| Variable | What it holds |
| --- | --- |
| `ARGUS_DATABASE_URL` | Postgres, for example `postgres://user@host:5432/argus`. Each domain works in its own schema, and `argus migrate` applies every pending migration. Connect directly or through a pooler in session mode: Argus holds locks for the length of a connection, and a pooler in transaction mode breaks them. `memory://` runs without a server and forgets everything when the process ends. |
| `ARGUS_API_TOKEN` | A token for programs you trust with everything. Every request needs it, a [password](people-and-access.md#sign-in) or a [personal token](people-and-access.md#tokens). While `admin` still has the password `admin`, a start with this token makes it the password. Only the health checks, the pages of the workbench and the API docs stay open. |
| `ARGUS_SECRETS_KEY` | 32 bytes in base64 (`openssl rand -base64 32`). The secrets of connected apps, such as a Slack token, are encrypted with it before they are stored. Without it a connection that needs a secret is refused. |
| `ANTHROPIC_API_KEY` | Turns on the provider `anthropic`. |
| `OPENAI_API_KEY` | Turns on the provider `openai`. |

Amazon Bedrock takes its credentials from the AWS default chain, such as an IAM role. Any other key has the name you give it in the file, with `key_env`.

## The file

`argus.yaml` is read from the folder that Argus starts in. `--config <file>` names another one. This is all of it, so copy only the lines you want to change:

```yaml
addr: 127.0.0.1:8080        # where serve and demo listen, --addr wins
files: /var/lib/argus/files # where dropped files wait until they are read (a folder under the temp dir)
prompts: /etc/argus/prompts # a folder with your own version of any prompt, see llm-gateway.md (none)
vocabularies: /etc/argus/vocab # a folder with more standard vocabularies, in the format of the shipped ones (none)
sync_folders: [/srv/documents] # folders of this machine that sync_source may read, see below (none)
read_memory_mb: 3000        # about how much memory reading one file may take, 64 to 3000
search_url: opensearch+http://localhost:9200 # OpenSearch, or memory:// to search inside the process
telemetry: none             # none, log, otlp (OpenTelemetry), or a sink of the host, see telemetry.md

# What every namespace starts with. A tenant, a namespace and a request can override each value.
settings:
  llm:
    off: false              # true: no step ever asks a model
    models:                 # one model for all steps, or one for a single step
      steps:
        extract: {model: claude-haiku-5-5, effort: medium}
  extraction:
    backend: heuristic      # heuristic (rules) or model
    read_valid_time: true   # read from the text when a fact was true
    time_source: backend    # who is believed about that: backend or rules
    gleanings: 1            # extra passes over the same text
    read_new: uploads       # new documents that are read without being asked: uploads, all or none
    discovery_on_upload: true # look for new classes in dropped files first, every fifth time in the last ten
  knowledge:
    resolution: auto        # auto merges strong pairs and suggests the rest, suggest, or off
    contradiction: rules    # rules, model or off
    summaries: template     # template, model or off
  search:
    recipe: default
    embedder: hash          # hash needs no model and compares words, llm asks an embedding model and finds by meaning
    reranker: words         # words, none, diverse, near, model or service
  ask:
    writer: rules           # rules or model
    passages: 10            # passages of the documents that the model reads beside the facts, 0 for none
  review:
    mode: incremental       # incremental (nothing waits for a person) or gated
    commit_threshold: 0.75  # from here on a change is applied without a flag
  uploads:
    max_mb: 50              # the largest file
  align:
    embedder: none
  algorithms:               # see algorithms.md
    resolution: {name: weighted, params: {merge_name: 0.85}}

sign_in:                    # how people come in: with a username and password, see people-and-access.md
  open: false               # true: nobody signs in, and whoever reaches Argus may do everything. Not with plugins
  plugins: [http://127.0.0.1:9100] # providers in other processes. With one, passwords are off (none)
  owners: [ann@example.org] # who owns the first workspace once they sign in, "@example.org" or "*" for more people
  creators: ["@example.org"] # who else may make workspaces
  trust_email: [company]    # providers whose checked addresses say who somebody is that Argus knows already
  public_url: https://argus.example.org # where people open Argus, behind a proxy that changes the host

models:
  budget_usd: 10            # the most one run may spend
  routes:                   # who serves a capability or a step, first choice first
    generate: [anthropic, local]
    embed: [local]
  prices:                   # dollars per million tokens, input and output, over the list prices of Claude
    my-model: [0.5, 1.5]
  limits:                   # how much may be asked in a minute, by all processes on one database together
    - {provider: openrouter, model: openai/gpt-6-luna, requests_per_minute: 20}
    - {provider: anthropic, tokens_per_minute: 400000} # all its models together
    - {requests_per_minute: 100, each_workspace: true} # each workspace for itself, over all models
  providers:                # a key in the environment adds its provider without an entry here
    - kind: anthropic
      url: https://gateway.example # instead of the official address
      key_env: GATEWAY_TOKEN       # the variable with the key, needed when url is set
      bearer: true                 # send the key as a bearer token
    - kind: openai                 # any server that speaks the OpenAI API
      name: local                  # openai and http can have a name of their own, and be there more than once
      url: http://localhost:8000/v1
      models: {fast: my-model, "*": my-model} # what to send instead, "*" is any other model
      embed_model: my-embedder     # settings.llm.models.steps.embed can name another
      max_tokens_field: max_tokens
      no_effort: true              # for servers that refuse reasoning_effort
    - kind: bedrock
      region: eu-central-1
      model_prefix: global.anthropic.
      embed_model: amazon.titan-embed-text-v2:0
      embed_dim: 1024
    - kind: plugin                 # examples/llm-plugin
      url: http://127.0.0.1:9090

rerank:                     # what the reranker service asks. /rerank is added, in the format of Cohere and vLLM
  url: http://localhost:8001
  model: my-reranker
  key_env: RERANK_TOKEN

automations:
  budget_usd: 0.5           # the most the model calls of one run may cost
  private_hosts: false      # true lets web hooks, MCP servers and Confluence sites be on a private network

otlp:                       # where telemetry goes when it is otlp
  url: http://localhost:4318 # OTLP over HTTP, such as a Collector or your monitoring service
  headers_env:              # headers to send along, each with the variable that holds its value
    authorization: OTLP_AUTHORIZATION
```

Every setting of a namespace can stand under `settings`, with the names of [proto/argus/settings/v1](../proto/argus/settings/v1).

A provider with a `url` gets the key that `key_env` names and no other. So the key of your Anthropic or OpenAI account never goes to another server by accident.

### Folders and sites that can be read

People who may add sources can also ask Argus to read a whole folder or a Confluence space (`sync_source`). They can only name a folder that is in `sync_folders`, or one inside it. Without that setting no folder can be read. Links that lead out of the folder are not followed.

Each file becomes a source of its own, named by its path below the folder. Before December 2026 the name was only that of the file. When a file is read again, Argus gives its old source the new name, as long as no other file in the folder has the same file name. If several have it, the old source stays beside the new ones, and you can delete it under **Sources**. A file that cannot be read does not stop the others: the answer lists it under `failed`.

A Confluence site has to be on the public internet with `https://`, unless `automations.private_hosts` is true.

### Where search lives

`search_url` is `opensearch+http://host:9200` or `opensearch+https://user:password@host`. Without it Argus looks for OpenSearch on this machine, where `docker compose up -d opensearch` starts it. With `ARGUS_DATABASE_URL=memory://` search is in memory too.

OpenSearch holds copies only. Postgres keeps everything, and Argus builds the copies again when they are gone. Each database has indexes of its own, so several can use one OpenSearch. `?prefix=` at the end of the address names them by hand. Do that when you copy a database and use both.

`memory://` needs no OpenSearch, also beside Postgres. Then every start builds the search index again, and all of it has to fit in memory.

### One value for one run

`--set path=value` puts one value on top of the file. The value can be a list or a map too:

```bash
argus demo --set settings.extraction.backend=model --set models.budget_usd=2
argus serve --set 'models.routes={generate: [anthropic, bedrock]}'
```

## Stopping

When `argus serve` is told to stop, it takes no new requests and gives open ones up to 8 seconds to end. Then it gives running jobs up to 15 seconds. A job that is still running is tried again later. Together that is at most 23 seconds, which fits the 30 seconds that Kubernetes waits by default (`terminationGracePeriodSeconds`).

## Size of a request

| Request | Largest body |
| --- | --- |
| A file for `/ui/uploads` | `uploads.max_mb` of the namespace |
| `POST /documents` | 4 MB and twice `uploads.max_mb` |
| Any other REST route, `/mcp` | 4 MB |
| A call over a contract | 32 MB a message. For `IngestService` it is 4 MB and twice `uploads.max_mb` of the file when that is more. Larger files go through `Upload`, in chunks. |

## For tests

| Variable | What it does |
| --- | --- |
| `ARGUS_TEST_DATABASE_URL` | A Postgres server where each test makes and drops its own schema. Without it the tests run in memory, and the few that check Postgres itself are skipped. |
| `ARGUS_TEST_OS_URL` | An OpenSearch for the tests of search, such as `opensearch+http://localhost:59201` (`make search`). Without it they are skipped. |
| `ARGUS_UPDATE_CONTRACTS` | `1` records the golden HTTP cases of `contracts/conformance` again after an intended change. |
