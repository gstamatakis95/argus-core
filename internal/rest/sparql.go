// SPARQL over the knowledge base: one question at a point in time (POST /temporal/sparql).

package rest

import (
	"context"
	"errors"
	"net/http"

	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
	"github.com/gstamatakis95/argus-core/internal/registry/sparql"
)

// routeRows is how many rows of an answer the route returns.
const routeRows = 1000

// sparqlRoutes registers the routes.
func (g *API) sparqlRoutes() {
	g.handle("POST /temporal/sparql", g.sparqlRoute)
}

// queryData loads what a question reads: the facts that hold at the viewed point and, with history, every version of
// every fact as a statement with both of its intervals.
func (g *API) queryData(ctx context.Context, history bool) (*sparql.Data, error) {
	reg, err := g.D.Reg(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	kb, err := (&abox{d: g.D}).Graph(ctx, o)
	if err != nil {
		return nil, err
	}
	if !history {
		return sparql.Load(ctx, kb)
	}
	versions := registry.Bind(rdf.NewGraph())
	if _, err := g.factHistory(ctx, versions); err != nil {
		return nil, err
	}
	return sparql.Load(ctx, kb, versions)
}

// ask answers one question over the viewed point.
func (g *API) ask(ctx context.Context, query string, history bool) (*sparql.Answer, error) {
	d, err := g.queryData(ctx, history)
	if err != nil {
		return nil, err
	}
	return d.Query(ctx, query)
}

// sparqlRoute answers POST /temporal/sparql.
func (g *API) sparqlRoute(c *call) (any, error) {
	var in struct {
		Query   *string `json:"query"`
		History bool    `json:"history"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Query == nil {
		return nil, status(http.StatusUnprocessableEntity, "query is required")
	}
	a, err := g.ask(c.ctx, *in.Query, in.History)
	if errors.Is(err, sparql.ErrInvalid) {
		return nil, status(http.StatusBadRequest, "%s", sparql.Message(err, 400))
	}
	if err != nil {
		return nil, err
	}
	return answerJSON(a, routeRows), nil
}

// answerJSON is an answer as callers read it, with at most limit rows.
func answerJSON(a *sparql.Answer, limit int) map[string]any {
	if a.Ask {
		return map[string]any{"ask": a.Yes}
	}
	return map[string]any{"vars": a.Vars, "rows": a.Rows[:min(len(a.Rows), limit)]}
}
