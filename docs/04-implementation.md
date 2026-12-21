# Implementation: what was built and how it differs from the design

This is the as-built companion to the three design docs. Scores are in [05-evaluation-report.md](05-evaluation-report.md).

## The service in one picture

[![Diagram: The service in one picture](diagrams/04-implementation/01-service-one-picture.svg)](diagrams/04-implementation/01-service-one-picture.d2)

| Module | Role |
| --- | --- |
| `ingest.py` | Parsers for transcripts and Confluence storage format, redaction, chunking, revisions, directory and Confluence connectors |
| `ontology.py` | Classes, properties, typed invertible ops, locks, semantic version bumps, diff |
| `store.py` | Tables, the op log, folding the log into an ontology version, entities, assertions, evidence, rules |
| `backends/` | The model steps behind one protocol: `heuristic.py` (offline rules) and `claude.py` (Claude models) |
| `extraction.py` | Schema view for the extractor, the grounding filter |
| `discovery.py` | Canonicalisation, hierarchy and constraint induction, proposal as a change set |
| `population.py` | Schema mapping, entity resolution, validation, calibrated confidence, commit or queue |
| `review.py` | Change-set decisions, review items, human ops, revert, migration, curator, rules from feedback |
| `validate.py`, `export.py` | Tier 3 checks (native, lock replay, pySHACL); OWL, SHACL, LinkML, JSON Schema, RDF graph |
| `api.py`, `static/`, `mcp_server.py`, `cli.py`, `service.py` | HTTP API, review UI, MCP tools, command line, shared use cases |
| `explore.py`, `static/app/` | Read models and extra writes under `/ui`, and the workbench UI that uses them ([06-workbench.md](06-workbench.md)) |
| `evals/` | Gold generator, alignment, metrics, harness, reviewer simulation, gates, regression test, report |
| `evals/bench/` | Public benchmarks: loaders, metric adapters, the registry behind `ontosvc bench`, the judge audit and the report ([07-public-benchmarks.md](07-public-benchmarks.md)) |

## Discovery loop

[![Diagram: Discovery loop](diagrams/04-implementation/02-discovery-loop.svg)](diagrams/04-implementation/02-discovery-loop.d2)

With a model backend, discovery adds a consolidation stage between extraction and observation. It was added after the first live run, where pairwise merge checks alone left several properties per relation (see [05-evaluation-report.md](05-evaluation-report.md)).

[![Diagram: Discovery loop](diagrams/04-implementation/03-discovery-loop.svg)](diagrams/04-implementation/03-discovery-loop.d2)

- The passes only add merge edges, parent candidates and value-word marks. Evidence thresholds, lock checks, reviewer rules (`cannot_merge`, forbidden terms) and the validity check on a copy still decide what is applied.
- A predicate is keyed by wording and type signature, so "belongs to" between a ticket and an account and "belongs to" between a person and an account are separate candidates.
- Each pass is asked three times in parallel and only majority decisions are kept, which lowers run-to-run variance. `consensus_samples` on the backend sets the count.
- Since 16 December 2026 discovery with the Claude backend makes three complete readings of the corpus (its own extraction sample, one consolidation sample each) and merges them by majority vote in `consensus.py`, with labels, direction, domains and ranges decided on the pooled counts. This replaced the three-sample vote inside one reading and is what brought seed stability over its gate. `ONTOSVC_DISCOVERY_VIEWS` sets the number of readings (1 restores the single reading). The method, the rules and the measurements are in [09-consensus-discovery.md](09-consensus-discovery.md).
- The heuristic backend has no consolidation methods, so its path and its scores are unchanged.

A discovery run applies every valid op at once and records them as an `applied` change set. Nothing waits for a person. Review happens afterwards on the live schema, see the next section. Setting `ONTOSVC_REVIEW_MODE=gated` restores the older behaviour, where a change set stays `proposed` until someone decides it.

## Population loop

[![Diagram: Population loop](diagrams/04-implementation/04-population-loop.svg)](diagrams/04-implementation/04-population-loop.d2)

## The human loop is incremental, not a gate

Nothing a consumer needs waits for a person. Schema changes and facts are live when a run finishes. People then fix, modify, resolve and update at their own pace, and each of those actions is recorded as a human op, so it is locked against later agent runs and teaches a rule.

