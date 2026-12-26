# Swapping an algorithm

Argus finds and maintains the graph in eight steps, and a ninth, the `reranker`, orders what a search finds. Each step is one Go interface with one or more algorithms behind it. You pick an algorithm, or change its numbers, by name. Nothing else in the code changes.

<picture><source media="(max-width: 1199px)" srcset="diagrams/algorithm-steps-phone.svg">
<img src="diagrams/algorithm-steps.svg" alt="Nine steps, and the algorithms that can fill each one"></picture>

## Try one

```bash
# Merge entities only when their names are nearly the same
go run ./cmd/argus demo --set 'settings.algorithms.resolution={name: weighted, params: {merge_name: 0.95}}'

# Two steps at once. Leave the name out to change the standard algorithm.
make bench ALGO="discovery=:min_docs=3,min_pairs=4,dedupe=:typos=false"
```

`make bench` scores your choice next to the standard algorithms, or several choices next to each other. See [Comparing algorithms](../benchmarks/README.md#comparing-algorithms).

A name or a parameter that does not exist is refused at the start, with the list of those that do. So is a parameter set twice, and a value the algorithm cannot work with. In `review_order`, `learn_scale` must be above 0, `impact_floor` between 0 and 1, and the others at least 0.

Parameters without a name must fit the algorithm that runs when no name is given: the standard one, or the one `extraction.backend`, `knowledge.contradiction` or `knowledge.summaries` picks. So write `reader=model:readings=3`, not `reader=:readings=3`, unless the backend is `model`.

Put text in double quotes when it holds a comma, a colon or an equals sign, or when it would read as a number, `true` or `false`: `word="a,b"`.

You can also choose per namespace, or for one request, in the [settings](configuration.md):

```json
{"algorithms": {"resolution": {"name": "weighted", "params": {"merge_name": 0.95}}}}
```

The usual order holds: a request wins over the namespace, the namespace over the tenant, the tenant over `settings.algorithms` of [argus.yaml](configuration.md#the-file). Parameters combine one by one. A layer that names an algorithm starts again from that algorithm's defaults. A run keeps a note of the algorithms it was told to use.

## The steps and their algorithms

The first algorithm of each step is the standard one.

| Step | Algorithm | What it does | Parameters |
| --- | --- | --- | --- |
| `reader` | `heuristic` | Reads text with patterns and word lists. Calls no model. | |
| `reader` | `model` | Reads text with a language model, several times when `readings` is above 1. | `readings=3` `gleanings=1` `workers=8` `read_valid_time=true` |
| `discovery` | `evidence` | Proposes a class or property once enough documents support it. A relation that is the only link between two classes needs just `link_pairs` examples. With several readings the majority decides. | `min_docs=2` `min_instances=2` `min_pairs=3` `link_pairs=2` `cover_share=0.8` `syn_containment=0.8` `pair_overlap=0.5` `functional_share=0.95` `embed_neighbours=0.7` `max_passes=3` `readings=0` (as many as the reader wants) |
| `discovery` | `profile` | Groups words by the relations they take part in, then reads again with the draft ontology to catch what was missed. See [Two ways to find the ontology](#two-ways-to-find-the-ontology). | `min_docs=2` `min_instances=2` `min_pairs=3` `link_pairs=2` `cover_share=0.8` `syn_containment=0.8` `pair_overlap=0.5` `functional_share=0.95` `embed_neighbours=0.7` `max_passes=3` `same_profile=0.7` `ask_profile=0.4` `shared_instances=0.2` `min_relations=2` `min_uses=3` `split_sides=true` `second_reading=true` |
| `population` | `mapping` | Maps each fact to the closest class and property, scores it, and keeps it as committed or pending. | `commit_threshold=0.75` `audit_rate=0.02` `audit_rate_cold=0.25` `embed_map=0.8` `fuzzy_names=true` `use_rules=true` `temporal=true` `time_source=backend` |
| `resolution` | `weighted` | Scores pairs of entities by their names, the facts and the company they share. Merges the strong ones and suggests the rest. | `merge_name=0.85` `merge_context=0.5` `suggest=0.55` `max_block=40` |
| `contradiction` | `rules` | Looks for wording such as "moved from" or "no longer uses". Calls no model. | |
| `contradiction` | `model` | Asks a language model when the wording hints at a change and the rules cannot tell. | `min_confidence=0.7` |
| `dedupe` | `near` | Finds facts with the same entity, number or text, apart from case, punctuation and one typo. | `typos=true` `min_length=8` |
| `summaries` | `template` | Puts the facts into fixed sentences. Calls no model. | |
| `summaries` | `model` | Has a language model write the sentences, each citing its facts. | |
| `review_order` | `learned` | Puts first the facts that are likely wrong, matter most and teach the most about the rest, with a random spot check now and then. | `fix=0.7` `learn=0.2` `risk=0.1` `impact_floor=0.5` `learn_scale=3` `spot_every=5` |
| `reranker` | `words` | Orders what a search found by how much of the question each result covers, in its name and close together, and by the score of the search. Calls no model. | `search=0.2` `cover=0.4` `title=0.3` `close=0.1` |
| `reranker` | `none` | Keeps the order of the search. | |
| `reranker` | `diverse` | Puts results that say something new before repeats. Calls no model. | `lambda=0.7` |
| `reranker` | `near` | Puts first what is few links away from what the question names. Calls no model. | |
| `reranker` | `model` | Has a language model score the first results. Without a model, `words` runs. `chars` is how much of each it reads. | `top=20` `chars=4000` |
| `reranker` | `service` | Asks a rerank service: the one at `rerank.url`, or the one the host plugs in. Without one, `words` runs. | `top=150` |

The older settings still work. `extraction.backend`, `knowledge.contradiction` and `knowledge.summaries` pick an algorithm when `algorithms` names none, and `knowledge.resolution` as `suggest` or `off` holds whichever algorithm runs. With models off, or with none set up, the `model` algorithms give way to the standard ones. The setting `search.reranker` picks the reranker in the same way.

## Two ways to find the ontology

`evidence` is the standard, and the workbench calls it Standard. `profile` is an option to try next to it, most of all without a model.

Pick one for a namespace on the Overview, under **Run the agents**. It takes the steward role. The next search for classes uses it, and what is there already stays as it is. History and Review say which one made each version.

![Standard and Profile on the Overview](img/workbench/discovery-method.png)

To pick it for a whole deployment:

```bash
go run ./cmd/argus demo --set settings.algorithms.discovery.name=profile
```

<picture><source media="(max-width: 1199px)" srcset="diagrams/profile-phone.svg">
<img src="diagrams/profile.svg" alt="Profile reads twice and decides from counts in between"></picture>

It differs in three ways:

- **Words that do the same are one class.** `evidence` joins two words when they name the same things. "Client" and "customer" often never name the same company, so `profile` compares what they do: which relations they take part in, and on which side. Two words that end alike, such as "auto policy" and "home policy", stay apart.
- **One relation can connect different kinds.** Buildings and companies are both "located in" a region. `profile` makes one relation for each, where `evidence` keeps the most common one.
- **The second reading knows the draft.** Once "office" is a class, "office: Graz" in a table is a link to an office and no longer a piece of text.

Both hand their changes to the same code, so what a person locked or rejected is respected either way. Switching deletes nothing.

With patterns only and no model, on texts not used for tuning, except where noted:

| What is scored | `evidence` | `profile` |
| --- | --- | --- |
| Insurance: test questions the ontology can answer (floor 0.80) | 0.76 | 0.95 |
| Insurance: relations with the right types, F1 | 0.77 | 0.86 |
| Support calls: the same two | 0.81 and 0.90 | 0.81 and 0.90 |
| Public texts, labelled facts given: facts that fit the ontology | 0.92 | 0.98 |
| Public texts, with two words for each type: facts that fit | 0.31 | 0.87 |

The insurance ontology is built from the training texts, which were also used for tuning. The two words for each type are ours, made to test this case.

With Claude reading, `profile` has shown no gain. Both decided from the same Claude answers, one reading each, and `profile` had its second reading on top:

| Unseen test texts, read by Claude | `evidence` | `profile` |
| --- | --- | --- |
| Insurance: test questions the ontology can answer | 1.00 | 1.00 |
| Insurance: relations with the right types, F1 | 1.00 | 1.00 |
| Insurance: classes, F1 | 0.96 | 0.89 |
| Support calls: the same three | 0.82, 0.90 and 1.00 | 0.82, 0.90 and 1.00 |

So try `profile` when no model reads, and stay with `evidence` when one does. This was one run on two small sets. Claude answered many texts in one sitting, so do not compare these numbers with the committed results.

## Add your own

1. Write a type for the step's interface. The interfaces are in `internal/extraction/algorithms.go`, `internal/knowledge/algorithms.go`, `internal/review/algorithms.go` and `ports/rerank`.
2. Register it, with its parameters and their defaults:

```go
type exactParams struct {
	IgnoreCase bool `json:"ignore_case"`
}

func init() {
	algo.Register(knowledge.Matchers, "exact", "Merges entities with the same name.", exactParams{IgnoreCase: true},
		func(in knowledge.MatcherInput, p exactParams) (knowledge.Matcher, error) { return newExact(in, p), nil })
}
```

3. Run `make bench-full ALGO="resolution=exact"`. The report puts every score that differs next to the one of the standard algorithm.

An algorithm of the knowledge steps only decides. Saving the decision, its history, the questions for a person and undo are shared, so a new algorithm cannot break them.

<picture><source media="(max-width: 1199px)" srcset="diagrams/algorithm-decides-phone.svg">
<img src="diagrams/algorithm-decides.svg" alt="An algorithm decides, and shared code does the rest"></picture>
