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
curl -u admin:admin -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/IsPartOf \
  -d '{"part": "Piston", "whole": "Vehicle"}'
```

Agents have the same questions as MCP tools: `is_a`, `is_part_of`, `why`, `why_not`, `describe_term` and `check_data`.

## Adding statements

You can state single things, even about words the ontology does not have yet. "Piston is part of engine" is enough.

```bash
curl -u admin:admin -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/Assert \
  -d '{"statements": [{"partOf": {"part": "Piston", "whole": "Engine"}}]}'
```

Before anything is saved you see what would follow from it. A statement that causes a contradiction is refused unless you insist. With `dryRun` nothing is saved at all.

Statements can hold for a period. Each is judged at a time when it holds, together with the others that hold then. "Rex is a car" until 2005 and "Rex is a person" from 2005 do not contradict each other, even when nothing can be both at once.

One request can be judged at up to 20 such times. Statements that hold together share one, so a thousand statements that all hold today are fine. Thirty events that never overlap need two requests. The same limit holds when you retract statements.

## Checking and importing

- **Check data against rules.** `Validate` takes SHACL shapes, such as "every customer uses at least one tool", and lists the entities that break them. When a class and a relation share a label, `sh:class` means the class and `sh:path` the relation. Where both could be meant, use the id.
- **Import an ontology.** `Import` reads OWL in Turtle or RDF/XML. A namespace may have 2,000 letters, and the names it makes may take 64 MB in all, so a long namespace that is used very often is refused. It reports what it added, and what it had to skip and why. An ontology that Argus exported as OWL comes back with its enums, amounts of money and keys. Units, periods, locks and reviews do not come back. A key of one property goes to the ontology and is no rule for the reasoner.

## What the rules cover

Kinds follow the OWL 2 EL rules, single things the OWL 2 RL rules. A statement that the rules cannot use is refused with the reason, never ignored.

| Supported | Not supported |
| --- | --- |
| kind of, the same as and never both, "and", "some", "has value" | "or" on the right-hand side of a statement |
| "or" on the left-hand side. "only", "not" and "at most 0 or 1" on the right | "at least 2", "at most 2" and above, "exactly" |
| kinds, chains and opposites of relations, transitive, symmetric, asymmetric, irreflexive, functional, domains, ranges, keys | arithmetic on values, rules written in SPARQL |

- **It never says yes without a proof, but it can miss a yes.** What it misses mixes "only" or "at most" with existence.
- **"One plan per account" in the ontology is checked, not reasoned with.** As a rule it would turn two plans into one plan wherever a source named a second one. `Validate` reports it instead.
- **Values are compared by what they mean**, so `1` and `01` are the same whole number.
- **One model holds up to 2,000,000 derived facts.** A larger ontology is refused with that reason.

## How it is checked

| Checked against | Result |
| --- | --- |
| 1,500 small random worlds where the truth is known, in every test run | Nothing false was ever concluded, and every proof stands on its own |
| The [HermiT](http://www.hermit-reasoner.com/) reasoner, 960 random worlds | All 815 conclusions confirmed. HermiT found 8 more |
| The [ELK](https://github.com/liveontologies/elk-reasoner) reasoner on the Gene Ontology, 38,101 terms | The same 356,956 conclusions |
| The W3C test suites for SHACL Core, Turtle and RDF/XML, in every test run | All 98, 291 and 166 pass |

The W3C cases for OWL 2 cover far more than these rules are made for. A case the rules cannot handle is refused, which is not the same as a wrong answer.

| W3C cases for OWL 2 | Right | Missed | Refused | Wrong |
| --- | --- | --- | --- | --- |
| In the EL profile | 87 | 0 | 23 | 0 |
| In the RL profile | 98 | 0 | 17 | 0 |
| All of OWL 2 DL | 171 | 3 | 211 | 0 |

A case can be in both profiles, and both are part of the last row.