[![Diagram: The human loop is incremental, not a gate](diagrams/04-implementation/05-human-loop-incremental-not-gate.svg)](diagrams/04-implementation/05-human-loop-incremental-not-gate.d2)

What a review action does to a live change set:

| Action on an applied op | What happens | Tag on the element |
| --- | --- | --- |
| Confirm | Nothing changes; the op is marked accepted | ACCEPTED (for an added class or property) |
| Edit | Human ops on top of the applied one: rename, move, change domain or range, change cardinality. The element keeps its id, so its instances and facts stay attached | REVIEWED |
| Remove an added class or property | Deprecated by a human op. A removed class takes the properties that depend on it. Its instances move to the parent class, or are set aside with a re-type item when there is no parent. A duplicate can be merged into the element it duplicates instead | REJECTED |
| Take back a detail (alias, parent, key, disjointness, cardinality) | The previous value is restored by a human op, without undoing anything applied later | REVIEWED |

After any correction the service re-validates agent facts against the corrected schema. A fact that no longer fits is held with a violation item, a held fact that now fits is released, and values are re-normalised when a datatype changed. Facts a person confirmed or edited are never touched. Running population again (`repopulate: true` on the decision call) re-extracts with the corrected schema.

### Review tags

Every fact, entity, class and property carries one of four tags, returned as `review` by the API and the MCP tools and filterable with `?review=` on `/assertions` and `/entities`.

[![Diagram: Review tags](diagrams/04-implementation/06-review-tags.svg)](diagrams/04-implementation/06-review-tags.d2)

ACCEPTED and REVIEWED items are locked against agent runs. REJECTED items leave the live view and are kept for audit: a rejected fact is blocked from coming back, a rejected entity name is not created again, a rejected class or property is deprecated and not proposed again. Tags are set by the review actions above and can be set directly with `POST /review/tags`.

The only facts that wait are the ones that cannot be shown without breaking validity: a fact that violates the schema, or a second current value for a property that allows one, with no date to order them. In the four offline runs that was 0 to 2 facts per run.

Confirmed-as-is agent ops stay agent-authored and are not locked; edits and direct human ops are human-authored and lock what they touch. `validate.check_locks` replays the log and reports any agent op that modified a locked element; the count must be zero and is a hard gate.

## Versioning

[![Diagram: Versioning](diagrams/04-implementation/07-versioning.svg)](diagrams/04-implementation/07-versioning.d2)

The ontology at any version is the fold of the op log up to that version. A change set bumps the major number for merge, split, deprecate and domain or range changes, minor for additions and constraint changes, patch otherwise. Revert appends inverse ops; nothing is deleted.

## Model backends

| Step | Heuristic backend | Claude backend (default model) |
| --- | --- | --- |
| extract | regular expressions over sentences and tables, pronoun resolution from speaker turns | `claude-haiku-5-5` at medium effort, structured output, verbatim quote required, one gleaning pass that asks only for what the first pass missed (`ONTOSVC_GLEANINGS`) |
| verify, cluster entities, define | string checks | `claude-haiku-5-5` |
| same concept, choose parent, curate | identical keys, head nouns, command patterns | `claude-opus-5-5` (refusal fallback enabled) |
| consolidate type words, consolidate predicates | not available | `claude-opus-5-5`, high effort, one sample per reading, majority vote across the 3 readings (3 samples in one reading when `ONTOSVC_DISCOVERY_VIEWS=1`) |
| taxonomy for a given list of types (`propose_parents`) | not available | `claude-opus-5-5`, high effort, 3 samples, majority vote |
| tier 4 judge | not available | `claude-fable-5-2` on a sample |

Credentials: the Claude client is created with no arguments, so it uses whatever the environment provides: an API key, or Workload Identity Federation for a service account (`ANTHROPIC_FEDERATION_RULE_ID`, `ANTHROPIC_ORGANIZATION_ID`, `ANTHROPIC_SERVICE_ACCOUNT_ID`, `ANTHROPIC_IDENTITY_TOKEN_FILE`). `ONTOSVC_LLM_PROVIDER=vertex` uses a GCP service account through Application Default Credentials; `bedrock` uses the AWS credential chain (IAM role). Model ids differ on those platforms: set `ONTOSVC_MODEL_<STEP>`.

