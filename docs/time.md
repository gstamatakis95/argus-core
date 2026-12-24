# Time

Every fact in Argus has two dates: when it was **true in the world**, and when **we knew it**. Most systems keep only one, and then cannot tell "they changed their plan" from "we had it wrong".

<picture><source media="(max-width: 1199px)" srcset="diagrams/two-times-phone.svg">
<img src="diagrams/two-times.svg" alt="On 1 February we learned Globex uses Slack. On 10 June we learned they moved to Teams in May."></picture>

Both questions are useful. The first tells you what to do now. The second explains why someone did what they did at the time.

In the API these are `valid_at` (the world) and `tx_at` (our knowledge). Every read takes both, and leaving one out means now. In the workbench, the clock in the top bar moves every screen to another day.

## A change or a correction

<picture><source media="(max-width: 1199px)" srcset="diagrams/change-correction-phone.svg">
<img src="diagrams/change-correction.svg" alt="A change in the world keeps both facts, each in its own time. A correction replaces a wrong one."></picture>

<!-- site:clocks -->

Nothing is ever overwritten. An update closes the old version and adds a new one, so you can always go back.

## Where dates come from

The text, when it says so. "On Scale since March", "until the end of Q2" and "three weeks ago" are read relative to the date of the call. If the text says nothing, the date of the source counts.

A source without a date, or with one that is not on the calendar, gets the date of its file, or else the day it was added.

For something that has one value at a time, such as a plan, a new value ends the old one on the day the new one starts. The order in which files arrive does not matter. An end that a source states, that a denial gives or that a person sets stays where it is when a neighbouring value moves. Accepting an older value puts it before the current one and does not end it.

A thing can end and start again. "They use it", "they no longer use it" and a later "they use it" are three periods, each with its own sources.

## Deleting a source

Deleting a document also withdraws the facts that have no other source. A look at an earlier day still shows them. Adding `purge=true` destroys the text for good. It is the only operation in Argus that destroys information.

## Read more

- The **Timeline** screen plays the graph on both axes: [the workbench](workbench.md)
- In the archive: [the full design and its checks](archive/13-bitemporal.md), [dates read by a model](archive/15-valid-time-from-claude.md), [the timeline](archive/20-timeline.md)
