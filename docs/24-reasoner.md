# 24. The reasoner

The reasoner answers questions over a namespace's ontology: "is A a kind of B", "is A a component of B", "why", "why not" and "what would this change". It also checks data against SHACL shapes and reads OWL documents in. Every answer comes from rules, with a proof. No question calls a model, so it works in a namespace that has models switched off.

It is phase 2 of the ontology registry ([23](23-go-port.md)). The code is in `internal/reasoner`, the contract in `proto/argus/reasoner/v1/reasoner.proto`.

[![Diagram: Where the reasoner sits](diagrams/24-reasoner/01-where.svg)](diagrams/24-reasoner/01-where.d2)

It reasons over three things:

- **The ontology**, read from the registry: classes, their hierarchy and disjointness, relations with their domains, ranges and opposites.
- **Statements** that people and agents add here: part-whole relations, a second parent, restrictions, chains of relations, keys, facts about individuals. They have their own table; the ontology is not changed.
- **The knowledge graph**, only for questions that name an entity: the entity and the facts within 3 steps of it (at most 500 entities).

## Partial statements

"Engine component of Car" is a complete statement here, even when none of the three names is in the ontology. A name can be an id, a label or an alias, in any case. A name that nothing else has becomes a term of its own, and a name that means two elements is refused with both ids.

```bash
curl -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/Assert -d '{
  "statements": [
    {"partOf": {"part": "Piston", "whole": "Engine", "relation": "component of"}},
    {"partOf": {"part": "Engine", "whole": "Car"}}
  ]}'
```

[![Diagram: Adding a statement](diagrams/24-reasoner/04-assert.svg)](diagrams/24-reasoner/04-assert.d2)

The answer lists what follows now and did not before, what no longer follows, the new terms, and any contradiction. A change that brings a contradiction is refused as a whole, unless the request says `POLICY_ACCEPT_ALL`. `dryRun` gives the same answer and writes nothing.

`Retract` ends a statement in transaction time. A question with an earlier `knownAt` still sees it, and `validAt` picks the statements whose validity covers that day.

## Questions

```bash
curl -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/IsPartOf \
  -d '{"part": "Piston", "whole": "Vehicle"}'
```

[![Diagram: Three answers](diagrams/24-reasoner/03-answers.svg)](diagrams/24-reasoner/03-answers.d2)

| Call | Question |
| --- | --- |
| `IsA` | Is every A a B? Is this entity a B? |
| `IsPartOf` | Is A part of B, for two classes, two entities or one of each? `relation` narrows it to one kind, such as "component of". `reading` in the answer says how it was read: `every` (every A is part of some B), `instance`, or `whole_has` (every B has an A as a part). |
| `Ask` | Does any one statement follow? |
| `Explain` | Every independent reason, each with the fewest statements it needs |
| `WhyNot` | Single statements that would make it follow, the ones with the fewest side effects first. Each has been tried, and none brings a contradiction. |
| `Describe` | Everything that follows about one term |
| `Consistency` | Contradictions, and classes that can have no instance. It covers the ontology and the added statements, not the whole graph. |

"Not known" is an answer of its own. A missing statement never counts as a no.

A proof reads from the conclusion down to statements, each step with its rule in plain words:

[![Diagram: A proof](diagrams/24-reasoner/02-proof.svg)](diagrams/24-reasoner/02-proof.d2)

Two relations are always there: "part of", which can be followed step by step, and its opposite "has part". A relation used in a part-whole statement becomes a kind of "part of". It does not become transitive itself: "component of" can be followed only when somebody states that it can.

## Checking data against shapes

`Validate` checks the entities of the graph against SHACL shapes, together with what follows from them. A shape that asks for a "part of" link is met by one that only follows, and an entity that is a Customer only by inference is checked as a Customer.

[![Diagram: Checking data against shapes](diagrams/24-reasoner/06-validate.svg)](diagrams/24-reasoner/06-validate.d2)

The ontology's own shapes always count, unless `ownShapesOnly` is set. Your shapes come in the request, in Turtle. `ont:Customer` names a class or relation by id, label or alias, with underscores for spaces, and `id:Tixly` an entity:

```bash
curl -H 'content-type: application/json' localhost:8080/argus.reasoner.v1.ReasonerService/Validate -d '{
  "shapes": "[] a sh:NodeShape ; sh:targetClass ont:Customer ; sh:property [ sh:path ont:uses ; sh:minCount 1 ] ."}'
```

- All of SHACL Core is there. SHACL-SPARQL is not, and a shape that uses it is refused.
- A result that appears only because of something inferred has `afterReasoning`. `statedOnly` leaves inference out.
- The shapes are used for that request and not stored.
- One request covers at most 200,000 triples. `names` checks a few entities.

