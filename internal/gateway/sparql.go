// SPARQL over the knowledge base: one question at a point in time (POST /temporal/sparql) and the
// competency questions, which say whether the graph can still answer what people need to ask of it.

package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
	"github.com/gstamatakis95/argus-core/internal/registry/sparql"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// How much of an answer is returned: rows of the route and answers of a competency question.
const (
	routeRows   = 1000
	answersKept = 50
)

// sparqlRoutes registers the routes.
func (g *Gateway) sparqlRoutes() {
	g.handle("POST /temporal/sparql", g.sparqlRoute)
	g.handle("POST /competency-questions/run", g.runQuestions)
}

// queryData loads what a question reads: the facts that hold at the viewed point and, with history, every version of
// every fact as a statement with both of its intervals.
func (g *Gateway) queryData(ctx context.Context, history bool) (*sparql.Data, error) {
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
func (g *Gateway) ask(ctx context.Context, query string, history bool) (*sparql.Answer, error) {
	d, err := g.queryData(ctx, history)
	if err != nil {
		return nil, err
	}
	return d.Query(ctx, query)
}

// sparqlRoute answers POST /temporal/sparql.
func (g *Gateway) sparqlRoute(c *call) (any, error) {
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

// runQuestions answers POST /competency-questions/run: every active question asked of the graph as it is now.
func (g *Gateway) runQuestions(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	qs, err := r.Store().Rows(c.ctx, review.Questions, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return nil, err
	}
	d, err := g.queryData(c.ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(qs))
	for _, q := range qs {
		row, err := runQuestion(c.ctx, d, q)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// runQuestion asks one competency question. A question that cannot be asked is reported, not an error of the run.
func runQuestion(ctx context.Context, d *sparql.Data, q store.Row) (map[string]any, error) {
	out := map[string]any{"id": q["id"], "text": q["text"]}
	a, err := d.Query(ctx, store.Str(q, "sparql"))
	if errors.Is(err, sparql.ErrInvalid) {
		out["runs"], out["error"] = false, sparql.Message(err, 300)
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	got := answers(a)
	out["runs"], out["answers"], out["matches_expected"] = true, got[:min(len(got), answersKept)], nil
	if want, ok := texts(q["expected"]); ok {
		slices.Sort(want)
		out["matches_expected"] = slices.Equal(want, got)
	}
	return out, nil
}

// answers writes the distinct rows of an answer as text, sorted: the values joined by " | ", None for a missing one.
func answers(a *sparql.Answer) []string {
	if a.Ask {
		return []string{map[bool]string{true: "true", false: "false"}[a.Yes]}
	}
	out := make([]string, 0, len(a.Rows))
	for _, row := range a.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = "None"
			if v != nil {
				cells[i] = *v
			}
		}
		out = append(out, strings.Join(cells, " | "))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// texts reads a stored list of strings, and whether there is one.
func texts(v any) ([]string, bool) {
	switch xs := v.(type) {
	case []string:
		return slices.Clone(xs), true
	case []any:
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			out = append(out, str(x))
		}
		return out, true
	}
	return nil, false
}
