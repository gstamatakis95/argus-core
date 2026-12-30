// LLMs4OL 2025 Task C, taxonomy discovery (ISWC 2025 challenge): given the types of an ontology, find the
// parent-child pairs. Licence of the challenge repository: MIT. The official test pairs are not public, so each
// ontology's training pairs are split by a hash of the pair into a dev half and a held-out half. The metric is the
// challenge's exact-match precision, recall and F1 over pairs.

package public

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/big"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// llms4ol locations and licence.
const (
	llms4olBase = "https://raw.githubusercontent.com/sciknoworg/LLMs4OL-Challenge/main/2025/TaskC-TaxonomyDiscovery"
	// LLMs4OLLicense is the challenge repository's licence.
	LLMs4OLLicense = "MIT (challenge repository)"
)

// LLMs4OLOntologies are the ontologies scored, with their folder names.
var LLMs4OLOntologies = [][2]string{{"schemaorg", "SchemaOrg"}, {"matonto", "MatOnto"}}

// Pair is a parent and a child type.
type Pair [2]string

// isDev says whether a pair falls in the dev half.
func isDev(p Pair) bool {
	h := sha256.Sum256([]byte(p[0] + ">" + p[1]))
	return new(big.Int).SetBytes(h[:]).Bit(0) == 0
}

// LoadLLMs4OL reads one ontology's split: its types, and every known pair between two of them.
func LoadLLMs4OL(ctx context.Context, ont, folder, split string) ([]string, map[Pair]bool, error) {
	var pairs []struct{ Parent, Child string }
	url := fmt.Sprintf("%s/%s/train/%s_train_pairs.json", llms4olBase, folder, ont)
	if err := fetchJSON(ctx, "llms4ol/"+ont+"_train_pairs.json", url, &pairs); err != nil {
		return nil, nil, err
	}
	types := map[string]bool{}
	all := map[Pair]bool{}
	for _, p := range pairs {
		pc := Pair{p.Parent, p.Child}
		all[pc] = true
		if isDev(pc) == (split == "dev") {
			types[pc[0]], types[pc[1]] = true, true
		}
	}
	gold := map[Pair]bool{}
	for pc := range all {
		if types[pc[0]] && types[pc[1]] {
			gold[pc] = true
		}
	}
	return basic.SortedKeys(types), gold, nil
}

// ParentProposer is a backend that can run the discovery loop's hierarchy step on a bare list of types.
type ParentProposer interface {
	ProposeParents(ctx context.Context, types []string, sample int) (map[string][]string, error)
}

// PredictParents asks for several independent proposals and keeps the pairs a majority voted for. A pair that one
// proposal names twice is one vote.
func PredictParents(ctx context.Context, be extraction.Backend, types []string, samples int) (map[Pair]bool, M,
	error) {
	pp, ok := be.(ParentProposer)
	if !ok {
		return nil, nil, fmt.Errorf("backend %s cannot propose parents (llms4ol needs a model backend)", be.Name())
	}
	votes := map[Pair]int{}
	single := make([]int, samples)
	for i := range samples {
		ans, err := pp.ProposeParents(ctx, types, i)
		if err != nil {
			return nil, nil, err
		}
		named := map[Pair]bool{}
		for child, parents := range ans {
			for _, par := range parents {
				if par != child {
					named[Pair{par, child}] = true
				}
			}
		}
		single[i] = len(named)
		for pc := range named {
			votes[pc]++
		}
	}
	out := map[Pair]bool{}
	all := 0
	for pc, n := range votes {
		if n >= samples/2+1 {
			out[pc] = true
		}
		if n == samples {
			all++
		}
	}
	agree := basic.Round(float64(all)/float64(max(1, len(votes))), 3)
	return out, M{"single_sample_pairs": single, "agreement": agree}, nil
}

// sortedPairs lists at most n pairs in order.
func sortedPairs(set map[Pair]bool, n int) [][2]string {
	out := make([][2]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out[:min(n, len(out))]
}

// ScoreLLMs4OL is exact-match precision, recall and F1 over pairs.
func ScoreLLMs4OL(pred, gold map[Pair]bool) M {
	tp := 0
	fp, missed := map[Pair]bool{}, map[Pair]bool{}
	for p := range pred {
		if gold[p] {
			tp++
		} else {
			fp[p] = true
		}
	}
	for p := range gold {
		if !pred[p] {
			missed[p] = true
		}
	}
	out := metrics.PRF(float64(tp), float64(len(pred)), float64(len(gold)))
	out["errors_sample"] = M{"false_positive": sortedPairs(fp, 25), "missed": sortedPairs(missed, 25)}
	return out
}
