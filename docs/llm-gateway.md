# The LLM Gateway

Every call from Argus to a language model goes through one place, the LLM Gateway.

<picture><source media="(max-width: 1199px)" srcset="diagrams/llm-gateway-phone.svg">
<img src="diagrams/llm-gateway.svg" alt="A step calls the gateway. It checks, picks a model and provider, retries on errors and notes the cost."></picture>

It can do four things: **generate** text (with tools and structured output), **stream** it, **embed** text as vectors, and **decide** between fixed options.

## Choosing a model

Each step has a sensible default. By default Haiku extracts and verifies, Opus decides on merges and hierarchy and grades [answer tests](answer-tests.md), and Fable grades the benchmarks. To change it, from the widest to the narrowest:

1. `ARGUS_MODEL_<STEP>`, `ARGUS_EFFORT_<STEP>` and `ARGUS_PROVIDER_<STEP>` for the whole deployment
2. the settings of a tenant or a namespace
3. `model`, `effort` or `models` on a single request

The narrowest one wins, field by field. A request that sets only the effort keeps the model.

Models differ in how long they think. When extraction or discovery gets an answer that was cut off, it asks once more with four times the room.

## Choosing a provider

| Provider | What it needs |
| --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` |
| `bedrock` | An AWS role and `ARGUS_BEDROCK_REGION` |
| `openai` | `OPENAI_API_KEY`, or `ARGUS_OPENAI_BASE_URL` for any server that speaks the same API |
| Your own | About 100 lines of Go, or a [plug-in in any language](../examples/llm-plugin/README.md) |

`ARGUS_LLM_ROUTES` lists them in order of preference. If the first fails, the next one is tried.

### OpenRouter

[OpenRouter](https://openrouter.ai) serves the models of many companies with one key. It speaks the same API as OpenAI, so it runs behind the `openai` provider:

```bash
export ARGUS_BACKEND=llm
export ARGUS_LLM_ROUTES="generate=openai decide=openai"
export ARGUS_OPENAI_BASE_URL=https://openrouter.ai/api/v1
export ARGUS_OPENAI_API_KEY=...                            # from your secret store
export ARGUS_OPENAI_MODELS="*=anthropic/claude-haiku-5.5"   # every step
```

Models have the names of OpenRouter's [list](https://openrouter.ai/models). To give one step another model, name it for that step and add it to the map, so that the `*` does not replace it:

```bash
export ARGUS_MODEL_CURATE=anthropic/claude-opus-5.6
export ARGUS_OPENAI_MODELS="*=anthropic/claude-haiku-5.5 anthropic/claude-opus-5.6=anthropic/claude-opus-5.6"
```

OpenRouter and OpenAI itself cannot be used next to each other this way, because both are the `openai` provider.

OpenRouter reports what each call cost, and that is what Argus records. New accounts may ask some models only 20 times a minute. A refused call is tried again after a pause.

## Keeping the cost down

- `ARGUS_BUDGET_USD` caps the spend of a run. Calls that belong to no run share a cap of their own, which starts again each calendar month (UTC).
- Calls that run at the same time cannot pass the cap together, also when they run in different processes on one database. Before a call is made, Argus sets aside the most it can cost: the prompt, and an answer as long as the call allows. When the call ends, its real cost takes the place of that sum. [How the cap holds](#how-the-cap-holds) has the details.
- When the cost of an answer cannot be written down, the answer is still returned, and the failure is logged and counted.
- A stream that breaks off is paid as well. It is recorded with the tokens the provider had reported. Where it had reported none, Argus estimates them from the text and uses the price of the model that was asked for. For a model that is neither a Claude model nor in `ARGUS_PRICES`, only the tokens are recorded.
- A step that is switched off can never reach a model. The gateway checks this itself.
- Tests never call a model.
- A direct call to the gateway names its own prompt, provider and budget, so it needs the right to manage settings. People who ask questions reach a model only through the steps of Argus.

## How the cap holds

<picture><source media="(max-width: 1199px)" srcset="diagrams/budget-phone.svg">
<img src="diagrams/budget.svg" alt="Of a cap of 10 dollars, 6 are spent and 2 set aside. A call of at most 1 dollar is made, one of 3 waits, one of 5 is refused."></picture>

| When a call starts | What happens |
| --- | --- |
| It fits next to what was spent and what is set aside | Its share is set aside, and the call is made. |
| It would fit if the calls under way were not there | It waits for them, up to two minutes. Most calls cost less than was set aside, so it usually gets its turn. |
| It does not fit even alone | It is refused, and the error says what was spent and what the call could cost. |

A run therefore ends a little below its cap: the last call that could have passed it is not made. A cap smaller than what one call can cost lets no call through. Lower the call's longest answer (`max_tokens`) or raise the cap.

Three things to know:

- **Prices.** The cap can only count what has a price. A model that is neither a Claude model nor in `ARGUS_PRICES` counts for nothing before its call. If its provider reports a cost, that cost counts afterwards, so calls at the same time can then pass the cap. OpenRouter does report one, so its real charges are what the ledger shows.
- **Crashes.** What a process had set aside when it died counts for a while longer: 15 minutes, or five minutes more than `ARGUS_LLM_TIMEOUT` if that is longer. Then it is free again. What the provider charged for that call is not known and not counted.
- **Failed calls.** A call that fails without an answer gives back what was set aside. An answer that was paid and then refused, such as one with a tool use a hook does not allow, is counted.

## When a stream breaks off

The caller gets the text that had arrived, then the error. There is no final answer, so nothing half finished can be taken for one. A broken stream is not tried again.

If you write Go, these are the places that see it:

- **A hook.** `AfterResponse` runs for successful answers only. `AfterBrokenStream` is a separate, optional interface for streams that broke off after they had cost something. The call has its error and its usage, and no response. `OnError` runs after it, as for every failure. `AfterAttempt` ends every attempt, whatever came of it. The budget uses it to record the cost.
- **A provider.** Return a `*llmgateway.BrokenStream` with the usage you know of as the error of `Stream`. Do not send a final event for it. Without it the usage is estimated. A provider that knows its prices has a `Price` method, which the budget asks before a call.
- **A plug-in.** Written in Go, it does the same. In another language, add an `argus.llmgateway.v1.Usage` message as a detail of the error.
