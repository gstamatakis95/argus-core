# The reasoner

The reasoner answers questions whose answer is not written down but follows from what is.

<picture><source media="(max-width: 1199px)" srcset="diagrams/proof-phone.svg">
<img src="diagrams/proof.svg" alt="A piston is part of an engine, an engine is part of a car, a car is a vehicle. So a piston is part of a vehicle."></picture>

It works with rules only. No model is called, every yes comes with its proof, and "not known" is an answer of its own. Something that is missing never counts as a no.

## What you can ask

<picture><source media="(max-width: 1199px)" srcset="diagrams/three-replies-phone.svg">
<img src="diagrams/three-replies.svg" alt="Yes comes with a proof, no with the reason why it cannot be, and not known with what would make it a yes"></picture>

| Question | Call |
| --- | --- |
| Is A a kind of B? | `IsA` |
| Is A part of B? | `IsPartOf` |
| Why? | `Explain` gives every independent reason |
| Why not? | `WhyNot` gives statements that would make it true |
| What else follows about A? | `Describe` |
| Does anything contradict itself? | `Consistency` |

```bash
curl -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/IsPartOf \
  -d '{"part": "Piston", "whole": "Vehicle"}'
```

Agents have the same questions as MCP tools: `is_a`, `is_part_of`, `why`, `why_not`, `describe_term` and `check_data`.

## Adding statements

You can state single things, even about words the ontology does not have yet. "Piston is part of engine" is enough.

```bash
curl -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/Assert \
  -d '{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}'
```

Before anything is saved you see what would follow from it. A statement that causes a contradiction is refused unless you insist. With `dryRun` nothing is saved at all.

Statements can hold for a period. Each is judged at a time when it holds, together with the others that hold then. "Rex is a car" until 2005 and "Rex is a person" from 2005 do not contradict each other, even when nothing can be both at once.

One request can be judged at up to 20 such times. Statements that hold together share one, so a thousand statements that all hold today are fine. Thirty events that never overlap need two requests. The same limit holds when you retract statements.

## Checking and importing

- **Check data against rules.** `Validate` takes SHACL shapes, such as "every customer uses at least one tool", and lists the entities that break them. When a class and a relation share a label, `sh:class` means the class and `sh:path` the relation. Where both could be meant, use the id.
- **Import an ontology.** `Import` reads OWL in Turtle or RDF/XML. It reports what it added, and what it had to skip and why.

## What it does not do

It never says yes without a proof, but it can miss a yes. In a comparison with the HermiT reasoner it missed about 1 in 100, all in statements that mix "only" or "at most" with existence. Values are compared by what they mean, so `1` and `01` are the same whole number. Counting rules such as "at least two" are not supported.

## Read more

In the archive: [supported OWL and SHACL, limits, and how it was checked](archive/24-reasoner.md)
