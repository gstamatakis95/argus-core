# Review

People do not approve facts before they appear. Facts are live from the start, and people correct them when they have time.

![Unreviewed facts are live. A person accepts, corrects or rejects, and from then on agents leave it alone.](diagrams/review.svg)

The same four statuses apply to facts, entities and the ontology itself. Each correction also teaches the agents:

- a rejected fact is not added again
- two entities you keep apart are not joined again
- a wording you corrected is read the new way next time

You can see what was learned under **Guidance**, and take it back.

## What to look at next

A team has minutes, and agents write thousands of facts. The queue puts the facts first where a verdict helps most.

![Score the open facts, show the most useful one, a person decides, learn, and score again.](diagrams/learning.svg)

Reject three facts with the same wording and the others with that wording move to the top. Every fifth fact is picked at random. Without these spot checks the queue would only ever see suspects, and would come to believe that everything is wrong.

![The review queue. It says why it shows each fact.](img/active/03-queue.png)

The **Learning** screen shows how often the service saw a verdict coming, and how many wrong facts it thinks are left.

## Alerts

Watch an entity, a class or a property, and Argus tells you when it changes.

![A change is sorted by kind, then sent to those who watch, confirmed or own it.](diagrams/alerts.svg)

Each alert shows the old and the new value, the quote behind it, and why you got it. From there you can decide a contradiction, keep a fact that was about to end, or snooze.

## Working as a team

The workbench has roles, a shared queue, discussions, assignment, and proposals for changes to the ontology. If two people edit the same thing, the second is told before anything is lost.

## Read more

In the archive: [team features](archive/08-team-curation.md), [how the queue learns](archive/21-active-learning.md), [alerts](archive/17-change-alerts.md)