## Importing an OWL document

`Import` reads an ontology in Turtle or RDF/XML and makes it part of the namespace's own. `dryRun` gives the full report and writes nothing.

[![Diagram: Importing an OWL document](diagrams/24-reasoner/07-import.svg)](diagrams/24-reasoner/07-import.d2)

```bash
jq -Rs '{document: ., source: "org.ttl", dryRun: true}' org.ttl |
  curl -H 'content-type: application/json' -d @- localhost:8080/argus.reasoner.v1.ReasonerService/Import
```

- **What goes where.** Classes, and relations with a named domain and range, go to the ontology, so extraction uses them. The rest becomes statements: a second parent, restrictions, chains, facts about individuals.
- **What is already there is kept.** A term is matched by its id or its label. Its parent, definition and cardinality in the ontology do not change.
- **Nothing is dropped silently.** An axiom that the rules cannot use is in `skipped` with a reason. Annotations are only counted. `owl:imports` is not followed, because the service does not fetch documents.
- **All or nothing.** A document that brings a contradiction is refused, unless the request says `POLICY_ACCEPT_ALL`.
- **Again is safe.** Importing the same document a second time adds nothing.
- **Limits.** 16 MB, and 20,000 terms and axioms together. Lists in the answer stop at 500 entries; the counts are complete.

Six published ontologies, each imported into an empty namespace on 22 December 2026:

| Ontology | Terms | Added to the ontology | Statements | Skipped | Time |
| --- | --- | --- | --- | --- | --- |
| Pizza (Protégé tutorial) | 112 | 102 | 202 | 32 | refused, see below |
| Wine (W3C OWL guide) | 251 | 82 | 596 | 46 | 0.1 s |
| FOAF | 84 | 57 | 64 | 0 | 0.05 s |
| W3C Organization | 55 | 42 | 24 | 4 | 0.03 s |
| Gene Ontology, generic slim | 149 | 140 | 39 | 0 | 0.1 s |
| Cell Ontology, blood and immune slim | 1,242 | 1,105 | 2,299 | 66 | 1.8 s |

Pizza is refused by default for the right reason. Its authors put in two classes that can have no instance, IceCream and CheesyVegetableTopping, to show what a reasoner finds, and those are the two that `Import` names.

## In the workbench

The Reasoner screen has a tab for each kind of work: a question with its proof, the statements people added, the SHACL check, and the import. Every change is shown with its consequences first, and nothing is written until you confirm it.

![The Reasoner screen: a question, its answer and the proof](img/reasoner.png)

The screen calls `ReasonerService` directly, as JSON. In the lab those calls follow the same rules as the rest of the workbench: the API token when one is set, and the role of the team member (a change needs a steward). A deployment with its own sign-in checks `ontology.read` and `ontology.edit` instead.

## For agents

Six tools ask the same questions over MCP (`/mcp`, `argus mcp`) and `AskService.CallTool`. They only read, take `valid_at` and `tx_at`, and call no model.

| Tool | Answers |
| --- | --- |
| `is_a`, `is_part_of` | yes, no or unknown, with the proof as lines of text and the statements it rests on |
| `why` | every independent reason |
| `why_not` | statements that would make it follow, or what rules it out |
| `describe_term` | everything that follows about a class or an entity |
| `check_data` | the SHACL check, with shapes of the agent's own if it has any |

A name that nothing has is an error for an agent, not "unknown", so a misspelt name does not read as an answer.

## What the rules cover

Classes use the OWL 2 EL rules and individuals the OWL 2 RL rules. A class expression that the rules cannot use where it stands is refused, never ignored.

| Supported | Not supported |
| --- | --- |
| subclass, equivalent and disjoint classes, and, some, has value | "or" on the right-hand side of a stated subclass |
| or (left-hand side); only, not, at most 0 or 1 (right-hand side) | at most 2 or more, at least 2 or more, exactly |
| kinds, chains and opposites of relations; transitive, symmetric, asymmetric, irreflexive, functional; domains, ranges, keys | arithmetic on values, SPARQL |

- **It never says yes without a proof, but it can miss a yes.** The rules are not complete for every mix of the forms above. In the comparison with HermiT below they missed about 1 in 100, all of them in statements that mix "only" or "at most" with existence.
- **Cardinalities and keys of the ontology are not used as rules.** As rules they would make two entities one wherever extraction found a value too many. `Validate` checks the cardinalities instead; SHACL Core has no word for keys.

## How it is checked

[![Diagram: How the engine is checked](diagrams/24-reasoner/05-checks.svg)](diagrams/24-reasoner/05-checks.d2)

