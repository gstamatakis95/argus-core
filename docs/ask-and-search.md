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

Words are matched in any language, and with or without their accents: "cafe" finds "café", and Greek names are found like English ones. OpenSearch also finds a misspelt word when the question has up to 30 words. In a longer question it looks for the words as they are written, 400 different ones at most.

The index helps to find and order. It never supplies the facts, so an answer is exact even when the index is a second behind.

Vectors of two models cannot be compared, so the index of a scope is built again when its embedding model changes. After the upgrade that made the model part of the embedder's name, a deployment that embeds with a model builds each scope's index again once, in the first search of that scope.

## Which day is meant

| The question says | Argus reads |
| --- | --- |
| "in March", "last March" | the world in March, with what we know today |
| "on 1 March 2026", "yesterday", "two weeks ago" | that day |
| "before June 2026", "at the end of Q2" | 31 May 2026, 30 June 2026 |
| "in early 2025", "in late March" | the first or the last third: January to April 2025, 22 to 31 March |
| "since May", "over time" | every value in that period |
| "between March and May", "from 2023 to 2025", "in the last 3 months" | every value in that period, its last month or year included |
| "what did we believe on 1 April" | our knowledge at the end of 1 April, about that day |
| "in April, what did we believe the plan was in February" | February, as we knew it at the end of April |
| "what did we learn since June" | what was added or corrected in that time |

A month without a year is the most recent one. When the question has words about time that Argus cannot read, such as "in the winter of 2025", the answer names them. The answer says which day it used, and one click changes it. A day you set on the answer counts first, then the words of the question, then the clock in the top bar.

## When there is no answer

If nothing on record answers the question, Argus says so. If a name could mean two things, it asks which one. A list of things for a day or a period leaves out those with dates outside it, and says how many have no date at all. No model is needed for any of this.

## When a model writes the answer

Many questions are open ("why did she move?") and are answered by a sentence that nobody made a fact of. With the model writer on, the five steps run as before. Then a search over the whole question adds up to 15 more facts and 10 passages (`ask.passages`) that hold on the day in question, and the passages that the five best facts were read from. Each passage comes with its date, so that "yesterday" becomes a day. Under a passage that says "last week" or "two days ago", Argus writes the days that these words stand for, counted from the day of the source. Stored facts are dated by the same rules, so a fact and its passage agree. A fact that something is not so is told by its own sentence, once. A fact whose source does not say when it began is given as "said on" that day, not as "held from" it. A fact whose only source is a passage that the model reads anyway stands as a note under that passage, with its sentence and its day. The others follow after the passages. When something is missing the model may search facts and passages once more in its own words. It answers from these numbered sources and nothing else. A statement without a source is left out, unless it says that something is missing, and the answer is then marked as partial. If no statement has a source number, or one has a number it was not given, the model is asked once more. If that does not help, its text is thrown away and the answer written by rules is shown.

