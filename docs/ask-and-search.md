# Ask and search

Ask a question in plain words. The answer uses only facts on record, and every sentence links to the quote behind it.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ask-phone.svg">
<img src="diagrams/ask.svg" alt="The question is split into a link, a thing and a time. Five steps find the facts, and the answer cites its source."></picture>

<!-- site:ask -->

## The five steps

1. **Anchor.** Find the things the question names, by id, name or alias, in Postgres.
2. **Search.** Only when no name matched, look for similar words and meanings in the search index.
3. **Expand.** Follow the links from there, at the day the question is about.
4. **Rank.** Order what was found by how well it fits the question. When a search was needed, a [reranker](#the-reranker) does this.
5. **Read.** Fetch the exact rows and their quotes from Postgres.

Words are matched in any language, and with or without their accents: "cafe" finds "café", and Greek names are found like English ones.

The index helps to find and order. It never supplies the facts, so an answer is exact even when the index is a second behind.

Vectors of two models cannot be compared, so the index of a scope is built again when its embedding model changes. After the upgrade that made the model part of the embedder's name, a deployment that embeds with a model builds each scope's index again once, in the first search of that scope.

## Which day is meant

| The question says | Argus reads |
| --- | --- |
| "in March", "last March" | the world in March, with what we know today |
| "on 1 March 2026", "yesterday", "two weeks ago" | that day |
| "before June 2026", "at the end of Q2" | 31 May 2026, 30 June 2026 |
| "since May", "over time" | every value in that period |
| "what did we believe on 1 April" | our knowledge at the end of 1 April, about that day |
| "in April, what did we believe the plan was in February" | February, as we knew it at the end of April |
| "what did we learn since June" | what was added or corrected in that time |

A month without a year is the most recent one. The answer says which day it used, and one click changes it. A day you set on the answer counts first, then the words of the question, then the clock in the top bar.

## When there is no answer

If nothing on record answers the question, Argus says so. If a name could mean two things, it asks which one. No model is needed for any of this.

## When a model writes the answer

Many questions are open ("why did she move?") and are answered by a sentence that nobody made a fact of. With the model writer on, the five steps run as before. Then a search over the whole question adds up to 15 more facts and 10 passages (`ask.passages`) that hold on the day in question. Each passage comes with its date, so that "yesterday" becomes a day. When something is missing the model may search once more in its own words. It answers from these numbered sources and nothing else. If its text has no source numbers, or some it was not given, the model is asked once more. If that does not help, its text is thrown away and the answer written by rules is shown.

How the answer reads, such as its length or language, is up to you: for the namespace or [for one question](guidance.md#for-one-question).

## Changing how results are ranked

A **recipe** says how to search: which methods (words, meaning, distance in the graph), what to search, how to combine the lists, and how far to follow links. Recipes are plain Go values with a name. A namespace picks one in its settings, and a request can pick another. Each result says why it ranked where it did.

## The reranker

The search methods each look at one result at a time. The reranker comes last and sees them all together: entities, facts and passages in one list. Its order is the order people see.

<picture><source media="(max-width: 1199px)" srcset="diagrams/reranker-phone.svg">
<img src="diagrams/reranker.svg" alt="The search found three results. The reranker moves the fact that answers the question to the top. Six rerankers are there to pick from, four of them without a model"></picture>

The standard one, `words`, calls no model. It asks how much of the question a result covers, whether those words are in its name, and whether they stand close together.

| Order of the first 10 results (nDCG, 1 is perfect) | Without a reranker | With `words` |
| --- | --- | --- |
| Software vendor, used to tune it | 0.78 | 0.85 |
| Insurer, not used to tune it | 0.80 | 0.91 |

The test questions use the words of the ontology, which suits a reranker that compares words. Expect less when people word things differently.

Pick another with `search.reranker`, in the settings of a namespace or for the whole service in [argus.yaml](configuration.md#the-file). [Swapping an algorithm](algorithms.md#the-steps-and-their-algorithms) lists all six with their numbers. To plug in your own, write a `rerank.Reranker`, see [Swapping a part](swapping-parts.md).

## Other ways in

- **SPARQL** for exact questions over the graph, at any day.
- **MCP** so that your own agents can ask. They can also [suggest a fact or report a wrong answer](review.md#facts-your-agents-suggest), and do [everything else a person can](agents.md).
