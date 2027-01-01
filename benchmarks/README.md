# Benchmarks

Everything that scores Argus is in this folder, behind one program. You change the code, run `make bench`, and read what moved.

```bash
make bench                              # the loop while you work, about 5 seconds
make bench S="saas temporal"            # only these suites
make bench-full NOTE="stricter merges"  # every offline suite and gate, about a minute
make bench-save                         # full run, then make its scores the committed ones
```

These need Go and nothing else. The data stays in memory, no model is called, and nothing is downloaded. The same code gives the same scores every time, so a number that moved was moved by your change.

<picture><source media="(max-width: 1199px)" srcset="../docs/diagrams/bench-loop-phone.svg">
<img src="../docs/diagrams/bench-loop.svg" alt="Change the code, run make bench, compare with the committed scores. If something got worse, fix it and go again"></picture>

## Reading the output

Each suite is compared with its committed results in `results/`. The program ends with one line and an exit code:

| Exit code | Meaning |
| --- | --- |
| 0 | Nothing got worse. Known failures, which the committed results fail too, are listed and allowed |
| 1 | A gate that passed now fails, a score dropped by more than 0.01, or something that was measured before no longer is |
| 2 | The run itself failed |

What counts as a failure:

- **No value is a failure.** A gate that had a value in the committed results and has none now fails, also when it was a known failure. So does a score or a whole suite that is gone. The report says `no value`.
- **A gate needs something to measure.** Undoing merges is not exact when there was no merge to undo, and merges are not all correct when there was none. Such a gate has no value.
- **A quick run leaves six gates of `saas` and `insurance` out on purpose**, those on stability and on review. The report names them each time, and `make bench-full` measures them.
- **A committed result that cannot be read is an error**, not a missing one. Restore the file, or delete it to start without one.

`ARGS="--all"` prints every score, not only the ones that moved. `make bench-history` lists your last runs with their notes. Full results of the last run are in `runs/bench/`, which is not committed.

When a change makes scores better on purpose, run `make bench-save` and commit the diff of `results/` with the change. The diff is the review.

## Comparing algorithms

Each step that finds or maintains facts has named algorithms with parameters, listed in [docs/pages/algorithms.html](../docs/pages/algorithms.html). `ALGO` runs the same suites with other ones and puts the scores side by side.

```bash
make bench ALGO="resolution=weighted:merge_name=0.97"             # against the standard algorithms
make bench ALGO="discovery=:min_docs=3 discovery=:min_docs=8"     # against each other, any number of them
make bench-full ALGO="dedupe=:typos=false,resolution=:suggest=0.4"  # two steps changed at once
```

```
1  standard
2  resolution=weighted:merge_name=0.97

SUITE       SCORE                                         1   2
knowledge   True duplicates found (merged or suggested)   1   0.8 worse
```

The first column is what the others are compared with, and only scores that differ are shown (`ARGS="--all"` shows every one). The committed results play no part, so the exit code is 0 unless a suite breaks. Full results are in `runs/bench/algo-1`, `algo-2` and so on. `reader=model` costs money and needs `make bench-model`.

## The suites