How the answer reads, such as its length or language, is up to you: for the namespace or [for one question](guidance.md#for-one-question).

## Reflect

Some questions need more than one search: "how many cities did she visit?", "what may have led to the churn?". With **Reflect**, a model searches several times before it answers. It runs only when you ask for it, on the Ask screen or in a request. A plain question never starts it.

<picture><source media="(max-width: 1199px)" srcset="diagrams/reflect-phone.svg">
<img src="diagrams/reflect.svg" alt="Argus first looks at every kind of source. A model then searches in rounds with the tools of Argus. It ends with statements that are marked as stated, concluded or missing."></picture>

1. **First look.** Before the model is asked, Argus gathers summaries, what follows by logic, passages and facts for the question.
2. **Rounds.** The model searches facts or passages, reads all about one entity, or reads the text around a source. It gets up to 6 rounds and 24,000 tokens of sources. Then it has to answer.
3. **Answer.** It gives short statements, each with the numbers of its sources. An answer that names a source it was not given is sent back.

| A statement is | When |
| --- | --- |
| stated | a source says it |
| concluded | the model worked it out from the sources it names |
| missing | the question needs it and nothing that was found says it |

The two dates hold for every search. When you ask what was known on 1 April, nothing learned later is found, whatever the model looks for. The same goes for a day you set yourself.

If the model fails, the answer written by rules is shown. Without a model, Reflect is one look at every kind of source. **How this was found** lists every step, with its tokens and cost.

Reflect asks a model several times, so it takes longer and costs more than a plain answer. The model reads its instructions from [reflect.txt](../prompts/ask/reflect.txt).

## Options of a question

Every option is optional. A question without any is answered as described above.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ask-options-phone.svg">
<img src="diagrams/ask-options.svg" alt="A question alone is enough. Five groups of options can be added: who answers, what the answer may rest on, how much, how searches rank, and which time."></picture>

| Option | `GET /ask` | gRPC `AskRequest` | Without it |
| --- | --- | --- | --- |
| Who answers | `mode`: `rules`, `model`, `reflect` | `use_model`, or `mode` for Reflect | `rules` |
| [How the answer reads](guidance.md#for-one-question) | `guidance`, `guidance_replace` | `guidance` | the namespace's guidance |
| Sources to add or leave out | `include`, `exclude`: lists of `facts`, `passages`, `summaries`, `inferred`, `pending`, `documents` | `include` | facts, held ones too. Passages when a model answers or no fact does. Reflect uses all, [live documents](live-documents.md) too |
| Only facts a person reviewed | `reviewed_only` | `include.reviewed_only` | all |
| Lowest confidence | `min_confidence` | `include.min_confidence` | 0 |
| Most facts | `max_facts`, up to 200 | `limits.facts` | 8 listed, 15 more for a model, 20 a search in Reflect |
| Most passages | `max_passages`, up to 100 | `limits.passages` | 3 listed, `ask.passages` for a model (10), 8 a search in Reflect |
| Token budget of the question | `max_tokens` | `limits.tokens` | no limit |
| Most tokens of sources | `evidence_tokens` | `limits.evidence_tokens` | 24,000 in Reflect |
| Most rounds of Reflect | `rounds`, up to 20 | `limits.rounds` | 6 |
| Most dollars for Reflect | `budget_usd` | `limits.budget_usd` | the limits of the [LLM Gateway](llm-gateway.md) |
| Ranking | `recipe`, `reranker` | `ranking` | the settings |
| Day in the world | `world` | `world` | read from the question |
| Moment of knowledge | `known` | `known_at` | read from the question |
| What counts as today | `today` | `today` | today |

### A token budget

`max_tokens` limits what the model that answers may use for one question: all it reads and writes, in every round. It works for a model and for Reflect. Rules use no tokens.

- Fewer sources are shown to the model and it searches less, so that the prompt and the answer fit too. In Reflect a third of the budget goes to sources, because each round reads them again.
- Reflect stops searching while there is still room for an answer.
- When the budget is too small for any answer, the one written by rules is shown, with a note.

Tokens are estimated before each call, so the total can end up a little over. The answer says how many were used. A model that ranks search results, or turns the question into a vector, is not counted.

A budget in dollars can be passed by a little too: the cost of a round is known only after it. Argus stops when another round like the last one would go over.

```bash
curl -G localhost:8080/ask --data-urlencode "q=What do we know about Globex?" \
  -d mode=reflect -d exclude=pending -d known=2026-04-01
```

Over gRPC, `argus.ask.v1.AskService/Ask` streams each step while it runs. The last message has the answer, its statements, the model, the tokens and the cost. Agents get the same over MCP: `ask_graph` takes the choice of sources, and the operation `ask_question` takes all of them.

## Changing how results are ranked

A **recipe** says how to search: which methods (words, meaning, distance in the graph), what to search, how to combine the lists, and how far to follow links. Recipes are plain Go values with a name. A namespace picks one in its settings, and a request can pick another. Each result says why it ranked where it did.

The recipe `ask` hands up to 150 facts from each method to the reranker, and the others 50 results of each kind.

When a question names something, the search walks the graph from it. The recipe `ask` ranks every fact and gives those near the name an advantage, because a fact such as the date of "Ann's hike" may have no link to Ann. The recipes `default` and `diverse` show only facts near the name.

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

- **At an earlier moment.** A search with `tx_at` knows only the names, facts and passages of that moment. The headers `x-valid-at` and `x-tx-at` count for searches and questions too, where the request names no time of its own.
- **SPARQL** for exact questions over the graph, at any day. A question may make 64 MB of text at most, no single text may be longer than 1 MB, and an answer may have 64 MB. A pattern for `REGEX` or `REPLACE` may have 1,000 letters, and what `REPLACE` puts in is a plain text or a variable.
- **MCP** so that your own agents can ask. They can also [suggest a fact or report a wrong answer](review.md#facts-your-agents-suggest), and do [everything else a person can](agents.md).
