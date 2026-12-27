# Time

Every fact in Argus has two dates: when it was **true in the world**, and when **we knew it**. Most systems keep only one, and then cannot tell "they changed their plan" from "we had it wrong".

<picture><source media="(max-width: 1199px)" srcset="diagrams/two-times-phone.svg">
<img src="diagrams/two-times.svg" alt="On 1 February we learned Globex uses Slack. On 10 June we learned they moved to Teams in May."></picture>

Both questions are useful. The first tells you what to do now. The second explains why someone did what they did at the time.

<!-- site:clocks -->

In the API these are `valid_at` (the world) and `tx_at` (our knowledge). Every read takes both, and leaving one out means now. In the workbench, the clock in the top bar moves every screen to another day.

## A change or a correction

<picture><source media="(max-width: 1199px)" srcset="diagrams/change-correction-phone.svg">
<img src="diagrams/change-correction.svg" alt="A change in the world keeps both facts, each in its own time. A correction replaces a wrong one."></picture>

Nothing is ever overwritten. An update closes the old version and adds a new one, so you can always go back.

## The changelog of a fact

**Changelog** next to any fact lists what changed about it, newest first: the old and the new value, when, who did it, why, and the quote that caused it. The page of a fact shows it too.

<picture><source media="(max-width: 1199px)" srcset="diagrams/changelog-phone.svg">
<img src="diagrams/changelog.svg" alt="Four entries about the plan of Globex, read from the versions of three facts."></picture>

A new value is a new fact, so the list follows the property and not one fact alone. For a plan or a number of seats you see every value it ever had. Something that can have many values at once, such as the features in use, starts with the one you opened, and one click shows them all.

![The changelog of a seat count, from the first value to a correction](img/timeline/changelog.png)

In the API it is `GET /temporal/plane/{entity_id}/{property_id}`, and agents call it `get_property_history`. The history of one fact alone is `GET /temporal/history/fact/{id}`.

## Where dates come from

The text, when it says so. "On Scale since March", "until the end of Q2" and "three weeks ago" are read relative to the date of the call. If the text says nothing, the date of the source counts.

| In a call on 10 June 2026 | Read as |
| --- | --- |
| "on Scale since March" | from 1 March 2026 |
| "until the end of Q2" | up to and including 30 June |
| "three weeks ago they moved to Scale" | from 20 May |
| "from 1 May to 30 June" | 30 June itself is not included. With "through 30 June" it is |
| "for the last two months" | from 10 April |
| "no longer" without a date | ends on the day of the call |

A date only counts when a word such as "since" ties it to the fact. A date that is the fact itself, such as a renewal date, never says when the fact holds.

A model can also find a time in another sentence, or in the answer of the other speaker. It has to quote the words that give the time. When those words are not in the text, its date is thrown away and the rules read the sentence.

A source without a date, or with one that is not on the calendar, gets the date of its file, or else the day it was added.

For something that has one value at a time, such as a plan, a new value ends the old one on the day the new one starts. The order in which files arrive does not matter. An end that a source states, that a denial gives or that a person sets stays where it is when a neighbouring value moves. Accepting an older value puts it before the current one and does not end it. Rejecting a value brings back what it had ended. A value without a date that you accept holds from that day, so it ends the one before it.

A thing can end and start again. "They use it", "they no longer use it" and a later "they use it" are three periods, each with its own sources.

## A source that ends

A document can say from when to when it holds, and which earlier documents it cancels. Its facts then hold no longer than it does. [Loading many entries](entries.md#windows-and-cancellations) shows how.

## Deleting a source

Deleting a document also withdraws the facts that have no other source. A look at an earlier day still shows them. Adding `purge=true` destroys the text for good, together with its quotes (also those in the [review](review.md) and behind the classes and properties that discovery proposed), the values that only this document gave and every summary that quotes it, in all earlier versions too. The names of entities stay, and so does what a person wrote or confirmed. The name of the file stays too, because it is the reference of the source, so do not put a secret in it. It is the only operation in Argus that destroys information.

## Read more

- The **Timeline** screen plays the graph on both axes: [the workbench](workbench.md)
- [Ask and search](ask-and-search.md#which-day-is-meant): which day a question means