| Suite | What it asks | In `make bench` |
| --- | --- | --- |
| `saas`, `insurance` | Are the schema and facts read from calls and pages right, grounded and stable? | Extraction scores only |
| `knowledge` | Are duplicates merged, contradicted facts retired, summaries correct? | Yes |
| `clusters` | Are the reports of one error grouped together, near twins kept apart, and notes on one subject found from their words? | Yes |
| `taxonomies` | Does a draft find the broad and the narrow subjects of made-up notes, are new notes filed right, and do notes on a new subject get one? | Yes |
| `records` | Are JSON records sorted into the right kinds by their fields, and does argus propose the right fields for the graph, and does it find those that hold the id of another record? | Yes |
| `references` | Do numbers and codes such as `#incident-123` become one thing each, of the right class, and never a class? | Yes |
| `search` | Is what answers a question at the top, and does the reranker help? The questions use the words of the ontology, so people who word things differently will see lower scores | Yes |
| `agents` | Does an agent get everyday jobs done over MCP, with sources, in few calls and tokens? | Yes, with a script in place of a model |
| `temporal` | Does the graph answer what was true when, and what was believed when? | No |
| `review` | How fast does the review queue find the wrong facts? | No |
| `dates` | Does a model read from talk when a fact held? | Only with a model |
| `subjects` | Do trees drafted from public texts agree with how people sorted them? It drafts from 2,000 texts of each of three sets and files 1,000 more. `ARGS="--setting questions"` runs one set | No, use `make bench-public S=subjects`, and `make bench-model` with a model |
| `labels` | Do topics agree with how people sorted three public sets? 1,000 texts of each, bank questions, newsgroup posts and encyclopedia entries, are grouped by words, by meaning when the settings name an embedding model, and by the labels of a language model with `make bench-model` | No, use `make bench-public S=labels` |
| `overviews` | Does an [overview](../docs/pages/ask-and-search.html#overview) find more kinds of things than a plain answer? 24 broad questions over 6,000 encyclopedia texts that people sorted into kinds, without a language model. Set `search.embedder` to also measure it by meaning | No, use `make bench-public S=overviews` |
| `dialogre`, `redocred`, `text2kg`, `sgd`, `llms4ol`, `scope` | How does Argus score on public data? | No, use `make bench-public` |
| `picks` | Are the right relations among the properties and solved examples that a prompt shows? | No, use `make bench-public S=picks` |
| `locomo` | Does search find what was said in long conversations? 1,536 questions that name the messages with their answer, no model involved. Questions about something that nobody said are left out | No, use `make bench-public S=locomo` |
| `locomo-answers` | Does argus answer questions about long conversations when it does all the work itself? | Only with a model, see [below](#questions-about-long-conversations) |

Public data is downloaded on first use and never committed. DialogRE, LoCoMo and the WebNLG sentences of Text2KG are licensed for non-commercial research only. The sources of SCOPE state no licence, so treat them the same way.

`text2kg` has a second setting that gives the reader solved examples from the training part, without the sentences that are scored. It changes something only for a model that shows them: `ARGS="--setting ontology_and_examples" ALGO="reader=model:examples=6"`. Its results have a name of their own, since a score with examples is not comparable with one without.

`scope` builds an ontology from public texts whose relations and types are labelled. It has three settings, chosen with `ARGS="--setting facts_mixed"`:

| Setting | What discovery gets |
| --- | --- |
| `facts_given` (standard) | The labelled facts, so only the building of the ontology is scored |
| `facts_mixed` | The same facts with two everyday words for each type, as people talk |
| `patterns` | The text, read by the chosen reader. The pattern reader scores 0 here, because it finds almost none of these relations |

## Reading with a real model

```bash
make bench-model S=dates BUDGET=0.50
```

This costs money. The run refuses calls that would pass `BUDGET`, which is 1 dollar unless you set it. Every answer is kept in `.argus/answers`, so running again pays only for prompts that changed. Delete that folder to ask everything again. `spend.json` in it holds the total so far.

- **A provider may limit how fast you ask.** `ARGS="--rpm anthropic/claude-opus-5.6=18"` keeps to 18 requests a minute for that model. Without it such a run fails with error 429, and the next one continues from the kept answers.
- **Unusable answers count.** An answer that was refused, cut off or not in the asked form reads as silence and lowers the scores. Each result lists them under `failures`, and the score `Unusable model answers` fails when there are any that the committed results do not have.
- **Refused and cut-off answers are not kept.** The next run asks for them again, within its budget.
- **Samples keep their answers.** Runs that ask one prompt several times, to see how much answers differ, name each sample. Two runs over the same kept answers give the same scores.
- **`dates` has a coverage score** next to its accuracy, the share of statements for which a fact was read at all. Reading few statements well does not pass.

## Questions about long conversations

`locomo-answers` tests the whole of argus on [LoCoMo](https://github.com/snap-research/locomo), chats between two friends over many months.

<picture><source media="(max-width: 1199px)" srcset="../docs/diagrams/bench-locomo-phone.svg">
<img src="../docs/diagrams/bench-locomo.svg" alt="Chats go in one by one in the order of their dates, argus builds its ontology and facts, answers every question once, a model judges, and a report is written"></picture>

```bash
make bench-model S=locomo-answers BUDGET=3 ARGS="--config benchmarks/locomo/argus.yaml"
```

That is the first conversation: 19 chats, 152 questions, and 47 more about something that nobody said. `--n 3` takes three. The chats go in one after the other, which takes a few hours.

- **Argus does the work.** It learns from each chat as it does from a file that you drop on the workbench, and writes the answers, with the settings that anybody gets.
- **Asking and judging are [answer tests](../docs/pages/answer-tests.html)**, the same ones that users of argus have. The model of the step `grade` judges.
- **[`locomo/argus.yaml`](locomo/argus.yaml) fixes the models**, cheap ones, so that a score that moved was moved by argus. It needs an [OpenRouter](../docs/pages/llm-gateway.html#openrouter) key.
- **A file with [prompts](../docs/pages/llm-gateway.html#reading-and-changing-the-prompts) or [guidance](../docs/pages/guidance.html) of its own is another setup.** Pass it with `--config`. The report, its folder and the committed result carry the name of the folder that the file is in, so that its scores stay apart from the standard ones.
- **The data goes in as it was published**, down to every space and line break. Only the labels around the texts of a picture are ours. A run stops when argus did not keep a text exactly.
- **Questions are asked on the day of the last chat**, so "how long ago" counts from there.
- **A few points are noise.** The report says how many answers changed sides since the last run, and whether that is more than chance.
- **OpenRouter picks a host for each call**, so a fresh run can move the score a little. Kept answers give the same score again. To pin the host, temperature and seed, put `go run ./benchmarks/replay/proxy` in between and set its address as the `url` of the provider. With `--times`, start it with `-vary`, or it gives the same answer each time.
- **The report** is `runs/bench/locomo-answers/report.md`: the share of right answers with its margin, why the others are not right, how often a model could not word the answer and why, what changed since the last run, and how the ontology grew with each chat. `answers.json` beside it has every answer with what it cites. Both quote the data, so they are never committed.

Do not put these scores next to the numbers in the LoCoMo paper. Three things differ:

| | Here | In the published evaluation |
| --- | --- | --- |
| Who judges | A model, which says right, partly right or wrong | A count of the words that an answer shares with the expected one (F1) |
| Questions about something that nobody said (category 5, 446 of 1,986) | On a line of their own, "Refused rightly", and in no other number. `locomo` leaves them out, because there is nothing to find | Part of the score |
| Shared pictures | Their description, and the words that the authors searched the picture with. For 34 of the other 1,540 questions a word of the answer stands only in those words | The description alone |

Results from before the line "Refused rightly" was there did not ask those questions at all.

Nothing else is needed. When you want to try something, each of these changes one run:

| To | Add to `ARGS` |
| --- | --- |
| Load all chats first and learn from them together, which is faster and shows no growth | `--setting at_once` |
| Ask as argus knew it after 10 chats, only what was said by then | `--setting after_10` |
| Ask with [Reflect](../docs/pages/ask-and-search.html#reflect) | `--ask reflect` |
| Ask with any other options of a question | `--ask` and the `AskOptions` of the [contract](../proto/argus/answertests/v1/answertests.proto) as JSON |
| Ask every question three times, and see the mean and the spread | `--times 3` |
| Change any setting of argus | `--set settings.ask.recipe=ask` |

## Long conversations next to other memory systems

`locomo` asks no model. To compare answers with other systems, run the harness [agent-memory-benchmark](https://github.com/vectorize-io/agent-memory-benchmark), which has published results for several of them. Two pieces here connect it:

| Piece | What it does |
| --- | --- |
| [`locomo/argus_provider.py`](locomo/argus_provider.py) | Makes argus one of the harness's memory systems. Copy it into `src/memory_bench/memory/` and add it to the registry there |
| `go run ./benchmarks/replay/proxy` | Stands between the harness and the model provider. It fixes temperature and seed and keeps every answer, so a second run gives the same score and costs nothing |

Point the harness at the proxy with `OPENAI_BASE_URL=http://127.0.0.1:8099/v1`. Compare systems only under the same answering model, the same grader and a stated number of tokens per question. Add the whole conversation as one more system: the LoCoMo conversations fit into the context of current models, so a memory that does worse than that has not helped.

## An agent at work

`agents` loads [the sample](../docs/pages/samples.html) into core, connects over MCP and gives out 14 jobs, such as "Who corrected it?", "One of the days is wrong. Do what is right." and "Read this note into the graph." It needs no server and no platform.

<picture><source media="(max-width: 1199px)" srcset="../docs/diagrams/agent-test-phone.svg">
<img src="../docs/diagrams/agent-test.svg" alt="Jobs go to a script or to a model. Both use the same tools of an argus with sample data, and what they hand in is scored on four counts"></picture>

- **Without a model** a script does each job in the fewest calls that work. It says nothing about how clever an agent is. It fails when a tool can no longer do its job, and it shows when answers grow, because an agent pays for every token it reads.
- **With a model** (`make bench-model S=agents`) the model gets the tools and finds its own way, once with the skill of the [plugin](../plugins/argus-knowledge-base/skills/argus/SKILL.md) and once without. The difference is what the skill is worth.
- **A source counts only when it was read.** An id that no tool gave the agent is made up, and the answer scores as unsourced.

It always runs in memory, also with `PG=1`.

## Running several loops at once

<picture><source media="(max-width: 1199px)" srcset="../docs/diagrams/bench-side-by-side-phone.svg">
<img src="../docs/diagrams/bench-side-by-side.svg" alt="Three agents each try an idea in a checkout of their own, and you keep the best one"></picture>

Runs share nothing but files under `runs/` and `.argus/`, so give each agent its own checkout (`git worktree add ../argus-a`) and let them run side by side. To check a change on a real Postgres, add `PG=1` to any target. Docker starts a scratch server on its own port, and `make db-stop` removes it. They search there too, and in memory without it.

## What is where

| Path | Holds |
| --- | --- |
| `main.go` | The program: flags, running suites side by side, the list of suites, the comparison, algorithms against each other |
| `evals/` | The suites on our own gold sets |
| `agents/` | The jobs for agents, and who does them |
| `public/` | The public benchmarks |
| `locomo/` | Questions about long conversations, answered by argus, and the piece that connects argus to another harness |
| `entries/` | An invented company of any size, to try [loading many entries](../docs/pages/entries.html) |
| `gold/` | The gold sets: documents with the schema and facts they state |
| `results/` | Committed results |
| `replay/` | Model answers kept on disk, and the budget |

To add a suite, write a function that returns its scores and add one entry to `suites` in `main.go`.
