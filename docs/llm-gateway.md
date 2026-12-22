# The LLM Gateway

Every call from Argus to a language model goes through one place, the LLM Gateway.

![A step calls the gateway. It checks, picks a model and provider, retries on errors and notes the cost.](diagrams/llm-gateway.svg)

It can do four things: **generate** text (with tools and structured output), **stream** it, **embed** text as vectors, and **decide** between fixed options.

## Choosing a model

Each step has a sensible default. By default Haiku extracts and verifies, Opus decides on merges and hierarchy and grades [answer tests](answer-tests.md), and Fable grades the benchmarks. To change it, from the widest to the narrowest:

1. `ARGUS_MODEL_<STEP>`, `ARGUS_EFFORT_<STEP>` and `ARGUS_PROVIDER_<STEP>` for the whole deployment
2. the settings of a tenant or a namespace
3. `model`, `effort` or `models` on a single request

The narrowest one wins, field by field. A request that sets only the effort keeps the model.

## Choosing a provider

| Provider | What it needs |
| --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` |
| `bedrock` | An AWS role and `ARGUS_BEDROCK_REGION` |
| `openai` | `OPENAI_API_KEY`, or `ARGUS_OPENAI_BASE_URL` for any server that speaks the same API |
| Your own | About 100 lines of Go, or a [plug-in in any language](../examples/llm-plugin/README.md) |

`ARGUS_LLM_ROUTES` lists them in order of preference. If the first fails, the next one is tried.

## Keeping the cost down

- `ARGUS_BUDGET_USD` caps the spend of a run. Calls that belong to no run share a cap of their own. A call that would come after the cap is refused.
- The cap is soft. Calls that are under way at the same time do not see each other's cost, so a run can end slightly above it. When the cost of an answer cannot be written down, the answer is still returned, and the failure is logged and counted.
- A stream that breaks off is paid as well. It is recorded with the tokens the provider had reported, and with an estimate where it had reported none.
- A step that is switched off can never reach a model. The gateway checks this itself.
- Tests never call a model.
