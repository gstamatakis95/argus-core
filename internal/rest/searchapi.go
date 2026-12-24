// The /search routes (lab/http/search.py): hybrid search with filters and time bounds, the entities like one
// entity, where the index stands, and rebuilding it.

package rest

import (
	"strings"

	"github.com/gstamatakis95/argus-core/ports/access"

	"github.com/gstamatakis95/argus-core/internal/search"
)

// searchRoutes registers the routes.
func (g *API) searchRoutes() {
	g.handle("GET /search", access.OntologyRead, g.searchRoute)
	g.handle("GET /search/status", access.OntologyRead, g.searchStatus)
	g.handle("POST /search/reindex", access.OntologyEdit, g.searchReindex)
	g.handle("GET /search/similar/{id}", access.OntologyRead, g.searchSimilar)
}

// kindList reads the comma-separated kinds parameter.
func (c *call) kindList() []string {
	var out []string
	for k := range strings.SplitSeq(c.q("kinds", ""), ",") {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

// searchFilters are the exact-match filters that make sense for each kind.
func searchFilters(c *call) map[string]map[string]any {
	ents, facts, chunks, schema := map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{}
	if v := c.q("class_id", ""); v != "" {
		ents["class_path"], facts["classes"] = v, v
	}
	var rv []string
	for r := range strings.SplitSeq(strings.ToUpper(c.q("review", "")), ",") {
		if r != "" {
			rv = append(rv, r)
		}
	}
	if len(rv) > 0 {
		ents["review"], facts["review"], schema["review"] = rv, rv, rv
	}
	if v := c.q("property_id", ""); v != "" {
		facts["property_id"] = v
	}
	if v := c.q("entity_id", ""); v != "" {
		facts["ends"] = v
	}
	if v := c.q("doc_id", ""); v != "" {
		facts["doc_ids"], chunks["doc_id"] = v, v
	}
	return map[string]map[string]any{"entities": ents, "facts": facts, "chunks": chunks, "schema": schema}
}

// searchRoute answers GET /search. The recipe is the namespace's unless the request names one.
func (g *API) searchRoute(c *call) (any, error) {
	limit, err := c.qint("limit", 10)
	if err != nil {
		return nil, err
	}
	tokens, err := c.qint("budget_tokens", 0)
	if err != nil {
		return nil, err
	}
	if _, ok := c.r.URL.Query()["q"]; !ok {
		return nil, status(422, "q is required")
	}
	b, err := g.d.Search.For(c.ctx)
	if err != nil {
		return nil, err
	}
	return b.Search(c.ctx, search.Request{Q: c.q("q", ""), Kinds: c.kindList(), Mode: c.q("mode", "hybrid"),
		Limit: max(1, min(limit, 200)), Filters: searchFilters(c), BudgetTokens: tokens,
		Trace: c.qbool("trace", false), Recipe: c.q("recipe", ""), Reranker: c.q("reranker", ""),
		Center: c.q("center", ""), When: search.When{ValidAt: c.q("valid_at", ""), TxAt: c.q("tx_at", ""),
			ValidFrom: c.q("valid_from", ""),
			ValidTo:   c.q("valid_to", ""), TxFrom: c.q("tx_from", ""), TxTo: c.q("tx_to", "")}})
}

// searchStatus answers GET /search/status.
func (g *API) searchStatus(c *call) (any, error) {
	b, err := g.d.Search.For(c.ctx)
	if err != nil {
		return nil, err
	}
	return b.Status(c.ctx)
}

// searchReindex answers POST /search/reindex: the documents rebuilt from the rows, counted per kind.
func (g *API) searchReindex(c *call) (any, error) {
	b, err := g.d.Search.For(c.ctx)
	if err != nil {
		return nil, err
	}
	return b.Reindex(c.ctx, c.kindList())
}

// searchSimilar answers GET /search/similar/{id}.
func (g *API) searchSimilar(c *call) (any, error) {
	limit, err := c.qint("limit", 10)
	if err != nil {
		return nil, err
	}
	b, err := g.d.Search.For(c.ctx)
	if err != nil {
		return nil, err
	}
	return b.Similar(c.ctx, c.path("id"), limit, nil)
}