- **Random worlds** (every test run): 1,500 small made-up worlds, 9 statements that are true in each, 12 questions each. Nothing false in a world may follow from its statements, and every proof must stand on its own statements.
- **HermiT** (by hand, it needs Java): 960 worlds of random statements. All 815 conclusions this engine drew are conclusions of HermiT too, and HermiT drew 8 more. `ARGUS_TEST_HERMIT=/path/to/HermiT.jar go test -run HermiT ./internal/reasoner/engine` runs a quarter of that; the jar is in the Python package owlready2.
- **ELK** (by hand, it needs Java): the whole Gene Ontology, 38,101 terms and 82,950 statements. Both reasoners draw the same 356,956 conclusions. See below.
- **W3C test cases for OWL 2** (every test run): no wrong answer. See below.
- **W3C test suites for the readers and SHACL** (every test run): all 98 tests of SHACL Core, all 291 of Turtle and all 166 of RDF/XML pass.
- **Speed**: building the model of 10,000 classes with 13,000 statements takes about 50 ms on one core. Models are kept by their statements, so the same question again only reads the statements.

### The W3C test cases for OWL 2

The suite covers all of OWL 2, which is more than these rules are for. So a test can end in four ways: right, wrong, missed (everything was read, and a yes was not found), or refused (the test uses something the rules do not know, and the reader or the engine says so).

| Tests | Right | Missed | Refused | Wrong |
| --- | --- | --- | --- | --- |
| Within the OWL 2 EL profile | 87 | 0 | 23 | 0 |
| Within the OWL 2 RL profile | 98 | 0 | 17 | 0 |
| All within OWL 2 DL | 171 | 3 | 211 | 0 |
| Beyond OWL 2 DL | 186 | 12 | 87 | 1 (disputed) |

- A test can be in both profiles, and both are part of the third row.
- Most refusals are "or" on the right-hand side, negation on the left-hand side, restrictions on data values, classes that list their members, and counts above one. The suite was made to try these.
- The three that are missed need reasoning by cases: "everything is a C or not a C", De Morgan's law, and one satisfiability puzzle.
- The disputed one, `WebOnt-Ontology-003`, was proposed but never approved by the working group. It says that a car need not be an automobile right after both are declared the same class.
- Seven documents refer to others, which are not fetched. Tests that count only under the RDF-based semantics are left out, because the engine follows the direct semantics.
- Things without a name get one for the test. `Import` still lists them as skipped, because it could not recognise them the next time.

The suite found six gaps, which are closed: "nothing" was read as an ordinary class, "only" could never be answered with a yes, "some" together with "none" was not seen as a contradiction for a class, a statement that nothing exists was accepted, the relations that link everything or nothing were read as ordinary ones, and a link was taken for an annotation when only a later axiom said what kind of relation it uses.

### ELK on whole published ontologies

[ELK](https://github.com/liveontologies/elk-reasoner) is a widely used reasoner for OWL 2 EL and shares no code with this one. Both get the same statements, and 2,000 more classes of the form "part of some X", so that the comparison covers relations too. Then everything above every class is compared, in both directions.

[![Diagram: The comparison with ELK](diagrams/24-reasoner/08-elk.svg)](diagrams/24-reasoner/08-elk.d2)

| Ontology | Statements, with the 2,000 classes | Conclusions of ELK | Different here | Time to build the model |
| --- | --- | --- | --- | --- |
| Gene Ontology, as published | 84,949 | 356,956 | 0 | 5 s |
| Gene Ontology, without the stated parents of defined classes | 66,803 | 331,430 | 0 | 4 s |
| Uberon, as published | 95,858 | 339,733 | 0 | 46 s |
| Uberon, without the stated parents of defined classes | 75,204 | 315,853 | 0 | 44 s |

- Published ontologies already state what a reasoner found. The second row of each takes those parents away, so they have to be found again.
- The reader was checked on its own too: ELK on the Gene Ontology as read by the OWL API gives the same 355,356 conclusions as this reader and engine.
- **Uberon is over the limit of a deployment.** Its dense part-whole relations give more than the 2,000,000 derived facts one model may hold, and the engine refuses it with that reason. The limit was raised for this comparison only.
- Statements that ELK does not know are left out for both: ranges, "only", "not" and the like, opposites, and what is said about individuals.

```bash
ARGUS_TEST_ELK=/path/to/elk.jar ARGUS_TEST_ONTOLOGY=/path/to/go.owl go test -v -run ELK ./internal/reasoner/owl
```

`elk.jar` is in `elk-distribution-cli` 0.6.0 (group `io.github.liveontologies`) on Maven Central, `go.owl` at <http://purl.obolibrary.org/obo/go.owl> (release of 26 July 2026).
