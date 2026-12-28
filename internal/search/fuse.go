// Fusion. Reciprocal rank fusion joins the methods' lists (score = sum of weight / (k + rank)). Every result keeps the
// record of how it got its place.

package search

import (
	"math"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
)

// rrfk is the constant of reciprocal rank fusion (internal/kit/index).
const rrfk = index.RRFK

// Fused is one result after fusion.
type Fused struct {
	ID      string
	Score   float64
	Ranks   map[string]int
	Explain *Explain
}

// Explain says why a result ranked where it did.
type Explain struct {
	Methods   map[string]MethodScore `json:"methods"`
	Fused     float64                `json:"fused"`
	Reranker  string                 `json:"reranker"`
	Relevance *float64               `json:"relevance,omitempty"`
	Recipe    string                 `json:"recipe"`
	Anchor    string                 `json:"anchor,omitempty"`
	Hops      int                    `json:"hops"`
	Path      []string               `json:"path,omitempty"`
	Boosts    map[string]float64     `json:"boosts,omitempty"`
}

// MethodScore is one method's score and rank for a result.
type MethodScore struct {
	Score float64 `json:"score"`
	Rank  int     `json:"rank"`
}

// round6 rounds to six decimals.
func round6(x float64) float64 {
	return math.Round(x*1e6) / 1e6
}

// RRF fuses ranked lists, each with a weight (1 when missing), in the order given, ties go by id.
func RRF(order []string, lists map[string][]string, weights map[string]float64) []Fused {
	score := map[string]float64{}
	ranks := map[string]map[string]int{}
	for _, name := range order {
		w, ok := weights[name]
		if !ok {
			w = 1
		}
		for i, id := range lists[name] {
			score[id] += w / float64(rrfk+i+1)
			if ranks[id] == nil {
				ranks[id] = map[string]int{}
			}
			ranks[id][name] = i + 1
		}
	}
	out := make([]Fused, 0, len(score))
	for id, s := range score {
		out = append(out, Fused{ID: id, Score: round6(s), Ranks: ranks[id]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// sortFused orders by score, ties by id.
func sortFused(out []Fused) {
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
}

// boost records a multiplier on an explanation.
func boost(e *Explain, name string, f float64) {
	if e.Boosts == nil {
		e.Boosts = map[string]float64{}
	}
	e.Boosts[name] = f
}
