# How it works

Argus reads what customers say and write, and turns it into a graph of facts that a team can use and correct. This page follows one call from start to finish.

<picture><source media="(max-width: 1199px)" srcset="diagrams/overview-phone.svg">
<img src="diagrams/overview.svg" alt="One sentence of a call becomes three facts. People correct them, and everyone can use them right away."></picture>

Three ideas hold everywhere:

- **Every fact has a receipt.** It keeps the exact words it came from, who said them and where. Without a quote there is no fact.
- **Nothing waits for a person.** Results are live as soon as they exist. People correct them when they have time.
- **A person's word is final.** Agents never overwrite a correction, and they learn from it.

<!-- site:year -->

## Two things are built

The **ontology** says which kinds of things exist and how they connect. The **facts** are the actual things. Agents work out both from the text. You can also start from an ontology of your own.

<picture><source media="(max-width: 1199px)" srcset="diagrams/ontology-and-facts-phone.svg">
<img src="diagrams/ontology-and-facts.svg" alt="The ontology has kinds such as Account, Tool and Plan. The facts have Globex, Teams and Scale."></picture>

## The four stages

<picture><source media="(max-width: 1199px)" srcset="diagrams/pipeline-phone.svg">
<img src="diagrams/pipeline.svg" alt="Read, learn the ontology, write the facts, keep it tidy. Each stage saves its result to Postgres."></picture>

### 1. Read

Files become plain passages that remember their place in the source, so a fact can point back to the exact words. Email addresses, card numbers, social security numbers and phone numbers are replaced with stand-ins before a model sees the text.

### 2. Learn the ontology

First the agent reads openly and notes every kind of thing and every link it sees. Asked twice, a model words the same thing in two ways, so with a model the whole reading is done three times and the majority wins.

<picture><source media="(max-width: 1199px)" srcset="diagrams/three-readings-phone.svg">
<img src="diagrams/three-readings.svg" alt="Three readings. What two of them found is kept, what only one found is dropped."></picture>

<picture><source media="(max-width: 1199px)" srcset="diagrams/readings-agree-phone.svg">
<img src="diagrams/readings-agree.svg" alt="How much two runs agree on the links they find. One reading 0.75 and 0.65, two 0.86 and 0.84, three 0.93 and 0.87, four 0.93 and 0.89"></picture>

Why three? With one reading, two runs over the same calls agree on 65 to 75% of the links. With three it is 87 to 93%. A fourth adds almost nothing. All three together make learning the ontology about 28% dearer, not three times as dear, because the most expensive step costs the same either way.

Readings are matched by what they connect, not by their wording. "Works at" and "works for" are the same link when they join the same people to the same companies. Then synonyms are grouped. Two groups of words that name mostly the same things are compared directly, also when no single word gives it away. Kinds are put in a hierarchy, and rules are worked out, for example that an account has one plan at a time.

### 3. Write the facts

Now the agent reads again, with the ontology in hand, and writes down only what fits it. Each fact then has to pass:

1. **The quote check.** The words must really be in the source.
2. **Matching.** "Globex", "Globex Ltd" and "they" should lead to one entity.
3. **The rules.** The fact must fit the ontology.
4. **A confidence score.** Low scores are still shown, and go to the front of the review queue.

Each fact also gets one sentence that can be read on its own, without the source around it.

Sources can disagree about what somebody is. What a text says counts before the label in front of a turn in a call, and the kind that more documents state wins.

Only a fact that would break the ontology's rules is held back until someone decides. When a relation turns out to join other kinds of things than it was made for, the review list asks about it once, not for every fact.

### 4. Keep it tidy

Sources overlap and disagree, so three passes run after every batch.

**Duplicates are joined.** Two entities are compared on more than their names.

<picture><source media="(max-width: 1199px)" srcset="diagrams/same-thing-phone.svg">
<img src="diagrams/same-thing.svg" alt="Key, name, shared facts and counter-evidence decide whether to join, ask a person or leave apart."></picture>

After each join the rest is compared again, so two entities that must stay apart cannot meet in a third one. A join can be undone: both entities get their own facts and evidence back, and what people changed since then stays.

**Old facts are ended.** When a newer source says "we moved from Slack to Teams", the Slack fact gets an end date. It is not deleted. If the dates are unclear, or a person confirmed the older fact, a person is asked instead.

**Entities are summarised.** Each sentence of a summary cites its facts. A sentence that cites nothing is dropped.

## With or without a model

Every step has a version made of rules that runs offline and costs nothing. A model does the reading better, and the rules are always there to fall back on. You choose for the whole service, for one namespace or for a single request. [Without a model](without-a-model.md) shows what stands in for it at each step.

## Read more

- [Time](time.md): what happens when the world changes, and when we were wrong
- [Review](review.md): how corrections work
- [Swapping an algorithm](algorithms.md): the choices at each step, with their numbers

Papers this builds on: [EDC](https://arxiv.org/pdf/2404.03868) (extract openly, define, then group), [KGGen](https://arxiv.org/html/2502.09956v2) and [AutoSchemaKG](https://arxiv.org/pdf/2505.23628) (a schema out of the text itself), [OLLM](https://arxiv.org/pdf/2410.23584) (building the hierarchy), [GoLLIE](https://arxiv.org/html/2310.03668v5) and [SPIRES](https://arxiv.org/html/2304.02711v2) (reading with the ontology in hand), and [Graphiti](https://github.com/getzep/graphiti) (facts with two times).
