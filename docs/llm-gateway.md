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

- `ARGUS_BUDGET_USD` caps the spend of a run. Calls that belong to no run share a cap of their own, which starts again each calendar month (UTC). A call that would come after the cap is refused.
- The cap is soft. Calls that are under way at the same time do not see each other's cost, so a run can end above it by the cost of all the calls it had under way. When the cost of an answer cannot be written down, the answer is still returned, and the failure is logged and counted.
- A stream that breaks off is paid as well. It is recorded with the tokens the provider had reported. Where it had reported none, Argus estimates them from the text and uses the price of the model that was asked for. For a model that is neither a Claude model nor in `ARGUS_PRICES`, only the tokens are recorded.
- A step that is switched off can never reach a model. The gateway checks this itself.
- Tests never call a model.
- A direct call to the gateway names its own prompt, provider and budget, so it needs the right to manage settings. People who ask questions reach a model only through the steps of Argus.

## When a stream breaks off

The caller gets the text that had arrived, then the error. There is no final answer, so nothing half finished can be taken for one. A broken stream is not tried again.

If you write Go, these are the places that see it:

- **A hook.** `AfterResponse` runs for successful answers only. `AfterBrokenStream` is a separate, optional interface for streams that broke off after they had cost something. The call has its error and its usage, and no response. The spend ledger uses it. `OnError` runs after it, as for every failure.
- **A provider.** Return a `*llmgateway.BrokenStream` with the usage you know of as the error of `Stream`. Do not send a final event for it. Without it the usage is estimated.
- **A plug-in.** Written in Go, it does the same. In another language, add an `argus.llmgateway.v1.Usage` message as a detail of the error.
