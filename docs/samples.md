# Exploring a sample

An empty workspace shows little. A sample fills one with real documents, so you can ask, look back in time and settle a disagreement before you add a file of your own.

<picture><source media="(max-width: 1199px)" srcset="diagrams/sample-life-phone.svg">
<img src="diagrams/sample-life.svg" alt="You press a button, a namespace of its own is filled without a model, a tour shows you around, and one click deletes it"></picture>

## Open it

Press **Explore this sample** on the empty Overview, or **Explore a sample** under the namespace menu on any screen. It is ready after a few seconds and opens by itself.

- **It never mixes with your data.** The sample gets a namespace of its own.
- **It costs nothing.** Loading calls no model, and models stay off in that namespace until you turn them on in its settings.
- **It is there once.** Whoever asks again opens the same one.

![The first question of the tour, with its answer and the sentence it came from](img/workbench/sample-tour.png)

## What is in it

**NASA's Artemis program** is 28 press releases and articles of NASA, from April 2020 to December 2026, about flying people to the Moon again. They are a good test because so much in them changes: launch dates slip, a landing moves from one mission to the next, crews are named and offices change hands.

<picture><source media="(max-width: 1199px)" srcset="diagrams/sample-story-phone.svg">
<img src="diagrams/sample-story.svg" alt="A line of time with six things that NASA said about Artemis III, from a landing in 2024 to a flight in Earth orbit in 2027"></picture>

Each document is recorded as known from the morning after it came out. That is why you can ask what was believed in 2021, although you loaded all of it just now. Three releases were changed by NASA later, and count from the day of that change.

### Where the facts come from

The texts are word for word what NASA published. The facts were not made up, but they were not read on your machine either:

- **Read once, by a model.** Claude Opus 5.6 went through the 28 texts and wrote down what each one says, with the sentence that says it. Those notes are part of the sample.
- **Then treated like any other reading.** When you load the sample, each quote is looked up in its text, and the usual steps follow: matching names, ending what is replaced, and raising a disagreement. No model is called.
- **Checked.** A test fails when a quote is not in its text, word for word.

Without a model, the rules of Argus find little in such texts, because they need plain sentences. [Working without a model](without-a-model.md) says what to expect from your own files.

### Whose texts they are

Texts by NASA are generally not under copyright in the United States. What stands is word for word as published. Press contacts, links, pictures and the captions of pictures by companies were left out. Each document keeps the address it was published at. NASA has no part in Argus and does not endorse it.

Dana Whitlock, Owen Achterberg and Mira Solberg, who review things in it, are invented too. Their names carry the mark **sample**, and they are on no list of people: they cannot sign in, and you cannot assign anything to them.

## The tour

The bar at the top has nine stops. The first five ask a question, and the others open the right screen.

| Stop | What it shows |
| --- | --- |
| 1 | What is true now, with the sentence it came from |
| 2 | What was true on an earlier day |
| 3 | What was believed in 2021, before the dates slipped |
| 4 | How a launch date moved over the years |
| 5 | One question over all documents |
| 6 | Two releases that name two days, for you to settle |
| 7 | One person under two names, for you to join |
| 8 | The years played back |
| 9 | Alerts about what NASA changed |

You can hide the bar, and it remembers where you were.

## Delete it

**Delete the sample** in the same bar removes the namespace with its history, the files you added and the changes you made. Only a sample can be deleted this way. If you want to keep your changes, [clone it](cloning.md) first.

## Over the API

```bash
curl -u admin:admin localhost:8080/ui/samples                       # what there is, and where each one is loaded
curl -u admin:admin -X POST localhost:8080/ui/samples -H 'content-type: application/json' -d '{"id": "artemis"}'
curl -u admin:admin -X DELETE localhost:8080/ui/samples -H 'x-argus-namespace: artemis-1a2b3c'
```

Loading and deleting need the same right as making a namespace.

## Add another sample

A sample is one file in `internal/samples/data/`, and a folder beside it with the text of each document. The file holds an ontology, the names of the things in the texts, the documents with their facts, who is watched, and the tour.

- **Use published documents that you may pass on**, and name their address in `url`.
- **The id of a document starts with the day it came out**, such as `2024-01-09-new-dates`. Its text is the `.txt` file of that name, and starts with `# ` and the title.
- **A fact quotes its sentence.** `about`, `says` and `what` are the thing, the property and the value, and `quote` is copied from the text. It holds from the day of the document unless you give `from` or `to`.
- **Test it.** Add the answers of the tour to `internal/rest/samples_test.go`, then run `go test ./internal/samples ./internal/rest -run "Sample|Facts|Sources"`.
