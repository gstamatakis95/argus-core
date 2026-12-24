# Exploring a sample

An empty workspace shows little. A sample fills one with a year of invented customer calls, so you can ask, look back in time and settle a disagreement before you add a file of your own.

<picture><source media="(max-width: 1199px)" srcset="diagrams/sample-life-phone.svg">
<img src="diagrams/sample-life.svg" alt="You press a button, a namespace of its own is filled by rules, a tour shows you around, and one click deletes it"></picture>

## Open it

Press **Explore this sample** on the empty Overview, or **Explore a sample** under the namespace menu on any screen. It is ready after a few seconds and opens by itself.

- **It never mixes with your data.** The sample gets a namespace of its own.
- **It costs nothing.** Sources are read by rules, and models stay off in that namespace until you turn them on in its settings.
- **It is there once.** Whoever asks again opens the same one.

![The first question of the tour, with its answer and the sentence it came from](img/workbench/sample-tour.png)

## What is in it

**SaaS customer calls** is a year at a company that sells a help desk: 33 calls, tickets and notes about ten customers. The days are counted from the day you load it, so the story always ends today.

<picture><source media="(max-width: 1199px)" srcset="diagrams/sample-story-phone.svg">
<img src="diagrams/sample-story.svg" alt="A line of time with six events, from a table of eight customers a year ago to a contract that ends in nine days"></picture>

Each source is recorded as known from the morning after its day. That is why you can ask what was believed in spring, although you loaded all of it just now.

Dana Whitlock, Owen Achterberg and Mira Solberg, who review things in it, are invented too. Their names carry the mark **sample**, and they are on no list of people: they cannot sign in, and you cannot assign anything to them.

## The tour

The bar at the top has nine stops. The first five ask a question, and the others open the right screen or add a file.

| Stop | What it shows |
| --- | --- |
| 1 | What is true now, with the sentence it came from |
| 2 | The same question about an earlier day |
| 3 | What was believed before a colleague corrected it |
| 4 | How a number changed over the year |
| 5 | One question over all customers |
| 6 | Two sources that disagree, for you to settle |
| 7 | The year played back |
| 8 | An alert about a contract that ends |
| 9 | One more call, read while you watch |

You can hide the bar, and it remembers where you were.

## Delete it

**Delete the sample** in the same bar removes the namespace with its history, the files you added and the changes you made. Only a sample can be deleted this way. If you want to keep your changes, [clone it](cloning.md) first.

## Over the API

```bash
curl -u admin:admin localhost:8080/ui/samples                       # what there is, and where each one is loaded
curl -u admin:admin -X POST localhost:8080/ui/samples -H 'content-type: application/json' -d '{"id": "saas-calls"}'
curl -u admin:admin -X DELETE localhost:8080/ui/samples -H 'x-argus-namespace: saas-calls-1a2b3c'
```

Loading and deleting need the same right as making a namespace.

## Add another sample

A sample is one file in `internal/samples/data/`. It holds an ontology, sources, what people decided, who is watched, and the tour.

- A source has a `day`, counted from the day of loading. In a text, `{-120}` becomes a date and `{month-120}` its month.
- A text in which every line reads `Name (customer): words` or `Name (internal): words` is a call. Anything else is a page.
- Write sentences that the rules can read, such as "Juniper Labs has 160 seats as of {-172}".
- Add the answers of its tour to the test in `internal/rest/samples_test.go`, then run `go test ./internal/rest -run Sample`.
