# Configuration

Every setting is an environment variable, `ARGUS_<NAME>`. A test in `internal/kit/config` fails when the code reads one that is not listed here. The platform's own settings are listed in [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/configuration.md). Nothing here holds a secret in the repository: credentials come from the environment. The `ONTOSVC_*` spelling of the Python version is no longer read.

<picture><source media="(max-width: 1199px)" srcset="diagrams/settings-phone.svg">
<img src="diagrams/settings.svg" alt="Request, namespace, tenant, deployment, built in. The highest layer that sets a value wins."></picture>

The variables on this page are the layer called deployment. [Settings](architecture.md#settings) explains the others.

## Core

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_DATABASE_URL` | none | Postgres, for example `postgres://user@host:5432/argus`. Each domain works in its own schema, the job queue in `argus_ops`. `argus migrate` applies every pending migration. `memory://` runs without a server and keeps everything in the process, for trying Argus out and for fast local loops. It is gone when the process ends. |
| `ARGUS_TEST_DATABASE_URL` | none | Tests: a Postgres server where each test makes and drops its own schema. Without it the tests run on the in-memory database, and the few that check Postgres itself are skipped. |
| `ARGUS_ADDR` | `127.0.0.1:8080` | Where `argus serve` listens (gRPC, gRPC-Web, Connect JSON and the health check on one port). |
| `ARGUS_STATIC_DIR` | empty | `argus serve`: serve the workbench UI from this folder instead of the copy built into the binary (`workbench/app`). |
| `ARGUS_API_TOKEN` | empty | `argus serve`: a token for programs you trust with everything. Once it is set, every request needs it or a [personal token](people-and-access.md#tokens). Only the health checks, the pages of the workbench and the API docs stay open. |
| `ARGUS_ACCESS` | `open` | `open`: people choose who they are. `members`: every request needs a [personal token](people-and-access.md#who-has-to-say-who-they-are), `/mcp` included. |
| `ARGUS_IDENTITY_PLUGINS` | empty | [Identity providers](identity-providers.md) in another process: their addresses, with spaces or commas between them. Each serves `argus.identity.v1.ProviderService`. |
| `ARGUS_IDENTITY_TRUST_EMAIL` | empty | The names of the providers whose checked e-mail addresses say who somebody is that Argus knows already. |
| `ARGUS_ACCESS_OWNERS` | empty | Who owns the workspace `default` once they sign in, while nobody else does: addresses, `@example.org` for a whole domain, or `*`. |
| `ARGUS_ACCESS_CREATORS` | empty | Who may make workspaces besides the owners of `default`, written the same way. |
| `ARGUS_PUBLIC_URL` | from the request | The address people open Argus at, which a provider sends them back to. Set it behind a proxy that changes the host. |
| `ARGUS_SESSION_FOR` | `12h` | How long somebody who signed in with a browser stays signed in. |
| `ARGUS_BLOB_DIR` | a folder under the temp dir | Where dropped files wait until they are read. |
| `ARGUS_TENANT` | `default` | The tenant of a single-tenant run. |
| `ARGUS_NAMESPACE` | `default` | The namespace of a single-tenant run. |
| `ARGUS_ONTOLOGY_CACHE_ELEMENTS` | `100000` | How many classes and properties a process keeps in memory over all namespaces, so that reads need not load them ([ontology versions](ontology-versions.md)). The least recently used go first. |
| `ARGUS_LLM_ROUTES` | empty | Which providers serve each capability or step, first choice first: `generate=anthropic,bedrock embed=bedrock judge=anthropic`, with a space between entries. A step overrides its capability. |
| `ARGUS_MODEL_<STEP>` | per step ([choosing a model](llm-gateway.md#choosing-a-model)) | The default model for one step (extract, verify, judge, answer, rerank ...), over the built-in default. A request's own model overrides it. |
| `ARGUS_EFFORT_<STEP>` | per step | The default effort for one step: `low`, `medium`, `high` or `max`. |
| `ARGUS_PROVIDER_<STEP>` | empty | Pin one step to a provider. |
| `ARGUS_LLM_PLUGINS` | empty | Out-of-process providers: plug-in URLs separated by commas. Each serves `argus.llmgateway.v1.ProviderService` and is registered under the name it gives ([example](../examples/llm-plugin/README.md)). |
| `ARGUS_LLM_RETRIES` | `4` | Tries per provider for a transient error (429, 5xx, overload) before the route falls back to its next provider. At most 4. |
| `ARGUS_LLM_RETRY_BASE` | `1s` | First wait between retries. It doubles each time, unless the upstream sends Retry-After. |
| `ARGUS_LLM_TIMEOUT` | `10m` | Longest a single model request may take, streams included. |
| `ARGUS_BUDGET_USD` | `10` | Spend cap per run. The calls of a scope that name no run share one cap of their own: only calls without a run id count toward it, what runs spend does not, and it starts again each calendar month (UTC). The spend report of a scope still adds up every call. A call's own `budget_usd` overrides the cap. A call that could pass the cap is not made, see [the gateway guide](llm-gateway.md#how-the-cap-holds). Spend is kept in the `llm` schema when there is a database, else in memory. |
| `ARGUS_PRICES` | built in | JSON `{"model": [input, output]}` in USD per million tokens, over the built-in Claude list prices. A key matches any model id that contains it. Unknown Claude ids on `anthropic` cost the most expensive price. Unknown ids elsewhere cost nothing, so the budget cannot hold them back. |
| `ARGUS_ANTHROPIC_API_KEY` | `ANTHROPIC_API_KEY` | Key for the Anthropic Messages API. The `anthropic` provider is registered when a key, a token or a base URL is set. |
| `ARGUS_ANTHROPIC_AUTH_TOKEN` | `ANTHROPIC_AUTH_TOKEN` | Bearer token, used when no key is set. |
| `ARGUS_ANTHROPIC_BASE_URL` | `ARGUS_LLM_BASE_URL`, then `ANTHROPIC_BASE_URL` when there is a credential, then `https://api.anthropic.com` | Send Messages API requests here (a gateway in front of the API). |
| `ARGUS_LLM_BASE_URL` | empty | The old spelling of `ARGUS_ANTHROPIC_BASE_URL`. |
| `ARGUS_ANTHROPIC_VERSION` | `2023-06-01` | The `anthropic-version` header. |
| `ARGUS_ANTHROPIC_MODELS` | empty | Model map, `fast=<id> strong=<id> judge=<id> *=<id>`, with a space between entries: aliases and ids to the ids sent. The aliases default to Haiku, Opus and Fable. |
| `ARGUS_ANTHROPIC_FALLBACKS` | `1` | Ask for the server-side refusal fallback on the models that support it (Opus 5.5, Fable 5.2). A request turns it off with the option `fallbacks=off`. |
| `ARGUS_OPENAI_BASE_URL` | `OPENAI_BASE_URL`, then `https://api.openai.com/v1` | Any server that speaks the OpenAI chat completions and embeddings API. The `openai` provider is registered when a base URL or a key is set. |
| `ARGUS_OPENAI_API_KEY` | `OPENAI_API_KEY` | Bearer key for that server. |
| `ARGUS_OPENAI_MODELS` | empty | Model map as for Anthropic, `*=<id>` sends every chat call to one model. |
| `ARGUS_OPENAI_EMBED_MODEL` | `text-embedding-3-small` | Embedding model, used when the request names no embedding model. |
| `ARGUS_OPENAI_MAX_TOKENS_FIELD` | `max_tokens` | The field the output cap is sent in (`max_completion_tokens` for servers that want it). |
| `ARGUS_OPENAI_SEND_EFFORT` | `1` | Send the spec's effort as `reasoning_effort`, `0` for servers that reject it. |
| `ARGUS_BEDROCK_REGION` | empty (`ARGUS_LLM_REGION` when `ARGUS_LLM_PROVIDER=bedrock`) | Region for Amazon Bedrock. The `bedrock` provider is registered when it is set. Credentials come from the AWS default chain (an IAM role). |
| `ARGUS_LLM_PROVIDER` | empty | `bedrock` makes `ARGUS_LLM_REGION` the Bedrock region. |
| `ARGUS_LLM_REGION` | empty | Region for Bedrock, with `ARGUS_LLM_PROVIDER=bedrock`. |
| `ARGUS_BEDROCK_ENDPOINT` | empty | Bedrock runtime endpoint override (a VPC endpoint). |
| `ARGUS_BEDROCK_MODELS` | empty | Model map as for Anthropic, to Bedrock model or inference profile ids. |
| `ARGUS_BEDROCK_MODEL_PREFIX` | `global.anthropic.` | Put before a bare Claude id that the model map does not name. |
| `ARGUS_BEDROCK_EMBED_MODEL` | `amazon.titan-embed-text-v2:0` | Embedding model: Titan Text Embeddings v2 or a `cohere.embed-*` model. |
| `ARGUS_BEDROCK_EMBED_DIM` | `1024` | Titan v2 vector size (256, 512 or 1024). |
| `ARGUS_HASH_DIM` | `1024` | Size of the offline hashing embedder, provider `hash`, which is always registered. |
| `ARGUS_HTTP_LLM_URL` | empty | Base URL of a provider that speaks the generic JSON API of `internal/llmgateway/httpjson` (`/chat`, `/embed`, `/decide`). |
| `ARGUS_HTTP_LLM_NAME` | `http` | Its provider name in routes. |
| `ARGUS_HTTP_LLM_TOKEN` | empty | Its bearer token. |
| `ARGUS_JOBS_WAITING_TTL` | `1h` | `argus reap`: a job still waiting for its upload after this long goes to `dead`. |
| `ARGUS_JOBS_KEEP_DONE_DAYS` | `7` | `argus reap`: finished jobs older than this are deleted. |
| `ARGUS_SETTINGS_TTL` | `5s` | How long a process keeps a namespace's stored settings before reading them again. A Put on the same process is seen at once. If they cannot be read, the last ones read stay in use, and a namespace whose settings were never read gets no model calls. Its searches fail and its reading, rule and answer test jobs are tried again until the settings can be read. |
| `ARGUS_SECRETS_KEY` | empty | 32 bytes in base64 (`openssl rand -base64 32`). The secrets of connected apps, such as a Slack token, are encrypted with it before they are stored. Without it a connection that needs a secret is refused. |
| `ARGUS_RULES_PER_HOUR` | `500` | [Automations](automations.md): how many runs one rule may start within an hour. A rule that starts more is paused. |
| `ARGUS_RULES_KEEP_DAYS` | `90` | How long finished runs of a rule are kept. |
| `ARGUS_RULES_BUDGET_USD` | `0.5` | The most that the model calls of one run may cost. |
| `ARGUS_RULES_PRIVATE_HOSTS` | `false` | `true` lets web hooks and MCP servers be on a private network. Without it an address inside is refused, so that nobody can reach internal services through a rule. |
| `ARGUS_DEMO_ALERTS` | `true` | The alerts demo seed (`alerts.SeedDemo`): seed watches and a few calls that raise alerts. `false` leaves them out. |
| `ARGUS_STATE_DIR` | `.argus` | Local state. More standard vocabularies for alignment are read from its `vocab` folder (gzip JSON, the format of the shipped ones). |
| `ARGUS_BENCH_CACHE` | `~/.cache/argus-bench` | Where public benchmark data is downloaded. |
| `ARGUS_UPDATE_CONTRACTS` | empty | Tests: `1` records the golden HTTP cases of `contracts/conformance` again after an intended change. |

### Stopping

When `argus serve` is told to stop, it takes no new requests and gives open ones up to 8 seconds to end. Then it gives running jobs up to 15 seconds. A job that is still running is tried again later. Together that is at most 23 seconds, which fits the 30 seconds that Kubernetes waits by default (`terminationGracePeriodSeconds`).

### Size of a request

| Request | Largest body |
| --- | --- |
| A file for `/ui/uploads` | `uploads.max_mb` of the namespace |
| `POST /documents` | 4 MB and twice `uploads.max_mb` |
| Any other REST route, `/mcp` | 4 MB |
| A call over a contract | 32 MB a message. For `IngestService` it is 4 MB and twice `ARGUS_UPLOAD_MAX_MB` when that is more. Larger files go through `Upload`, in chunks. |

### Namespace settings: the deployment layer

These set the deployment layer of the per-namespace settings ([settings](architecture.md#settings)). A tenant's or namespace's stored settings override them, and a request's `Argus-Settings` header overrides those where the caller [may](architecture.md#settings). Unset means the built-in default.

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_LLM_OFF` | `false` | `true` turns every model step off: text, vector and graph search and the rule-based passes still run. |
| `ARGUS_BACKEND` | `heuristic` | Extraction backend: `heuristic` (rules, no model call) or `llm` (the configured models, `model` and `claude` mean the same). |
| `ARGUS_ALGORITHMS` | empty | Which algorithm each step runs and its parameters, for example `resolution=weighted:merge_name=0.9,suggest=0.5`. A name or parameter that does not exist stops the start. See [algorithms](algorithms.md). |
| `ARGUS_EXTRACT_VALID_TIME` | `true` | Read valid time from the text during extraction. |
| `ARGUS_TIME_SOURCE` | `backend` | Who is believed on valid time: the backend or the date rules. |
| `ARGUS_GLEANINGS` | `1` | Extra extraction passes over the same text. |
| `ARGUS_READ_NEW` | `uploads` | Which new documents facts are read from without being asked: `uploads` (files people drop), `all` or `none`. |
| `ARGUS_UPLOAD_DISCOVERY` | `true` | Look for new classes and properties in a dropped file before extracting from it. |
| `ARGUS_RESOLUTION` | `auto` | Entity resolution after population: `auto` (merge strong pairs, suggest the rest), `suggest` (only suggest) or `off`. |
| `ARGUS_CONTRADICTION` | `rules` | Contradiction handling: `rules` (wording rules only), `model` (also ask the model about pairs whose wording signals a change, step `contradict`) or `off`. |
| `ARGUS_SUMMARIES` | `template` | Entity summaries: `template`, `model` (written by the model, step `summarize`, uncited sentences are dropped) or `off`. |
| `ARGUS_SEARCH_RECIPE` | `default` | The search recipe a namespace uses unless a request names another. |
| `ARGUS_RERANKER` | `words` | What orders the results of a search: `words`, `none`, `diverse`, `near`, `model` or `service`. See [algorithms](algorithms.md). |
| `ARGUS_RERANK_URL` | empty | The address of the rerank service that `service` asks. `/rerank` is added to it, and the call has the format of Cohere, which vLLM answers too. |
| `ARGUS_RERANK_MODEL` | empty | The model the rerank service should use. |
| `ARGUS_RERANK_TOKEN` | empty | The bearer token of the rerank service. |
| `ARGUS_EMBEDDER` | `hash` | The embedder for vector search (`hash` needs no model). |
| `ARGUS_REVIEW_MODE` | `incremental` | `incremental` (nothing waits for a person) or `gated`. |
| `ARGUS_COMMIT_THRESHOLD` | `0.75` | Confidence at or above which an agent's change is applied without a flag. |
| `ARGUS_UPLOAD_MAX_MB` | `50` | The largest file the workbench accepts. A stored setting can raise it for a namespace. The `Argus-Settings` header of a request can only lower it. |
| `ARGUS_READ_MEMORY_MB` | `3000` | About how much memory reading one file may take, from 64 to 3000. A file that would take more is refused with a reason. The default reads a web page of 40 MB with one long table. Set about half of the memory of a process that has less than 6 GB. Of the files that take much memory a process reads one at a time. Not a namespace setting. |
| `ARGUS_ALIGN_EMBEDDER` | `none` | Embedder for standards alignment. `none` keeps it lexical (`auto` falls back to it, the Go build has no sentence embedder, so `m2v:` and `st:` models are refused). |

## Telemetry (opt-in)

Core alone: off unless `ARGUS_TELEMETRY` names a sink. In argus-platform every integration is on by default. `ARGUS_TELEMETRY=none` turns it off. How it works: [observability](https://github.com/gstamatakis95/argus-platform/blob/main/docs/observability.md).

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_TELEMETRY` | `none` for core alone, `datadog` in argus-platform | The sink of core's telemetry port (`none` opts out anywhere): `none` (also `off`), `log` (JSON lines in the log), `memory` (tests), `datadog` (argus-platform only). A sink that cannot start leaves telemetry off with one warning. |
| `ARGUS_DD_MODE` | `auto` | `agent` (an Agent at `DD_AGENT_HOST` or `DD_TRACE_AGENT_URL`: APM, profiler, DogStatsD), `agentless` (straight to the Datadog API with `DD_API_KEY`: metrics, logs, LLM Observability, no APM traces), `auto` (agentless when there is a key and no Agent address). |
| `ARGUS_DD_LLMOBS` | `1` | LLM Observability (ml app `DD_LLMOBS_ML_APP`, default `argus`). |
| `ARGUS_DD_LOGS` | `1` | JSON logs on stdout with trace ids, agentless also posts them to the logs intake. |
| `ARGUS_DD_PROFILING` | `1` | The continuous profiler (agent mode only). |
| `ARGUS_DD_GAUGE_INTERVAL_S` | `60` | How often the knowledge base gauges (`argus.kb.*`) are sampled. |
| `ARGUS_RUM_APPLICATION_ID` | none | With `ARGUS_RUM_CLIENT_TOKEN`: Real User Monitoring and Session Replay in the workbench (typed input masked). Both are public by design, the datadog Terraform stack outputs them. |
| `ARGUS_RUM_CLIENT_TOKEN` | none | See above. |
| `ARGUS_RUM_SITE` | `datadoghq.eu` | Datadog site of the browser SDK. |
| `ARGUS_RUM_REPLAY_RATE` | `100` | Percent of RUM sessions with Session Replay. |

Datadog's own variables are read by its libraries and the Agent, in argus-platform: `DD_API_KEY` (agentless only, from Secrets Manager or 1Password, never committed), `DD_SITE` (default `datadoghq.eu`), `DD_ENV` (default `ARGUS_ENV`), `DD_SERVICE` (default `argus-api`), `DD_VERSION`, `DD_AGENT_HOST`, `DD_DOGSTATSD_PORT`, `DD_TRACE_ENABLED`, `DD_LLMOBS_ML_APP`.
