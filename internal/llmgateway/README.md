# LLM Gateway

The one way to a language model. It picks the provider and the model for each step, retries, counts what is spent and stops at a limit.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/llm-gateway-phone.svg">
<img src="../../docs/diagrams/llm-gateway.svg" alt="The way of a call to a model"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Provider | A company or program that runs models |
| Route | Which provider and model a step uses |
| Choice | A model that a person may pick for a step. The gateway lists them (`llmgateway.Chooser`) |
| Plug-in | A provider in a process of its own |
| Budget | The most that a day or a month may cost |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `llmgateway` | The service, the built-in providers, plug-ins, limits and the ledger of what was spent | `LLMGatewayService` | `llm` |

## Rules

- A domain asks `ports/llmgateway` and never a provider.
- Every step also works without a model, by rules.
- Prompts are files in `prompts/`.
- A provider of one vendor belongs in the host, through `server.Options.Models`.

## Read more

- [LLM Gateway](../../docs/pages/llm-gateway.html)
- [Without a model](../../docs/pages/without-a-model.html)
