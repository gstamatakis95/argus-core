# Ontology versions

Every change to an ontology goes into a log and makes a new version. A read does not replay that log, so it stays fast however long the history gets.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ontology-speed-phone.svg">
<img src="diagrams/ontology-speed.svg" alt="Time to read the latest ontology: 5 ms to 0.6 ms with 100 changes, 11 s to 2.6 ms with 10,000."></picture>

## Reading

<picture><source media="(max-width: 1199px)" srcset="diagrams/ontology-read-phone.svg">
<img src="diagrams/ontology-read.svg" alt="A read takes the copy in memory and asks the change log whether anything is newer. Nearly always nothing is."></picture>

- Each read asks Postgres one small question, so it always sees the latest committed change, also one made by another server.
- When many requests arrive just after a change, one of them applies it and the others share the result.
- The ontology you get from `Store.Ontology` is shared. Call `Copy` before you change it. Applying an op to the shared one is an error.

## Writing

<picture><source media="(max-width: 1199px)" srcset="diagrams/ontology-copies-phone.svg">
<img src="diagrams/ontology-copies.svg" alt="The change log is kept for good. Full copies are made with every change, and older ones thin out."></picture>

- The change and the full copy are saved in one transaction, so they cannot disagree.
- Writers of one namespace take turns. A reader that has seen a change has therefore seen every change before it.
- A copy is kept for good when at least 500 ops passed since the last kept one, and more for a large ontology. Without this, storage would grow with the square of the history.
- Copies are derived data. Deleting them loses nothing, and the next read is only slower. A cloned namespace does not need them.
- A copy can be missing: after an upgrade of Argus that changed how changes are applied, or on the day a planned change takes effect. The first read of the latest version then replays the log and stores the copy, so the next one is fast again.

### After an upgrade that changes how changes are applied

The log itself is never rewritten, and every version is worked out from it with the current rules. Two traces of the old rules can stay:

- **History rows.** A class or property that was merged under the old rules keeps the old disjoint classes and key in its history until it changes the next time. The ontology itself is right.
- **Taking back an old merge.** The undo of a change is stored with the change. Undoing a merge from before the upgrade therefore restores what the old rules had changed. A key that was moved, or a disjoint pair that was dropped, only under the new rules stays as it is.

## Taking a change back

- The ontology goes back, and so do the entities and facts that a merge, a split or a retirement had moved or withdrawn. What somebody changed since then stays as it is.
- Undoing an undo brings the change back.
- An undo that would break the ontology is refused, also with `force`. An example is a class that would be its own ancestor.
- The ontology and its data change in one transaction. If one part fails, nothing has changed.

## Past dates and planned changes

The log can be asked for an old version, for what we believed at some time, and for what was true on some day. All of them give exactly what a replay from the first change gives. `TestReadsEqualTheReplay` checks this on random histories.

A change can be planned for a later day. An edit that works today but would clash on that day is refused with the code `planned`, so the planned change wins. When an agent made the edit, it goes to the [review](review.md) queue under "Clashes with a planned change".

<picture><source media="(max-width: 1199px)" srcset="diagrams/planned-change-phone.svg">
<img src="diagrams/planned-change.svg" alt="The planned rename wins. The later edit with the same label is refused and goes to review."></picture>

Merging, splitting and retiring cannot be planned, because they move entities and facts, and those move at once. Do them on the day itself.

A copy of the ontology remembers for which days it is right, and a read on another day uses an earlier copy.

## Measurements

One machine with 4 cores, Postgres on the same machine, 22 December 2026. In these logs 7 of every 10 changes add a class or a property.

| Changes in the log | One read before | One read now | Old version now | Past belief now | One write before | One write now |
| --- | --- | --- | --- | --- | --- | --- |
| 100 | 4.7 ms | 0.6 ms | 1.7 ms | 1.6 ms | 7 ms | 5 ms |
| 1,000 | 120 ms | 1.0 ms | 3.1 ms | 2.2 ms | 126 ms | 11 ms |
| 10,000 | 11 s | 2.6 ms | 9.0 ms | 6.8 ms | 10 s | 60 ms |

The averages are over 200 calls now and 5 calls before. They include the first call, which finds nothing in memory.

Requests for one class over HTTP at a fixed rate, 1,500 requests, while a writer changes the ontology ten times a second:

| Changes in the log | 100 per second, median | 100 per second, p99 | 500 per second, median | 500 per second, p99 |
| --- | --- | --- | --- | --- |
| 100 | 2.3 ms | 3.8 ms | 1.8 ms | 3.8 ms |
| 1,000 | 2.6 ms | 4.4 ms | 1.9 ms | 3.7 ms |
| 10,000 | 3.4 ms | 12.5 ms | 2.3 ms | 10.7 ms |

Before, 1,000 changes at 100 requests per second had a p99 of 15 seconds and kept getting worse.

**The limit that is left is writing.** A write stores the whole ontology, and writers of one namespace take turns. That allows about 200 change sets a second for a small ontology and about 17 for one with 7,000 classes and properties. One change set can hold many changes, and namespaces do not wait for each other.

```bash
go test ./internal/registry -run xxx -bench 'Ontology|Apply' -benchtime 200x
go test ./internal/registry -run xxx -bench Serve -benchtime 1500x
```
