// Fusion and reranking. Reciprocal rank fusion joins the methods' lists (score = sum of weight / (k + rank)). The
// rerankers then reorder the fused list: maximal marginal relevance for diversity, distance from a center node,
// or a cross-encoder through the LLM domain's decide. Every result keeps the record of how it got its place.

package search

import (
	"context"
	"math"
	"sort"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// RRFK is the constant of reciprocal rank fusion (internal/kit/index).
const RRFK = index.RRFK

// Fused is one result after fusion.
type Fused struct {
	ID      string
	Score   float64
	Ranks   map[string]int
	Explain *Explain
}

// Explain says why a result ranked where it did.
type Explain struct {
	Methods  map[string]MethodScore `json:"methods"`
	Fused    float64                `json:"fused"`
	Reranker string                 `json:"reranker"`
	Recipe   string                 `json:"recipe"`
	Anchor   string                 `json:"anchor,omitempty"`
	Hops     int                    `json:"hops"`
	Path     []string               `json:"path,omitempty"`
	Boosts   map[string]float64     `json:"boosts,omitempty"`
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
			score[id] += w / float64(RRFK+i+1)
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

// MMR reorders by maximal marginal relevance: each next pick trades its fused score against its greatest
// similarity to what was already picked (lambda 1 keeps the fused order).
func MMR(in []Fused, vec func(id string) []float32, lambda float64) []Fused {
	if len(in) < 3 {
		return in
	}
	top := in[0].Score
	if top == 0 {
		top = 1
	}
	left := append([]Fused{}, in...)
	out := make([]Fused, 0, len(in))
	for len(left) > 0 {
		best, bestV := 0, math.Inf(-1)
		for i, c := range left {
			sim := 0.0
			for _, p := range out {
				sim = math.Max(sim, index.Dot(vec(c.ID), vec(p.ID)))
			}
			v := lambda*c.Score/top - (1-lambda)*sim
			if v > bestV {
				best, bestV = i, v
			}
		}
		out = append(out, left[best])
		left = append(left[:best], left[best+1:]...)
	}
	return out
}

// ByDistance multiplies each score by 1 / (1 + hops from the center node) and reorders. A result the walk did
// not reach keeps a quarter of its score.
func ByDistance(in []Fused, hops func(id string) (int, bool)) []Fused {
	out := append([]Fused{}, in...)
	for i := range out {
		f := 0.25
		if d, ok := hops(out[i].ID); ok {
			f = 1 / (1 + float64(d))
		}
		out[i].Score = round6(out[i].Score * f)
		if out[i].Explain != nil {
			boost(out[i].Explain, "distance", f)
		}
	}
	sortFused(out)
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

// CrossEncode asks the LLM domain to decide which of the first candidates answers the query best and moves it
// to the top. With the rerank step off or no decider, the order stays.
func CrossEncode(ctx context.Context, d llmgateway.Decider, models *commonv1.Models, query string, in []Fused,
	label func(id string) string) []Fused {
	if d == nil || len(in) < 2 || !kset.LLMOn(ctx, "rerank") {
		return in
	}
	n := min(10, len(in))
	opts := make([]string, n)
	for i := range opts {
		opts[i] = in[i].ID
	}
	help := make(map[string]string, n)
	for i := 0; i < n; i++ {
		help[in[i].ID] = label(in[i].ID)
	}
	resp, err := d.Decide(ctx, &gatewayv1.DecideRequest{Context: &gatewayv1.CallContext{Step: "rerank"},
		Model:    llmgateway.Resolve(ctx, "rerank", models),
		Question: "Which result answers the query best? Query: " + query,
		Options:  opts, Input: query, OptionsHelp: help})
	if err != nil {
		return in
	}
	for i := 0; i < n; i++ {
		if in[i].ID == resp.GetChoice() {
			out := append([]Fused{in[i]}, append(append([]Fused{}, in[:i]...), in[i+1:]...)...)
			if out[0].Explain != nil {
				boost(out[0].Explain, "cross_encoder", 1)
			}
			return out
		}
	}
	return in
}