Spend: every call is refused before it is sent if its worst case would take the on-disk ledger (`.ontosvc/spend.json`) past `ONTOSVC_BUDGET_USD`. Responses are cached by prompt version, model and input, so a rerun costs nothing for unchanged inputs.

The Claude backend has been run live; scores, the changes the first run led to and the spend are in [05-evaluation-report.md](05-evaluation-report.md). Notes for running it:

- Extraction and verification for a batch of documents are prefetched in parallel (`ONTOSVC_LLM_WORKERS`, default 8) into the response cache; the pipeline then runs in order and reads the cache, so results do not depend on thread timing.
- The ledger is safe to share between processes. Use a separate `ONTOSVC_STATE_DIR` per concurrent run if you also want separate caches.
- The verifier reads the quote plus the text before it (and the table header for a table row), so a sentence that says "we" can still be checked. Its confidence is combined with the extractor's when both agree.
- Requests from all threads of a process share one limit (`ONTOSVC_LLM_MAX_CONCURRENCY`, default 8) and are retried up to 8 times, so parallel documents do not trip the API's concurrency limit.
- Targeted extraction: a document's metadata can carry `focus_entities` (names) or `focus_pairs` (subject and object names). The extractor is then asked to go through them one by one. It is used by the benchmark settings that supply entities or pairs, and is available to a caller that already knows which entities matter.
- Evidence carries context. Next to the verbatim quote, each evidence record stores the lines a reader needs to check it: the table header for a table row, the resolved speaker of a transcript turn, and the nearest sentence that names an argument the quote only refers to by pronoun. The judge and the workbench read both.
- A full evaluation of one domain and split takes about an hour and a few dollars; most of the time is the review simulation.

```bash
export ANTHROPIC_API_KEY=...            # or a service account, see above
ontosvc eval --backend claude --domain saas_support --split test --budget-usd 15 --no-ablations
ontosvc report                         # adds the Claude results next to the heuristic ones
```

## What the evals changed

Each row is a defect the harness exposed and the change that followed. Numbers are from the development runs on the test splits.

| # | Found by | Defect | Change | Effect |
| --- | --- | --- | --- | --- |
| 1 | T2 status accuracy 0.92, T4 hallucination 8 to 10% | "if I remember correctly" read as hypothetical | hedge phrases are stripped before status cues | status accuracy 1.0, hallucination 0 to 1% |
| 2 | T3: 4 cardinality violations (gold-schema) | a queued fact promoted by later support skipped the functional-value check | one reconcile step for both commit paths | 0 violations |
| 3 | T1 relation recall 0.55 | a column header used in two tables ("Account") bridged unrelated relations | headers are scoped to their table; a table column with enough rows can found a property | relation F1 0.71 to 0.90 |
| 4 | T1 fragmented relations | paraphrases with few shared subjects stayed separate | merge two same-signature functional predicates that never disagree on a shared subject | fewer duplicate properties |
| 5 | T2 gold-schema precision (insurance) | "excludes" mapped by signature to "includes" as asserted | a reviewer's status correction becomes a wording rule for that property | repeat-error rate 0 after one correction |
| 6 | NIL precision 0.33 | the same identifier typed with two unrelated classes created a duplicate entity | link to the existing entity and queue a re-typing item, unless the classes are disjoint | NIL precision 1.0 |
| 7 | ECE 0.08 | fixed prior is under-confident; too few reviewed auto-commits to learn from | 25% audit sample until a calibrator is fitted; smoothed logistic refit | ECE 0.02 on SaaS; **still 0.10 to 0.12 on insurance, worse than the prior** |
| 8 | edge stability 0.54 | harness measured 85% subsamples, the criteria say same corpus | gate uses the same corpus in shuffled order; subsample numbers reported beside it | gate value 1.0 (the backend is deterministic) |
| 9 | T1 recall on table-only properties | reference tables could land entirely outside the train split | generator keeps one snapshot of each table in train (gold v2) | attribute recall 0.6 to 0.9 |
| 10 | unit test | paired bootstrap returned the complement of the p-value | fixed, with a direction test | regression test usable |
| 11 | API test | sentence-initial "The account X" was not typed | determiner match ignores case | class F1 0.97 to 1.0 on SaaS |

