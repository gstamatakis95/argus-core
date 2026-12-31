# LLM Gateway

The one way to a language model. It picks the provider and the model for each step, retries, counts what is spent and stops at a limit.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/llm-gateway-phone.svg">
<img src="../../docs/diagrams/llm-gateway.svg" alt="The way of a call to a model"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Provider | One registered way to reach models: a name, a kind, a key, limits and models. Any number may be of one kind |
| Model | What a provider may be asked for, with its settings. Only registered ones are asked |
| Route | The order in which the providers of `argus.yaml` are asked. Those of a workspace come before them |
| Choice | A registered model that a person may pick for a step |
| Plug-in | A provider in a process of its own |
| Budget | The most that a day or a month may cost |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `llmgateway` | The service, the registry of providers, limits and the ledger of what was spent | `LLMGatewayService` | `llm` |

## Rules

- A domain asks the gateway of `ports/llmgateway` and never a provider. The kinds of provider are in `ports/llmgateway/providers`.
- Whatever is counted or remembered goes by the name of the provider and its workspace, never by its kind.
- A key is written once and never read out by a call.
- Every step also works without a model, by rules.
- Prompts are files in `prompts/`.
- A provider of one vendor belongs in the host, through `server.Options.Models`.

## Read more

- [LLM Gateway](../../docs/pages/llm-gateway.html)
- [Without a model](../../docs/pages/without-a-model.html)
