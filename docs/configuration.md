# Configuration

Every setting is an environment variable. This table is interface I6 of [argus-platform doc 24](https://github.com/gstamatakis95/argus-platform/blob/main/docs/24-core-and-platform.md): `tests/test_contracts.py` fails when the code reads an `ONTOSVC_*` variable that is not listed here. The platform's `ARGUS_*` variables are listed in [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/configuration.md). Nothing here holds a secret in the repository: credentials come from the environment the SDKs already read, from Secrets Manager or from Worker secrets.

## Core (`ontosvc`)

| Variable | Default | What it does |
| --- | --- | --- |
| `ONTOSVC_DATABASE_URL` | `sqlite:///ontosvc.db` | The store. A SQLite file or `sqlite://` (memory) in the lab; `postgresql://user@host:5432/db` with the platform installed. |
| `ONTOSVC_TENANT` | `default` | The tenant this process's store is bound to (ontosvc/scope.py). Every row carries it; reads and writes never cross it. |
| `ONTOSVC_NAMESPACE` | `default` | The namespace (one knowledge graph of the tenant) this process's store is bound to. |
| `ONTOSVC_SEARCH_URL` | empty | The search engine. Empty: search runs in process. `opensearch+http://host:9200` (or `opensearch+https://...`) with the platform installed. |
| `ONTOSVC_MEMORY_STORE_URL` | empty | Tests: open every store that would live in memory (`sqlite://`) at this URL instead, in a namespace of its own removed at exit. This is how the whole suite runs on Postgres (interface I2). |
| `ONTOSVC_BACKEND` | `heuristic` | The extraction backend: `heuristic` (rules, no model call) or `claude`. |
| `ONTOSVC_API_TOKEN` | empty | Lab only: an optional bearer token for the HTTP API and the RPCs. The platform does its own auth. |
| `ONTOSVC_ACCESS` | `open` | `open`: people choose who they are; `members`: every request needs a personal access token. |
| `ONTOSVC_COMMIT_THRESHOLD` | `0.75` | Below this confidence a fact is flagged for a look (incremental mode) or held (gated mode). |
| `ONTOSVC_REVIEW_MODE` | `incremental` | `incremental`: agents' output is applied at once and people correct it; `gated`: held for review. |
| `ONTOSVC_STATE_DIR` | `.ontosvc` | Where local state lives (uploads, vocabulary caches). |
| `ONTOSVC_UPLOAD_DIR` | `<state dir>/uploads` | Where a dropped file waits until it is read. |
| `ONTOSVC_UPLOAD_MAX_MB` | `50` | The largest file the workbench accepts. |
| `ONTOSVC_UPLOAD_DISCOVERY` | `1` | Look for new classes and properties in a dropped file before extracting from it. |
| `ONTOSVC_DEMO_ALERTS` | `1` | `ontosvc demo`: seed watches and alerts (0 leaves them out). |
| `ONTOSVC_EMBEDDER` | `hash` | Vectors for hybrid search: `hash`, `hash-<dims>` or `st:<sentence-transformers model>`. |
| `ONTOSVC_ALIGN_EMBEDDER` | `none` | Sentence embeddings for the standards matcher: `none`, `auto` or `m2v:<model2vec model>`. |
| `ONTOSVC_RESOLUTION` | `auto` | Entity resolution: `auto` (merge strong pairs, suggest the rest), `suggest`, `off`. |
| `ONTOSVC_CONTRADICTION` | `rules` | Contradiction handling: `rules`, `model`, `off`. |
| `ONTOSVC_SUMMARIES` | `template` | Entity summaries: `template`, `model`, `off`. |
| `ONTOSVC_TIME_SOURCE` | `backend` | Who sets valid time on extracted facts: `backend` (the model), `rules`, `both`. |
| `ONTOSVC_EXTRACT_VALID_TIME` | `1` | Ask the model for valid time while extracting. |
| `ONTOSVC_DISCOVERY_VIEWS` | `3` | Independent readings that discovery merges by majority vote (1 turns consensus off). |
| `ONTOSVC_ASK_BACKEND` | empty | `claude`: the Ask screen writes answers with Claude even when extraction uses rules. |
| `ONTOSVC_LLM_PROVIDER` | `anthropic` | Where Claude is called: `anthropic`, `bedrock` or `vertex`. |
| `ONTOSVC_LLM_REGION` | empty | Region for Bedrock or Vertex. |
| `ONTOSVC_LLM_BASE_URL` | empty | Send Claude requests to this URL instead of the provider (a gateway in front of it; the platform uses one for per-tenant keys and spend caps). Provider `anthropic` only. |
| `ONTOSVC_GCP_PROJECT` | empty | Project for Vertex. |
| `ONTOSVC_BUDGET_USD` | `10` | Hard cap on model spend per process; calls stop when it is reached. |
| `ONTOSVC_PRICES` | built in | JSON `{"model": [input, output]}` prices per million tokens, for providers with other prices. |
| `ONTOSVC_LLM_WORKERS` | `8` | Parallel extraction calls per run. |
| `ONTOSVC_LLM_MAX_CONCURRENCY` | `8` | Model calls in flight per process. |
| `ONTOSVC_GLEANINGS` | `1` | Extra extraction passes over the same text. |
| `ONTOSVC_MODEL_<STEP>` | per step | The model for one step (for example `ONTOSVC_MODEL_ANSWER`, default `claude-haiku-5-5`). |
| `ONTOSVC_EFFORT_<STEP>` | per step | The effort for one step (for example `ONTOSVC_EFFORT_ANSWER`, default `low`). |
| `ONTOSVC_BENCH_CACHE` | `~/.cache/ontosvc-bench` | Where public benchmark data is downloaded. |
| `ONTOSVC_UPDATE_CONTRACTS` | empty | Tests: `1` rewrites the snapshots in `contracts/` after an intended change. |

## Core in Go (`argus`)

The Go port ([doc 23](23-go-port.md)) reads `ARGUS_<NAME>` and falls back to the old `ONTOSVC_<NAME>` spelling until the Python package is deleted. `internal/kit/config`'s test fails when Go code reads a setting that is not listed here.

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_DATABASE_URL` | none | Postgres, for example `postgres://user@host:5432/argus`. Each domain works in its own schema; the job queue in `argus_ops`. `argus migrate` applies every pending migration. |
| `ARGUS_TEST_DATABASE_URL` | none | Tests: a Postgres server where each test makes and drops its own schema. Tests that need Postgres are skipped without it. |
| `ARGUS_ADDR` | `127.0.0.1:8080` | Where `argus serve` listens (gRPC, gRPC-Web, Connect JSON and the health check on one port). |
| `ARGUS_STATIC_DIR` | empty | `argus serve`: serve the workbench UI from this folder instead of the copy built into the binary (`src/ontosvc/static/app`). |
| `ARGUS_API_TOKEN` | `ONTOSVC_API_TOKEN` | `argus serve`: an optional bearer token for the REST routes under `/ui`. |
| `ARGUS_ACCESS` | `ONTOSVC_ACCESS` | `open` or `members`, as for the lab: what `/ui/team/me` reports and the role of an unknown actor. |
| `ARGUS_BLOB_DIR` | a folder under the temp dir | Where dropped files wait until they are read. |
| `ARGUS_TENANT` | `default` | The tenant of a single-tenant run. |
| `ARGUS_NAMESPACE` | `default` | The namespace of a single-tenant run. |
| `ARGUS_LLM_ROUTES` | empty | Which providers serve each capability or step, first choice first: `generate=anthropic,bedrock;embed=bedrock;judge=anthropic`. A step overrides its capability. |
| `ARGUS_MODEL_<STEP>` | per step ([doc 23](23-go-port.md#choosing-the-model)) | The default model for one step (extract, verify, judge, answer, rerank ...), over the built-in default; a request's own model overrides it. |
| `ARGUS_EFFORT_<STEP>` | per step | The default effort for one step: `low`, `medium`, `high` or `max`. |
| `ARGUS_PROVIDER_<STEP>` | empty | Pin one step to a provider. |
| `ARGUS_LLM_PLUGINS` | empty | Out-of-process providers: plug-in URLs separated by commas. Each serves `argus.llm.v1.ProviderService` and is registered under the name it gives ([example](../examples/llm-plugin/README.md)). |
| `ARGUS_LLM_RETRIES` | `4` | Tries per provider for a transient error (429, 5xx, overload) before the route falls back to its next provider. |
| `ARGUS_LLM_RETRY_BASE` | `1s` | First wait between retries; it doubles each time, unless the upstream sends Retry-After. |
| `ARGUS_LLM_TIMEOUT` | `10m` | Longest a single model request may take, streams included. |
| `ARGUS_BUDGET_USD` | `10` | Spend cap per run, or per scope for calls without a run id; a call's own `budget_usd` overrides it. Spend is kept in the `llm` schema when there is a database, else in memory. |
| `ARGUS_PRICES` | built in | JSON `{"model": [input, output]}` in USD per million tokens, over the built-in Claude list prices. A key matches any model id that contains it. Unknown Claude ids on `anthropic` cost the most expensive price, as in Python; unknown ids elsewhere cost nothing. |
| `ARGUS_ANTHROPIC_API_KEY` | `ANTHROPIC_API_KEY` | Key for the Anthropic Messages API. The `anthropic` provider is registered when a key, a token or a base URL is set. |
| `ARGUS_ANTHROPIC_AUTH_TOKEN` | `ANTHROPIC_AUTH_TOKEN` | Bearer token, used when no key is set. |
| `ARGUS_ANTHROPIC_BASE_URL` | `ARGUS_LLM_BASE_URL`, then `ANTHROPIC_BASE_URL`, then `https://api.anthropic.com` | Send Messages API requests here (a gateway in front of the API). |
| `ARGUS_LLM_BASE_URL` | empty | The old spelling of `ARGUS_ANTHROPIC_BASE_URL`. |
| `ARGUS_ANTHROPIC_VERSION` | `2023-06-01` | The `anthropic-version` header. |
| `ARGUS_ANTHROPIC_MODELS` | empty | Model map, `fast=<id>;strong=<id>;judge=<id>;*=<id>`: aliases and ids to the ids sent. The aliases default to Haiku, Opus and Fable. |
| `ARGUS_ANTHROPIC_FALLBACKS` | `1` | Ask for the server-side refusal fallback on the models Python enables it for (Opus 5.5, Fable 5.2). A request turns it off with the option `fallbacks=off`. |
| `ARGUS_OPENAI_BASE_URL` | `OPENAI_BASE_URL`, then `https://api.openai.com/v1` | Any server that speaks the OpenAI chat completions and embeddings API. The `openai` provider is registered when a base URL or a key is set. |
| `ARGUS_OPENAI_API_KEY` | `OPENAI_API_KEY` | Bearer key for that server. |
| `ARGUS_OPENAI_MODELS` | empty | Model map as for Anthropic; `*=<id>` sends every chat call to one model. |
| `ARGUS_OPENAI_EMBED_MODEL` | `text-embedding-3-small` | Embedding model, used when the request names no embedding model. |
| `ARGUS_OPENAI_MAX_TOKENS_FIELD` | `max_tokens` | The field the output cap is sent in (`max_completion_tokens` for servers that want it). |
| `ARGUS_OPENAI_SEND_EFFORT` | `1` | Send the spec's effort as `reasoning_effort`; `0` for servers that reject it. |
| `ARGUS_BEDROCK_REGION` | empty (`ARGUS_LLM_REGION` when `ARGUS_LLM_PROVIDER=bedrock`) | Region for Amazon Bedrock. The `bedrock` provider is registered when it is set; credentials come from the AWS default chain (an IAM role). |
| `ARGUS_LLM_PROVIDER` | empty | Python's provider switch (`anthropic`, `bedrock`, `vertex`); in Go only `bedrock` matters, to read `ARGUS_LLM_REGION`. |
| `ARGUS_LLM_REGION` | empty | Region for Bedrock, with `ARGUS_LLM_PROVIDER=bedrock`. |
| `ARGUS_BEDROCK_ENDPOINT` | empty | Bedrock runtime endpoint override (a VPC endpoint). |
| `ARGUS_BEDROCK_MODELS` | empty | Model map as for Anthropic, to Bedrock model or inference profile ids. |
| `ARGUS_BEDROCK_MODEL_PREFIX` | `global.anthropic.` | Put before a bare Claude id that the model map does not name. |
| `ARGUS_BEDROCK_EMBED_MODEL` | `amazon.titan-embed-text-v2:0` | Embedding model: Titan Text Embeddings v2 or a `cohere.embed-*` model. |
| `ARGUS_BEDROCK_EMBED_DIM` | `1024` | Titan v2 vector size (256, 512 or 1024). |
| `ARGUS_HASH_DIM` | `1024` | Size of the offline hashing embedder, provider `hash`, which is always registered. |
| `ARGUS_HTTP_LLM_URL` | empty | Base URL of a provider that speaks the generic JSON API of `internal/llm/httpjson` (`/chat`, `/embed`, `/decide`). |
| `ARGUS_HTTP_LLM_NAME` | `http` | Its provider name in routes. |
| `ARGUS_HTTP_LLM_TOKEN` | empty | Its bearer token. |
| `ARGUS_JOBS_WAITING_TTL` | `1h` | `argus reap`: a job still waiting for its upload after this long goes to `dead`. |
| `ARGUS_JOBS_KEEP_DONE_DAYS` | `7` | `argus reap`: finished jobs older than this are deleted. |
| `ARGUS_SETTINGS_TTL` | `5s` | How long a process keeps a namespace's stored settings before reading them again. A Put on the same process is seen at once. |
| `ARGUS_DEMO_ALERTS` | `true` | The alerts demo seed (`alerts.SeedDemo`): seed watches and a few calls that raise alerts; `false` leaves them out. |
| `ARGUS_STATE_DIR` | `.ontosvc` | Local state; more standard vocabularies for alignment are read from its `vocab` folder (gzip JSON, the format of the shipped ones). |

### Namespace settings: the deployment layer

These set the deployment layer of the per-namespace settings ([doc 23](23-go-port.md#settings-per-namespace)). A tenant's or namespace's stored settings override them, and a request's `Argus-Settings` header overrides those. Unset means the built-in default.

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_LLM_OFF` | `false` | `true` turns every model step off: text, vector and graph search and the rule-based passes still run. |
| `ARGUS_BACKEND` | `heuristic` | Extraction backend: `heuristic` (no model) or `llm`. |
| `ARGUS_EXTRACT_VALID_TIME` | `true` | Read valid time from the text during extraction. |
| `ARGUS_TIME_SOURCE` | `backend` | Who is believed on valid time: the backend or the date rules. |
| `ARGUS_GLEANINGS` | `1` | Extra extraction passes over the same text. |
| `ARGUS_UPLOAD_DISCOVERY` | `true` | Look for new classes and properties in a dropped file before extracting from it. |
| `ARGUS_RESOLUTION` | `auto` | Entity resolution after population: `auto` (merge strong pairs, suggest the rest), `suggest` (only suggest) or `off`. |
| `ARGUS_CONTRADICTION` | `rules` | Contradiction handling: `rules` (wording rules only), `model` (also ask the model about pairs whose wording signals a change, step `contradict`) or `off`. |
| `ARGUS_SUMMARIES` | `template` | Entity summaries: `template`, `model` (written by the model, step `summarize`; uncited sentences are dropped) or `off`. |
| `ARGUS_SEARCH_RECIPE` | `default` | The search recipe a namespace uses unless a request names another. |
| `ARGUS_EMBEDDER` | `hash` | The embedder for vector search (`hash` needs no model). |
| `ARGUS_REVIEW_MODE` | `incremental` | `incremental` (nothing waits for a person) or `gated`. |
| `ARGUS_COMMIT_THRESHOLD` | `0.75` | Confidence at or above which an agent's change is applied without a flag. |
| `ARGUS_UPLOAD_MAX_MB` | `50` | The largest file the workbench accepts. |
| `ARGUS_ALIGN_EMBEDDER` | `none` | Embedder for standards alignment; `none` keeps it lexical (`auto` falls back to it; the Go build has no sentence embedder, so `m2v:` and `st:` models are refused). |

## Telemetry (opt-in, both packages)

Core alone: off unless `ARGUS_TELEMETRY` names a sink. The platform: every integration on by default (George, 21 December 2026); `ARGUS_TELEMETRY=none` turns it off. How it works: [doc 27](https://github.com/gstamatakis95/argus-platform/blob/main/docs/27-observability.md).

| Variable | Default | What it does |
| --- | --- | --- |
| `ARGUS_TELEMETRY` | `none` for core alone, `datadog` with the platform installed | The sink of core's telemetry port (`none` opts out anywhere): `none` (also `off`), `log` (JSON lines on the `argus.telemetry` logger), `memory` (tests), `datadog` (needs `pip install ontoplatform[datadog]`). A sink that cannot start leaves telemetry off with one warning. |
| `ARGUS_DD_MODE` | `auto` | `agent` (an Agent at `DD_AGENT_HOST` or `DD_TRACE_AGENT_URL`: APM, profiler, DogStatsD), `agentless` (straight to the Datadog API with `DD_API_KEY`: metrics, logs, LLM Observability, no APM traces), `auto` (agentless when there is a key and no Agent address). |
| `ARGUS_DD_LLMOBS` | `1` | LLM Observability (ml app `DD_LLMOBS_ML_APP`, default `argus`). |
| `ARGUS_DD_LOGS` | `1` | JSON logs on stdout with trace ids; agentless also posts them to the logs intake. |
| `ARGUS_DD_PROFILING` | `1` | The continuous profiler (agent mode only). |
| `ARGUS_DD_GAUGE_INTERVAL_S` | `60` | How often the knowledge base gauges (`argus.kb.*`) are sampled. |
| `ARGUS_RUM_APPLICATION_ID` | none | With `ARGUS_RUM_CLIENT_TOKEN`: Real User Monitoring and Session Replay in the workbench (typed input masked). Both are public by design; the datadog Terraform stack outputs them. |
| `ARGUS_RUM_CLIENT_TOKEN` | none | See above. |
| `ARGUS_RUM_SITE` | `datadoghq.eu` | Datadog site of the browser SDK. |
| `ARGUS_RUM_REPLAY_RATE` | `100` | Percent of RUM sessions with Session Replay. |

Datadog's own variables are read by ddtrace, the `datadog` client and the Agent: `DD_API_KEY` (agentless only, from Secrets Manager or 1Password, never committed), `DD_SITE` (default `datadoghq.eu`), `DD_ENV` (default `ARGUS_ENV`), `DD_SERVICE` (default `argus-api`), `DD_VERSION`, `DD_AGENT_HOST`, `DD_DOGSTATSD_PORT`, `DD_TRACE_ENABLED`, `DD_LLMOBS_ML_APP`.
