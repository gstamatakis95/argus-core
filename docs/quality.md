# Quality

How good are the results, and how do we know? Argus is tested on texts whose correct answers are known.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/tiers-phone.svg">
  <img src="diagrams/tiers.svg" alt="Ontology, facts, logic, receipts and effort are measured. 21 gates decide whether a change may be merged.">
</picture>

## On our own test sets

Two made-up companies, a software vendor and an insurer, with calls and wiki pages that have known answers. With Claude, every hard gate passes and 0.99 to 1.00 of the facts are right (strict triple F1). One softer gate still fails, on the software vendor: 77% of the test questions can be answered fully, and the goal is 80%.

These texts are more regular than real calls, so expect lower scores on yours. No real customer data has been measured yet.

## On public benchmarks

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/published-phone.svg">
  <img src="diagrams/published.svg" alt="Argus is ahead on three of six comparisons and behind on three.">
</picture>

- **Few mistakes, some gaps.** Argus writes down only what it can quote, so it is right more often than it is complete.
- **Best on conversations**, which is what it was made for.
- **Weaker on what is only implied.** A village in a district is also in the country. Argus does not write that down unless the text says so.
- A seventh result is left out of the chart. On the schema.org hierarchy it scores 0.95, but the models have surely read schema.org.

These runs are from 16 December 2026.

To score a change of your own, run `make bench`. [Benchmarks](../benchmarks/README.md) shows the loop.

## On your own questions

These numbers say little about your data. Write down questions you know the answers to and let argus be [tested on them](answer-tests.md) after every change.

## Read more

In the archive: [every metric and gate](archive/02-evaluation-criteria.md), [the full evaluation report](archive/05-evaluation-report.md), [the public benchmarks in detail](archive/07-public-benchmarks.md)
