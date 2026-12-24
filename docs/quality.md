# Quality

How good are the results, and how do we know? Argus is tested on texts whose correct answers are known.

<picture><source media="(max-width: 1199px)" srcset="diagrams/tiers-phone.svg">
<img src="diagrams/tiers.svg" alt="Ontology, facts, logic, receipts and effort are measured. 21 gates decide whether a change may be merged."></picture>

## On our own test sets

Two made-up companies, a software vendor and an insurer, with calls and wiki pages that have known answers. With Claude, every hard gate passes and 0.99 to 1.00 of the facts are right (strict triple F1). One softer gate still fails, on the software vendor: 77% of the test questions can be answered fully, and the goal is 80%.

These texts are more regular than real calls, so expect lower scores on yours. No real customer data has been measured yet.

### The 21 gates

A **hard** gate must hold in every run. The others are floors and goals. The numbers were first guesses, set before the results were known.

| What | Must be | Kind |
| --- | --- | --- |
| Facts that break the ontology's rules, on both test runs | 0 | hard |
| Facts whose quote supports them | at least 95% | hard |
| Facts made up | at most 2% | hard |
| A person's word overwritten without being asked | 0 | hard |
| Kinds found, F1 | at least 0.70 | floor |
| Hierarchy of kinds, F1 | at least 0.60 | floor |
| Links between kinds, F1 | at least 0.55 | floor |
| Test questions the ontology can answer | at least 80% | floor |
| Two runs find the same kinds, and the same links | at least 0.85 each | floor |
| Facts exactly right with a given ontology, F1 | at least 0.65 | floor |
| New things recognised as new | at least 90% | floor |
| Mentions grouped to the right thing, F1 | at least 0.90 | floor |
| Wrong joins of important things | under 1% | floor |
| Shown confidence against the truth after review, average gap | at most 0.05 | floor |
| Facts without a warning that are right, lower bound | at least 95% | floor |
| Facts usable without waiting for a person | at least 95% | floor |
| Facts right before any review | at least 90% | floor |
| Human effort per 100 facts, weighted | at most 15 | goal |
| Ontology that changes between runs | at most 2% | goal |

## On public benchmarks

<picture><source media="(max-width: 1199px)" srcset="diagrams/published-phone.svg">
<img src="diagrams/published.svg" alt="Argus is ahead on two of six comparisons and behind on four."></picture>

- **Few mistakes, some gaps.** Argus writes down only what it can quote, so it is right more often than it is complete.
- **Best on conversations**, which is what it was made for.
- **Weaker on what is only implied.** A village in a district is also in the country. Argus does not write that down unless the text says so.
- A seventh result is left out of the chart. On the schema.org hierarchy it scores 0.95, but the models have surely read schema.org.

| Benchmark | Task | Argus, F1 | Best comparable |
| --- | --- | --- | --- |
| DialogRE | Links between people in dialogues, pairs given | 0.66 | 0.75 |
| DialogRE | The same with nothing given | 0.53 | none found |
| Re-DocRED | Links across a document, entities given | 0.27 | 0.19 |
| Re-DocRED | The same with nothing given | 0.22 | none found |
| Text2KGBench | Facts for a given ontology | 0.42 | 0.63 |
| MatOnto (LLMs4OL 2025) | A hierarchy of materials science terms | 0.59 | 0.66 |
| Schema-Guided Dialogue | Which fields a service needs | 0.68 | 0.85 |
| Schema-Guided Dialogue | The values of those fields | 0.81 | 0.49 |

"Best comparable" is the best published system that, like Argus, was not trained on that benchmark. On Text2KGBench that is [NEF](https://arxiv.org/abs/2612.04731) with GPT-4o. It puts six solved examples from the benchmark's training part in every prompt, and Argus was given none.

Read them with care. Each ran once, on 16 December 2026, some on a fixed random sample of the test set. The settings were tuned on separate data and frozen first. The models may have seen public data in their training. A test can also be too strict: of 20 Re-DocRED facts that counted as wrong, 19 are in the text and were only missing from the benchmark's own answers.

To score a change of your own, run `make bench`. [Benchmarks](../benchmarks/README.md) shows the loop.

## On your own questions

These numbers say little about your data. Write down questions you know the answers to and let argus be [tested on them](answer-tests.md) after every change.
