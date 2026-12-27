# LoCoMo with argus set up for private chats

The standard prompts of Argus are written for business documents. This folder sets Argus up for private chats, with nothing but the settings that everybody has:

- [argus.yaml](argus.yaml) holds the models and the [guidance](../../../docs/pages/guidance.html) for the namespace
- [prompts/](prompts) holds two [prompts of its own](../../../docs/pages/llm-gateway.html#reading-and-changing-the-prompts), for naming relations and for wording an answer

The texts describe the data. They say nothing about the right answers of LoCoMo or its judge. One rule of the answer prompt does bear on its questions: when a detail of a question is wrong, answer what was meant. LoCoMo has questions with a wrong detail on purpose, where the right answer is that nothing is known. So look at the line "Refused rightly" of the report too. Scores made with this folder are named "chats", apart from those with the standard prompts.

```sh
argus serve --config benchmarks/locomo/chats/argus.yaml
```
