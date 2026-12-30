# Ontology

What kinds of things there are and how they can relate: classes, properties, and the rules that follow from them.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/ontology-ways-phone.svg">
<img src="../../docs/diagrams/ontology-ways.svg" alt="The ways an ontology changes"></picture>

## Words

| Word | What it means here |
| --- | --- |
| Class | A kind of thing, such as Customer. A class can have a broader one |
| Property | A relation between two things, or a value of one |
| Change set | Changes that were made together and can be undone together |
| Version | The ontology after a change set, with a number |
| Statement | A rule that people or agents add beside the ontology |

## Packages

| Package | What it does | Service | Tables in |
| --- | --- | --- | --- |
| `ontology/registry` | Changes classes and properties, keeps every version, checks and exports them | `RegistryService` | `registry` |
| `ontology/reasoner` | Works out what follows from the ontology, the statements and the facts, and explains why | `ReasonerService` | `reasoner` |

## Rules

- It knows nothing of facts, documents and answers. Whoever needs the ontology asks for it.
- Classes and properties change only through typed operations, each of which can be turned back.
- The two packages do not import each other.

## Read more

- [The ontology](../../docs/pages/ontology.html)
- [Versions](../../docs/pages/ontology-versions.html)
- [The reasoner](../../docs/pages/reasoner.html)
