// Search recipes: typed values by name in code, never read from YAML. A recipe says which methods rank
// (bm25, vector, graph distance from the anchors), which scopes are searched and which of them are confined to
// the subgraph expanded from the anchors, which reranker orders what was found, and the limits. A namespace setting
// (search.recipe, ask.recipe) picks the name. The search knobs a layer above the defaults sets (reranker,
// max_hops, fan_out, limit, vector_weight) override the recipe's own values for that call.

package search

import (
	"context"
	"fmt"
	"maps"
	"slices"

	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// recipe is one way of searching.
type recipe struct {
	Name         string
	Methods      []string
	Scopes       []string
	Subgraph     map[string]bool
	Anchor       bool
	Reranker     string // an algorithm of the reranker stage, the standard one when empty
	MaxHops      int
	FanOut       int
	Limit        int
	Pool         int
	VectorWeight float64
	TimeAware    bool
	ReviewAware  bool
}

// defaultScopes are the kinds a search covers when none is asked for.
var defaultScopes = []string{"entities", "facts", "chunks", "schema"}

// aroundAnchor are the kinds that a search from an anchor keeps to its neighbourhood.
var aroundAnchor = map[string]bool{"entities": true, "facts": true}

// recipes are the ways of searching by name.
var recipes = map[string]recipe{
	"flat": {Name: "flat", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, Reranker: "none", Limit: 10,
		Pool: 50, VectorWeight: 0.5},
	"default": {Name: "default", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, Subgraph: aroundAnchor,
		Anchor: true, MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5, TimeAware: true,
		ReviewAware: true},
	"ask": {Name: "ask", Methods: []string{"bm25", "vector", "graph"}, Scopes: defaultScopes, Subgraph: aroundAnchor,
		Anchor: true, MaxHops: 3, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5, TimeAware: true,
		ReviewAware: true},
	"diverse": {Name: "diverse", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, Subgraph: aroundAnchor,
		Anchor: true, Reranker: "diverse", MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5,
		ReviewAware: true},
}

// lookup returns a recipe by name.
func lookup(name string) (recipe, error) {
	r, ok := recipes[name]
	if !ok {
		return recipe{}, fmt.Errorf("unknown search recipe %q (known: %v)", name, slices.Sorted(maps.Keys(recipes)))
	}
	return r, nil
}

// forCall returns the recipe a call runs: the name given, else the namespace's setting (search.recipe, or
// ask.recipe for ask), with the knobs set above the built-in defaults applied on top.
func forCall(ctx context.Context, name string, forAsk bool) (recipe, error) {
	eff, sources, _ := kset.Current().Resolve(ctx, nil)
	if name == "" {
		name = eff.GetSearch().GetRecipe()
		if forAsk {
			name = eff.GetAsk().GetRecipe()
		}
	}
	r, err := lookup(name)
	if err != nil {
		return r, err
	}
	set := func(path string) bool { s, ok := sources[path]; return ok && s != kset.LayerDefault }
	s := eff.GetSearch()
	if set("search.reranker") {
		r.Reranker = s.GetReranker()
	}
	if set("search.max_hops") {
		r.MaxHops = int(s.GetMaxHops())
	}
	if set("search.fan_out") {
		r.FanOut = int(s.GetFanOut())
	}
	if set("search.limit") {
		r.Limit = int(s.GetLimit())
	}
	if set("search.vector_weight") {
		r.VectorWeight = s.GetVectorWeight()
	}
	return r, nil
}
