# LoCoMo with argus set up for private chats

The standard prompts of Argus are written for business documents. This folder sets Argus up for private chats, with nothing but the settings that everybody has:

- [argus.yaml](argus.yaml) holds the models and the [guidance](../../../docs/guidance.md) for the namespace
- [prompts/](prompts) holds two [prompts of its own](../../../docs/llm-gateway.md#reading-and-changing-the-prompts), for naming relations and for wording an answer

The texts describe the data. They say nothing about the questions of LoCoMo, its right answers or its judge. Scores made with this folder are named "chats", apart from those with the standard prompts.

```sh
argus serve --config benchmarks/locomo/chats/argus.yaml
```
