# Benchmarks

Everything that scores Argus is in this folder, behind one program. You change the code, run `make bench`, and read what moved.

```bash
make bench                              # the loop while you work, about 5 seconds
make bench S="saas temporal"            # only these suites
make bench-full NOTE="stricter merges"  # every offline suite and gate, about a minute
make bench-save                         # full run, then make its scores the committed ones
```

These need Go and nothing else. The data stays in memory, no model is called, and nothing is downloaded. The same code gives the same scores every time, so a number that moved was moved by your change.

![Change the code, run make bench, compare with the committed scores. If something got worse, fix it and go again](../docs/diagrams/bench-loop.svg)

## Reading the output

Each suite is compared with its committed results in `results/`. The program ends with one line and an exit code:

| Exit code | Meaning |
| --- | --- |
| 0 | Nothing got worse. Known failures, which the committed results fail too, are listed and allowed |
| 1 | A gate that passed now fails, or a score dropped by more than 0.01 |
| 2 | The run itself failed |

`ARGS="--all"` prints every score, not only the ones that moved. `make bench-history` lists your last runs with their notes. Full results of the last run are in `runs/bench/`, which is not committed.

When a change makes scores better on purpose, run `make bench-save` and commit the diff of `results/` with the change. The diff is the review.

## The suites

| Suite | What it asks | In `make bench` |
| --- | --- | --- |
| `saas`, `insurance` | Are the schema and facts read from calls and pages right, grounded and stable? | Extraction scores only |
| `knowledge` | Are duplicates merged, contradicted facts retired, summaries correct? | Yes |
| `alignment` | Is the ontology matched to the right schema.org and FIBO terms? | Yes |
| `temporal` | Does the graph answer what was true when, and what was believed when? | No |
| `review` | How fast does the review queue find the wrong facts? | No |
| `dates` | Does a model read from talk when a fact held? | Only with a model |
| `dialogre`, `redocred`, `text2kg`, `sgd`, `llms4ol` | How does Argus score on public data? | No, use `make bench-public` |

Public data is downloaded on first use and never committed. DialogRE and the WebNLG sentences of Text2KG are licensed for non-commercial research only.

## Reading with a real model

```bash
make bench-model S=dates BUDGET=0.50
```

This costs money. The run refuses calls that would pass `BUDGET`, which is 1 dollar unless you set it. Every answer is kept in `.argus/answers`, so running again pays only for prompts that changed. Delete that folder to ask everything again. `spend.json` in it holds the total so far.

## Running several loops at once

![Three agents each try an idea in a checkout of their own, and you keep the best one](../docs/diagrams/bench-side-by-side.svg)

Runs share nothing but files under `runs/` and `.argus/`, so give each agent its own checkout (`git worktree add ../argus-a`) and let them run side by side. To check a change on a real Postgres, add `PG=1` to any target. Docker starts a scratch server on its own port, and `make db-stop` removes it.

## What is where

| Path | Holds |
| --- | --- |
| `main.go`, `run.go`, `suites.go`, `report.go` | The program: flags, running suites side by side, the list of suites, the comparison |
| `evals/` | The suites on our own gold sets |
| `public/` | The public benchmarks |
| `gold/` | The gold sets: documents with the schema and facts they state |
| `results/` | Committed results |
| `replay/` | Model answers kept on disk, and the budget |

To add a suite, write a function that returns its scores and add one entry to `suites.go`.
