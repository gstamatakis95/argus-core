// Search recipes: typed values registered by name in code, never read from YAML. A recipe says which methods rank
// (bm25, vector, graph distance from the anchors), which scopes are searched and which of them are confined to
// the subgraph expanded from the anchors, which reranker orders what was found, and the limits. A namespace setting
// (search.recipe, ask.recipe) picks the name. The search knobs a layer above the defaults sets (reranker,
// max_hops, fan_out, limit, vector_weight) override the recipe's own values for that call.

package search

import (
	"context"
	"fmt"
	"sort"
	"sync"

	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// Recipe is one way of searching.
type Recipe struct {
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

var (
	recipesMu sync.RWMutex
	recipes   = map[string]Recipe{}
)

// Register adds a recipe under its name, replacing one of the same name.
func Register(r Recipe) {
	recipesMu.Lock()
	defer recipesMu.Unlock()
	recipes[r.Name] = r
}

// Lookup returns a registered recipe.
func Lookup(name string) (Recipe, error) {
	recipesMu.RLock()
	defer recipesMu.RUnlock()
	r, ok := recipes[name]
	if !ok {
		return Recipe{}, fmt.Errorf("unknown search recipe %q (known: %v)", name, recipeNames())
	}
	return r, nil
}

// recipeNames lists the registered names, sorted (the caller holds the lock).
func recipeNames() []string {
	out := make([]string, 0, len(recipes))
	for n := range recipes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// DefaultScopes are the kinds a search covers when none is asked for.
var DefaultScopes = []string{"entities", "facts", "chunks", "schema"}

// init registers the built-in recipes.
func init() {
	graph := map[string]bool{"entities": true, "facts": true}
	Register(Recipe{Name: "flat", Methods: []string{"bm25", "vector"}, Scopes: DefaultScopes, Reranker: "none",
		Limit: 10, Pool: 50, VectorWeight: 0.5})
	Register(Recipe{Name: "default", Methods: []string{"bm25", "vector"}, Scopes: DefaultScopes, Subgraph: graph,
		Anchor: true, MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5,
		TimeAware: true, ReviewAware: true})
	Register(Recipe{Name: "ask", Methods: []string{"bm25", "vector", "graph"}, Scopes: DefaultScopes,
		Subgraph: graph, Anchor: true, MaxHops: 3, FanOut: 50, Limit: 10, Pool: 50,
		VectorWeight: 0.5, TimeAware: true, ReviewAware: true})
	Register(Recipe{Name: "diverse", Methods: []string{"bm25", "vector"}, Scopes: DefaultScopes, Subgraph: graph,
		Anchor: true, Reranker: "diverse", MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5,
		ReviewAware: true})
}

// ForCall returns the recipe a call runs: the name given, else the namespace's setting (search.recipe, or
// ask.recipe for ask), with the knobs set above the built-in defaults applied on top.
func ForCall(ctx context.Context, name string, forAsk bool) (Recipe, error) {
	eff, sources, _ := kset.Current().Resolve(ctx, nil)
	if name == "" {
		name = eff.GetSearch().GetRecipe()
		if forAsk {
			name = eff.GetAsk().GetRecipe()
		}
	}
	r, err := Lookup(name)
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
