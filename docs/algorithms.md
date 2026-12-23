# Swapping an algorithm

Argus finds and maintains the graph in eight steps. Each step is one Go interface with one or more algorithms behind it. You pick an algorithm, or change its numbers, by name. Nothing else in the code changes.

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/algorithm-steps-phone.svg">
  <img src="diagrams/algorithm-steps.svg" alt="Eight steps, and the algorithms that can fill each one">
</picture>

## Try one

```bash
# Merge entities only when their names are nearly the same
ARGUS_ALGORITHMS="resolution=weighted:merge_name=0.95" go run ./cmd/argus demo

# Two steps at once. Leave the name out to change the standard algorithm.
make bench ALGO="discovery=:min_docs=3,min_pairs=4,dedupe=:typos=false"
```

`make bench` scores your choice next to the standard algorithms, or several choices next to each other. See [Comparing algorithms](../benchmarks/README.md#comparing-algorithms).

A name or a parameter that does not exist is refused at the start, with the list of those that do. So is a parameter set twice, and a value the algorithm cannot work with. In `review_order`, `learn_scale` must be above 0, `impact_floor` between 0 and 1, and the others at least 0.

Parameters without a name in `ARGUS_ALGORITHMS` must fit the algorithm that runs when no name is given: the standard one, or the one `ARGUS_BACKEND`, `ARGUS_CONTRADICTION` or `ARGUS_SUMMARIES` picks. So write `reader=model:readings=3`, not `reader=:readings=3`, unless `ARGUS_BACKEND` is `model`.

Put text in double quotes when it holds a comma, a colon or an equals sign, or when it would read as a number, `true` or `false`: `word="a,b"`.

You can also choose per namespace, or for one request, in the [settings](configuration.md):

```json
{"algorithms": {"resolution": {"name": "weighted", "params": {"merge_name": 0.95}}}}
```

The usual order holds: a request wins over the namespace, the namespace over the tenant, the tenant over `ARGUS_ALGORITHMS`. Parameters combine one by one. A layer that names an algorithm starts again from that algorithm's defaults. A run keeps a note of the algorithms it was told to use.

## The steps and their algorithms

The first algorithm of each step is the standard one.

| Step | Algorithm | What it does | Parameters |
| --- | --- | --- | --- |
| `reader` | `heuristic` | Reads text with patterns and word lists. Calls no model. | |
| `reader` | `model` | Reads text with a language model, several times when `readings` is above 1. | `readings=3` `gleanings=1` `workers=8` `read_valid_time=true` |
| `discovery` | `evidence` | Proposes a class or property once enough documents support it. With several readings the majority decides. | `min_docs=2` `min_instances=2` `min_pairs=3` `cover_share=0.8` `syn_containment=0.8` `pair_overlap=0.5` `functional_share=0.95` `embed_neighbours=0.7` `max_passes=3` `readings=0` (as many as the reader wants) |
| `population` | `mapping` | Maps each fact to the closest class and property, scores it, and keeps it as committed or pending. | `commit_threshold=0.75` `audit_rate=0.02` `audit_rate_cold=0.25` `embed_map=0.8` `fuzzy_names=true` `use_rules=true` `temporal=true` `time_source=backend` |
| `resolution` | `weighted` | Scores pairs of entities by their names, the facts and the company they share. Merges the strong ones and suggests the rest. | `merge_name=0.85` `merge_context=0.5` `suggest=0.55` `max_block=40` |
| `contradiction` | `rules` | Looks for wording such as "moved from" or "no longer uses". Calls no model. | |
| `contradiction` | `model` | Asks a language model when the wording hints at a change and the rules cannot tell. | `min_confidence=0.7` |
| `dedupe` | `near` | Finds facts with the same entity, number or text, apart from case, punctuation and one typo. | `typos=true` `min_length=8` |
| `summaries` | `template` | Puts the facts into fixed sentences. Calls no model. | |
| `summaries` | `model` | Has a language model write the sentences, each citing its facts. | |
| `review_order` | `learned` | Puts first the facts that are likely wrong, matter most and teach the most about the rest, with a random spot check now and then. | `fix=0.7` `learn=0.2` `risk=0.1` `impact_floor=0.5` `learn_scale=3` `spot_every=5` |

The older settings still work. `ARGUS_BACKEND`, `ARGUS_CONTRADICTION` and `ARGUS_SUMMARIES` pick an algorithm when `algorithms` names none, and `ARGUS_RESOLUTION=suggest` or `off` holds whichever algorithm runs. With models off, the `model` algorithms give way to the standard ones.

## Add your own

1. Write a type for the step's interface. The interfaces are in `internal/extraction/algorithms.go`, `internal/knowledge/algorithms.go` and `internal/review/algorithms.go`.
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

<picture>
  <source media="(max-width: 1199px)" srcset="diagrams/algorithm-decides-phone.svg">
  <img src="diagrams/algorithm-decides.svg" alt="An algorithm decides, and shared code does the rest">
</picture>
