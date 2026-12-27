# Loading many entries

An **entry** is something that was written down with its dates: an event, the summary of a channel, a record of another system. Argus takes a hundred thousand of them and more. It keeps when each one holds, lets later ones cancel earlier ones, and answers questions from what is left.

<picture><source media="(max-width: 1199px)" srcset="diagrams/entries-load-phone.svg">
<img src="diagrams/entries-load.svg" alt="Your fetch code prints entries. argus load stores them, applies windows and cancellations, and reads the facts with a model, oldest first."></picture>

## An entry

One JSON object a line. Only `id` and `text` are needed.

```json
{"id": "ev-812", "kind": "event", "title": "Billing changes hands",
 "text": "Jonas Weber takes over the billing service from Maria Lopez.",
 "people": ["Jonas Weber", "Maria Lopez"], "tags": ["billing", "ownership"],
 "happened_at": "2026-04-01", "valid_from": "2026-04-01", "cancels": ["ev-377"],
 "data": {"channel": "C042"}}
```

| Field | What it means |
| --- | --- |
| `happened_at` | When it happened. "Yesterday" in the text counts from here |
| `recorded_at` | When it was written down. Used when `happened_at` is missing |
| `valid_from`, `valid_to` | The window in which it holds. `valid_to` is the first moment it no longer holds. Without them it holds from `happened_at` on, with no end |
| `people`, `tags` | Searched and read together with the text |
| `cancels` | The entries it cancels, see below |
| `data` | Anything else. It is kept and not read |

Every time is a day, or an instant with its zone, such as `2026-04-01T09:30:00Z`. An entry with a time that is none, or with an end before its start, is refused by name. The rest of the load goes on.

## Windows and cancellations

<picture><source media="(max-width: 1199px)" srcset="diagrams/entries-windows-phone.svg">
<img src="diagrams/entries-windows.svg" alt="An entry stops holding at its own end, when a later entry cancels it, or from the start when it was wrong."></picture>

| In `cancels` | The other entry |
| --- | --- |
| `"ev-377"` | ends when this one starts |
| `{"id": "ev-377", "from": "2026-04-15"}` | ends on that day |
| `{"id": "ev-377", "void": true}` | was wrong and never held |

The facts follow their entries. When an entry ends, the facts that only it supports end with it, and a fact that another entry still supports stays. Nothing is erased: a question about an earlier day, or about [what was known then](time.md), still finds it.

Two things to know:

- When the cancelling entry changes or is deleted, its cancellation goes with it, and the other entry holds again.
- A property with one value at a time, such as an owner, does not go back by itself. When a stand-in for two weeks ends, nobody is the owner until an entry says who is.

## Fetching your data

Your code fetches, Argus does the rest. In any language, print the lines:

```bash
cp examples/entries/argus.yaml argus.yaml                                    # the models, see below
python examples/entries/fetch.py | argus load --source events --sample 50 -  # what will it cost?
python examples/entries/fetch.py | argus load --source events -              # all of it
```

[fetch.py](../examples/entries/fetch.py) is a start with two places marked TODO: the call to your API, and how one of its records becomes an entry. If your records are lines of JSON already, a [jq](https://jqlang.org) expression does the second part:

```bash
argus load --source events --map '{id: .key, text: .body, valid_from: .start, valid_to: .end}' records.jsonl
```

In Go, implement `entries.Source` from `ports/entries` and hand it to `load.Run`. It is asked for the entries after a cursor, so it can go on in the middle:

```go
type events struct{ api *Client }

func (events) Name() string { return "events" }

func (s events) Entries(ctx context.Context, after string) iter.Seq2[entries.Entry, error] {
	return func(yield func(entries.Entry, error) bool) {
		for r, err := range s.api.List(ctx, after) {
			if !yield(entries.Entry{ID: r.Key, Text: r.Body, ValidFrom: r.Start, ValidTo: r.End}, err) {
				return
			}
		}
	}
}
```

## The load

| Flag | What it does |
| --- | --- |
| `--sample 50` | Reads 50 entries, spread over all of them, and tells what the rest would cost in dollars and hours |
| `--budget 20` | Stops reading at 20 dollars, the discovery of the ontology included. The entries stay, and a later load reads on |
| `--store-only` | Stores and cancels, and reads no facts. Search and questions work on the passages already |
| `--discover 40` | When there is no ontology yet, proposes one from 40 entries first |
| `--tenant`, `--namespace` | Where to load. A namespace for each try keeps them apart |

A load can be stopped and started again. Entries that are there and did not change are passed over, and each entry is read once.

**Speed.** Measured with 20,000 short entries on Postgres and four cores: storing did about 340 entries a second, and writing the facts took 25 milliseconds an entry, one after the other. Neither slowed down on the way, so 200,000 should take ten minutes and an hour and a half. The model runs beside that, `workers` calls at once, and is what you will wait for: 200,000 calls of 5 seconds each take 35 hours with 8 workers and under 5 with 64. Raise `settings.algorithms.reader.params.workers` as far as your provider allows. Use Postgres for more than a few thousand entries, `memory://` is for trying things.

With those 20,000 entries a question took about 0.05 seconds without a model, 0.15 for a day in the past, and finding the best passages 0.2 seconds more. The first question after a start also builds the passage index, which took 6 seconds. Finding passages and building the index grow with the number of entries.

## The models

[examples/entries/argus.yaml](../examples/entries/argus.yaml) names a model for each step, through the [LLM Gateway](llm-gateway.md): a cheap one that reads every entry, and others that check, rank and answer. The [reranker](ask-and-search.md#the-reranker) called `model` goes through the gateway too, so its calls count against the same budget.

Your entries are sent to the provider that you choose there. With no provider at all everything still works, with the [rules](without-a-model.md) reading and answering.

## Asking

<picture><source media="(max-width: 1199px)" srcset="diagrams/entries-answer-phone.svg">
<img src="diagrams/entries-answer.svg" alt="A question gets the facts and the passages that hold on its day. The reranker keeps the best passages and a model answers."></picture>

With `ask.writer: model` the model reads the facts and the best passages, each with the period in which it holds. When something is missing it may search once more in its own words. `ask.passages` says how many passages it gets, and 0 leaves them out. Every sentence cites its source.

## Trying it for free

An invented company, with owners that change, freezes that end and handovers that are taken back, costs nothing at any size:

```bash
go run ./benchmarks/entries                    # 2,000 entries in memory, and how many answers were right
go run ./benchmarks/entries -write runs/world  # entries.jsonl for argus load, and questions.jsonl
```

To ask your own questions again after every change, and have a model grade the answers, use [answer tests](answer-tests.md).
