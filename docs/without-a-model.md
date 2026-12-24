# Without a model

Argus works from a file to an answer with no language model at all. It needs no key, sends no text to a provider and costs nothing.

<picture><source media="(max-width: 1199px)" srcset="diagrams/without-model-phone.svg">
<img src="diagrams/without-model.svg" alt="Seven steps. For each one, what a model does and which rules stand in for it"></picture>

## How to run it that way

Set nothing. That is how Argus starts, and how `argus demo` runs.

To be sure that no model is ever called, although one is set up:

| For | Do this |
| --- | --- |
| The whole service | `settings.llm.off: true` in [argus.yaml](configuration.md#the-file) |
| One namespace | set `llm.off` in its settings |
| One request | send `llm.off` in the `Argus-Settings` header |

The [LLM Gateway](llm-gateway.md) checks this itself before every call, so no step can get around it.

If the settings ask for a model and none is set up, nothing fails. The rules run, and the answer or the screen says so.

## What you give up

- **Reading.** The patterns catch facts that are said plainly. They miss what is only implied or worded in an unusual way. This is the biggest difference.
- **Meaning.** Search still forgives typos, endings and accents. It does not know that "invoice" and "bill" are the same, unless the ontology lists them as synonyms.
- **Order.** The [reranker](ask-and-search.md#the-reranker) that runs without a model only compares words. `search.reranker` as `none` turns it off as well.
- **Style.** Answers and summaries use fixed sentences. Their facts and quotes are the same.
- **[Live documents](live-documents.md).** Sections are lists of facts instead of prose. They stay current all the same.
- **[Reflect](ask-and-search.md#reflect).** It looks once at every kind of source. It does not search again and draws no conclusions.
- **Two actions of [automations](automations.md).** `ask-model` and `investigate` need a model. Without one they stop with "No model is switched on here".
- **Free text in [answer tests](answer-tests.md).** An expected answer in your own words needs a model to compare it. Without one it is marked as not graded. Facts, gaps and queries are checked without one.

Everything else never uses a model: the reasoner, time, review, alerts, history, undo and exports.

## How much worse is it

Facts found and right on our own held-out texts (strict triple F1, 1 is perfect):

| | Rules | Claude |
| --- | --- | --- |
| Software vendor | 0.97 | 0.99 |
| Insurer | 0.98 | 1.00 |

Do not read this as "nearly as good". The same author wrote the texts and the patterns, so the rules had an easy job. On real calls expect a wider gap, and measure it with [your own questions](answer-tests.md).

## How we know it works

One test, `TestEverythingWorksWithoutAModel`, adds documents, extracts, searches, asks, grades, corrects and exports. Every setting in it asks for a model. It runs once with none set up, and once with models switched off and one that counts its calls. The count must stay at zero. The browser tests run without a model too.
