# The LLM Gateway

Every call from Argus to a language model goes through one place, the LLM Gateway.

<picture><source media="(max-width: 1199px)" srcset="diagrams/llm-gateway-phone.svg">
<img src="diagrams/llm-gateway.svg" alt="A step calls the gateway. It checks, picks a model and provider, retries on errors and notes the cost."></picture>

It can do four things: **generate** text (with tools and structured output), **stream** it, **embed** text as vectors, and **decide** between fixed options.

## Choosing a model

Each step has a sensible default. By default Haiku extracts and verifies, Opus decides on merges and hierarchy and grades [answer tests](answer-tests.md), and Fable grades the benchmarks. To change it, from the widest to the narrowest:

1. `settings.llm.models` in [argus.yaml](configuration.md#the-file) for the whole deployment, with `model`, `effort` and `provider` for all steps or for one
2. the settings of a tenant or a namespace
3. `model`, `effort` or `models` on a single request

The narrowest one wins, field by field. A request that sets only the effort keeps the model.

Models differ in how long they think. When extraction or discovery gets an answer that was cut off, it asks once more with four times the room.

## Reading and changing the prompts

Every text that Argus sends to a model is a file in [prompts/](../prompts/README.md). Nothing of it is hidden in the code, only your data is filled in.

<picture><source media="(max-width: 1199px)" srcset="diagrams/prompts-phone.svg">
<img src="diagrams/prompts.svg" alt="The prompts are built into Argus. When it starts, the files in your folder take the place of those with the same name. A step then fills in the data and asks a model."></picture>

To tell the models something about your own work, you need none of this: write it as [guidance](guidance.md). To change a prompt itself without building Argus again:

1. Copy its file into a folder of your own, under the same name, such as `my-prompts/ask/answer.txt`.
2. Edit the copy. Keep the placeholders, such as `{question}`. Argus puts your data there.
3. Name the folder in [argus.yaml](configuration.md#the-file) with `prompts: my-prompts`, and start Argus again.

The log lists the prompts it took from you. A name that Argus does not know, an empty file or a missing placeholder stops the start and says which file it is.

The answer of a step has a fixed form, which the code reads. A prompt can change how well a model answers, but not which fields it answers with. `make bench-model` shows whether a change helped, see [Benchmarks](../benchmarks/README.md).

## Choosing a provider

| Provider | What it needs |
| --- | --- |
| `anthropic` | `ANTHROPIC_API_KEY` |
| `openai` | `OPENAI_API_KEY`, or an entry with a `url` under `models.providers` for any server that speaks the same API |
| Your own | A [plug-in in any language](../examples/llm-plugin/README.md), or [a Go type](#a-provider-of-your-own-in-go) when you use Argus as a library |

`models.routes` lists them in order of preference. If the first fails, the next one is tried. A stream moves on only while nothing of its answer has arrived.

Argus has no library of a cloud provider in it. Amazon Bedrock is part of [argus-platform](https://github.com/gstamatakis95/argus-platform/blob/main/docs/configuration.md#amazon-bedrock), which adds it the way the next part shows.

### A provider of your own in Go

A host that uses Argus [as a library](swapping-parts.md#add-your-own) hands over its providers when it starts. Each implements `llmgateway.Provider` and one interface for each thing it can do: `Generator`, `Streamer`, `Embedder`, `Decider`.

```go
srv, err := server.Open(ctx, server.Options{
	DatabaseURL: url,
	Models:      []llmgateway.Provider{mine},
})
```

The name that its `Info` gives can stand in `models.routes`, like that of any other provider. No two may have the same name. The package `ports/llmgateway/adapter` has what most providers need: model names and their aliases, prices, decisions by way of `Generate`, and streams that break off. A provider that knows its prices should have a `Price` method, so that the [budget](#how-the-cap-holds) can set money aside before a call.

### OpenRouter

[OpenRouter](https://openrouter.ai) serves the models of many companies with one key. It speaks the same API as OpenAI, so it is a provider of that kind in [`argus.yaml`](configuration.md#the-file):

```yaml
settings:
  extraction: {backend: model}
  llm:
    models:
      all: {model: anthropic/claude-haiku-5.5}
      steps:
        curate: {model: anthropic/claude-opus-5.6} # another model for one step
models:
  providers:
    - {name: openrouter, kind: openai, url: https://openrouter.ai/api/v1, key_env: OPENROUTER_API_KEY}
  routes:
    generate: [openrouter]
    decide: [openrouter]
```

The key itself stays in the environment, in the variable that `key_env` names. Models have the names of OpenRouter's [list](https://openrouter.ai/models). It has a name of its own, so OpenAI can be used next to it.

OpenRouter reports what each call cost, and that is what Argus records. New accounts may ask some models only 20 times a minute. Put that [limit](#limits) in the file, so that calls wait for their turn instead of being refused.

## Limits

A limit says how many requests, tokens or both may go to models in a minute. A call over the limit is not refused. It waits for its turn.

<picture><source media="(max-width: 1199px)" srcset="diagrams/rate-limits-phone.svg">
<img src="diagrams/rate-limits.svg" alt="A call passes the limits of its namespace, its workspace and everybody, one after the other, and then goes to the provider. When the provider refuses it, the model pauses for all."></picture>

| Whose calls count together | Who sets it | Where |
| --- | --- | --- |
| Everybody's | the operator | `models.limits` in [argus.yaml](configuration.md#the-file) |
| Those of each workspace | the operator | the same, with `each_workspace: true` |
| Those of one workspace | whoever manages the settings of the whole workspace | People, under Workspaces, or `SetLimits` |
| Those of one namespace | whoever manages its settings | `SetLimits` with `REACH_NAMESPACE` |

All of them hold at the same time, so a workspace can lower what it may use and never raise it. Limits are kept in the database: every process that uses the same one shares them. With `memory://` each process has limits of its own.

```yaml
models:
  limits:
    - {provider: openrouter, model: openai/gpt-6-luna, requests_per_minute: 20} # what the provider allows
    - {requests_per_minute: 100, each_workspace: true} # so that nobody uses up everything
```

Leave out `model` to count all models of a provider together, and `provider` too to count everything. Agents read limits with the operation `get_model_limits` and change them with `set_model_limits`. A change reaches other processes within 5 seconds.

**How long a call waits.** A call that a person waits for gets a minute. After that it goes to the next provider of its route, or fails with an error that says which limit it was and when the next turn is. Jobs and extraction runs wait up to 15 minutes. A call whose turn is too far away fails at once and does not wait first.

**How turns are given out.** A tenth of the limit may come at once, and the rest is spread over the minute. Tokens are counted roughly before a call, from its prompt, and exactly once the answer is there. So calls under way can take tokens a little over their limit, while requests stay within it.

**When a provider refuses.** If a provider says that it gets too many calls (HTTP 429), that model pauses for everybody, also when no limit is set. The pause is as long as the provider asks, at most 15 minutes. If it names no time, the pause is 5 seconds and doubles with each refusal, up to a minute. A call with another provider on its route moves on at once. A refused call is not a failed one: it gets in line again until its time is up.

## Keeping the cost down

- `models.budget_usd` caps the spend of a run. Calls that belong to no run share a cap of their own, which starts again each calendar month (UTC).
- Calls that run at the same time cannot pass the cap together, also when they run in different processes on one database. Before a call is made, Argus sets aside the most it can cost: the prompt, and an answer as long as the call allows. When the call ends, its real cost takes the place of that sum. [How the cap holds](#how-the-cap-holds) has the details.
- When the cost of an answer cannot be written down, the answer is still returned, and the failure is logged and counted.
- A stream that breaks off is paid as well. It is recorded with the tokens the provider had reported. Where it had reported none, Argus estimates them from the text and uses the price of the model that was asked for. For a model that is neither a Claude model nor in `models.prices`, only the tokens are recorded.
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

- **Prices.** The cap can only count what has a price. A model that is neither a Claude model nor in `models.prices` counts for nothing before its call. If its provider reports a cost, that cost counts afterwards, so calls at the same time can then pass the cap. OpenRouter does report one, so its real charges are what the ledger shows.
- **Crashes.** What a process had set aside when it died counts for a while longer: 15 minutes. Then it is free again. What the provider charged for that call is not known and not counted.
- **Failed calls.** A call that the provider refused, or that never reached it, gives back what was set aside. When the provider got the call and its answer was lost, by a timeout or a broken connection, it may charge for it all the same. Such a call counts with the estimated price of its prompt, and is tried once more at most. What the provider charged beyond that is not known, so a run with many lost answers can cost more than its cap. An answer that was paid and then refused, such as one with a tool use a hook does not allow, is counted.

## When a stream breaks off

The caller gets the text that had arrived, then the error. There is no final answer, so nothing half finished can be taken for one. A stream that has begun is not tried again.

If you write Go, these are the places that see it:

- **A hook.** `AfterResponse` runs for successful answers only. `AfterBrokenStream` is a separate, optional interface for streams that broke off after they had cost something. The call has its error and its usage, and no response. `OnError` runs after it, as for every failure. `AfterAttempt` ends every attempt, whatever came of it. The budget uses it to record the cost.
- **A provider.** Return a `*llmgateway.BrokenStream` with the usage you know of as the error of `Stream`. Do not send a final event for it. Without it the usage is estimated. A provider that knows its prices has a `Price` method, which the budget asks before a call.
- **A plug-in.** Written in Go, it does the same. In another language, add an `argus.llmgateway.v1.Usage` message as a detail of the error.
