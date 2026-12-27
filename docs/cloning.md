# Cloning a namespace

A clone is a copy of a whole namespace under a new name. Use it to try an idea without touching the original, or to go back to what was known on an earlier day and continue from there.

<picture><source media="(max-width: 1199px)" srcset="diagrams/clone-moments-phone.svg">
<img src="diagrams/clone-moments.svg" alt="One namespace on a line of time. The clone from 15 October holds one fact, the clone from 30 November holds two"></picture>

A clone keeps its history up to its moment, with the same ids and authors. You can still ask it what was known before then.

## Make one

In the workbench, press **Clone** under the namespace menu. Pick now or an earlier moment. **Add another moment** makes more clones in one go, up to 20.

Over the API, the namespace you call from is the one that is cloned:

```bash
curl -u admin:admin -X POST localhost:8080/ui/namespaces/clone -H 'content-type: application/json' \
  -d '{"targets": [{"name": "today"}, {"name": "november", "as_of": "2026-11-30T00:00:00Z"}]}'
curl -u admin:admin localhost:8080/ui/namespaces      # the state of each: cloning, ready or failed
```

A namespace that was made today, such as the demo, has no November to go back to, so there only the clone of today works.

<picture><source media="(max-width: 1199px)" srcset="diagrams/clone-steps-phone.svg">
<img src="diagrams/clone-steps.svg" alt="You name the clones, a background job copies documents, then knowledge, then builds search, and the clone is ready"></picture>

## What is in it

| Copied | Not copied |
| --- | --- |
| Sources and their text | Money spent on models |
| Ontology, facts and reviews | Work that is still queued |
| Settings and alerts | The search index, which is built anew |
| All history up to the moment | Anything recorded after the moment |

The team is the exception. A clone always gets today's team, also when it is a copy of the past.

## When it is refused

If one clone in a request is refused, none of them is made.

- There is a namespace with the new name already, also when it is empty. A clone that failed can be made again under its name.
- The moment is in the future, or before the first record.
- The namespace is itself still being cloned, or it is a sample that is being deleted.

A clone also fails when somebody puts something in the new namespace before the copy begins. What they put there stays. It fails too when the original is empty by then.

## Deleting data

**Deleting or purging a source does not reach the clones that already exist.** If a text has to go everywhere, delete it in each clone too.

A clone of the past also brings back sources that were deleted since then. If a source was purged, its words are gone for good and the clone does not have them.