| 12 | George: review must not block | schema changes and low-confidence facts waited for a decision | schema applied at once, facts available at once, review became corrections on the live state, review tags added | all facts available without review in three runs, 99.1% in the fourth |
| 13 | 13 correct facts held in the SaaS run | an entity typed "organization" could not take a property whose domain is "account" | a property narrows the type of what it connects, unless a person fixed the type | availability 0.94 to 0.99; competency-question coverage on SaaS 0.64 to 0.82 (gate now passes) |

| 14 | DialogRE dev, end-to-end F1 0.44 | low extraction effort and a single pass miss relations that are plain from how speakers address each other | extraction effort medium, one gleaning pass, transcript rules for speaker labels, "I", "you" and nicknames | F1 0.55 end to end, 0.69 with pairs given |
| 15 | Schema-Guided Dialogue dev | a booking with no name of its own ("a table for two on Friday") had nowhere to put its date, time and party size | an unnamed case that the conversation is about is an entity with its own properties and a requested or hypothetical status | date, time and party size are induced as properties of a reservation |
| 16 | DialogRE dev, facts dropped by grounding | the object was named in an earlier turn and only a pronoun or the speaker label was in the quote | grounding accepts the object when the chunk names it; the naming sentence is stored as cited context | recall up, evidence still checkable |
| 17 | Fable judge accepted 80 to 88% of correct facts | a table row without its header, or "it was approved" without the antecedent, is not entailed on its own | cited context lines stored with every evidence record | judge accepts 97.5 to 100% on the four synthetic runs |
| 18 | edge stability 0.53 to 0.69 | property labels drifted between samples ("evaluating", "is evaluating") | label chosen by a rule that does not depend on sampling; edges compared on the normalised predicate key | drift gone, **gate still fails**: the remaining variance is in which type words and wordings the open extraction picks |

Still failing on insurance: **competency-question coverage** (0.74 and 0.76 against a floor of 0.80) and **calibration after review** (0.114 test, 0.080 holdout against 0.05). SaaS now passes every gate. Two causes: relations with almost no evidence in the train split are not proposed (for example team owns feature, stated twice), and a question only counts when its answer set matches exactly. The first is a fair miss of the minimum-support rule; an LLM backend that merges paraphrases by meaning should recover part of it, which is untested.

## Differences from the architecture doc

| Design | Built | Why |
| --- | --- | --- |
| Temporal workers | runs table plus in-process background tasks | no workflow engine needed at this size; runs are idempotent and resumable by rerunning |
| Postgres + pgvector | Postgres or SQLite; embeddings computed in process (hashed n-grams, optional sentence-transformers) | candidate sets are a few hundred labels; pgvector was not available in the build environment |
| OWL reasoner (HermiT or owlrl) | native checks (cycles, domain, range, cardinality, disjointness, keys, provenance, locks) plus pySHACL | covers every row of the tier 3 table except OWL profile and class satisfiability checks |
| Multi-tenant, SSO | single tenant (a `tenant` column exists), one optional bearer token | not specified yet |
| Every schema change reviewed before it applies | applied at once, corrected afterwards; `ONTOSVC_REVIEW_MODE=gated` keeps the old behaviour | George's correction of 15 December: the human loop is for incremental fixes, not a gate |
| Webhooks | `GET /log?after=` change feed to poll | simpler; no outbound calls |

## Not built or not measured

- Claude backend: ablations and three-run worst-case gates were not run (single run per split, `--no-ablations`), to stay inside the budget.
- The Layer 3 real annotated set: no real data will be provided. Layer 1 public benchmarks are built and run ([07-public-benchmarks.md](07-public-benchmarks.md)), except MultiWOZ, the OLLM taxonomies and the TekGen half of Text2KGBench.
- Edge stability across seeds is not fixed. The 0.85 gate fails on both domains; the diagnosis and what was tried are in the benchmark report.
- Review time in minutes and the effort-saved study: tier 5 is simulated.
- The Confluence REST connector is written against the v2 API but has not been run against a live site.
- Temporal, pgvector, webhooks, multi-tenancy, SSO (see the table above).
