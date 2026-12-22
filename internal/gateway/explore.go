// The read models behind the workbench screens (the port of Python's explore): rows of every domain joined with
// labels, counted, filtered and paged. A request loads the ontology, the entities and the review tags once and
// joins in memory, as the Python explorer does.

package gateway

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// liveStates are the statuses of facts in the live view.
var liveStates = map[string]bool{"committed": true, "pending": true}

// wb is what one workbench request reads: every domain bound to the request's scope and the shared lookups.
type wb struct {
	ctx  context.Context
	g    *Gateway
	k    *knowledge.Knowledge
	r    *review.Review
	in   *ingest.Ingest
	reg  *registry.Store
	o    *registry.Ontology
	c    *search.Ctx
	ents []store.Row
	x    *search.Explorer
}

// load binds the domains to the request's scope and reads the ontology, the entities and the tags.
func (g *Gateway) load(ctx context.Context) (*wb, error) {
	w := &wb{ctx: ctx, g: g}
	var err error
	if w.k, err = g.D.K(ctx); err != nil {
		return nil, err
	}
	if w.r, err = g.D.R(ctx); err != nil {
		return nil, err
	}
	if w.in, err = g.D.G(ctx); err != nil {
		return nil, err
	}
	if w.reg, err = g.D.Reg(ctx); err != nil {
		return nil, err
	}
	if w.o, err = w.reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	w.x = &search.Explorer{K: w.k.Store(), Review: w.r, Sources: ingestSources{G: w.in},
		Registry: fixedSchema{SchemaOf(w.o)}}
	if w.c, err = w.x.Load(ctx); err != nil {
		return nil, err
	}
	w.ents, err = w.rows(knowledge.Entities, nil, expr.Asc("created_at"), expr.Asc("id"))
	return w, err
}

// fixedSchema is search's Registry port over an ontology already read.
type fixedSchema struct {
	s *search.Schema
}

// Schema returns the schema.
func (f fixedSchema) Schema(context.Context) (*search.Schema, error) {
	return f.s, nil
}

// rows reads rows of a knowledge table.
func (w *wb) rows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.k.Store().Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// reviewRows reads rows of a review table.
func (w *wb) reviewRows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.r.Store().Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// regRows reads rows of a registry table.
func (w *wb) regRows(t *store.Table, where expr.Expr, order ...expr.Order) ([]store.Row, error) {
	return w.reg.St.Rows(w.ctx, t, store.Query{Where: where, Order: order})
}

// docs reads every document row by id.
func (w *wb) docs() (map[string]store.Row, []store.Row, error) {
	rows, err := w.in.Store().Rows(w.ctx, ingest.Documents, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, nil, err
	}
	by := map[string]store.Row{}
	for _, d := range rows {
		by[store.Str(d, "id")] = d
	}
	return by, rows, nil
}

// label names an id: a class or property label, an entity name, else the id itself.
func (w *wb) label(x any) string {
	s, ok := x.(string)
	if !ok {
		return pyStr(x)
	}
	if el := w.o.Get(s); el != nil {
		return elementLabel(el)
	}
	if e, ok := w.c.Ents[s]; ok {
		return store.Str(e, "name")
	}
	return s
}

// elementLabel is the label of a class or property.
func elementLabel(el registry.Element) string {
	switch v := el.(type) {
	case *registry.ClassDef:
		return v.Label
	case *registry.PropertyDef:
		return v.Label
	}
	return ""
}

// className is a class's label, nil when there is no such class.
func (w *wb) className(id string) any {
	if c, ok := w.o.Classes[id]; ok {
		return c.Label
	}
	return nil
}

// evidence reads the evidence of targets, each with its document title.
func (w *wb) evidence(ids []string) (map[string][]map[string]any, error) {
	return w.x.Evidence(w.ctx, ids)
}

// fact is the fact view of a row, with its evidence when ev is not nil.
func (w *wb) fact(a store.Row, ev []map[string]any) map[string]any {
	return w.c.Fact(a, ev)
}

// factWithEvidence is the fact view with every passage counted (always a list, even when empty).
func (w *wb) factWithEvidence(a store.Row, ev map[string][]map[string]any) map[string]any {
	e := ev[store.Str(a, "id")]
	if e == nil {
		e = []map[string]any{}
	}
	return w.fact(a, e)
}

// tagOf is the review tag of a row.
func (w *wb) tagOf(r store.Row) string {
	return search.TagOf(r, w.c.Tags)
}

// counter counts strings and lists them most common first, ties in first-seen order.
type counter struct {
	n     map[string]int
	order []string
}

// add counts one more of k.
func (c *counter) add(k string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[k]; !ok {
		c.order = append(c.order, k)
	}
	c.n[k]++
}

// dict is the counts as a JSON object.
func (c *counter) dict() map[string]any {
	out := map[string]any{}
	for k, n := range c.n {
		out[k] = n
	}
	return out
}

// common lists the keys most common first.
func (c *counter) common() []string {
	keys := append([]string(nil), c.order...)
	sort.SliceStable(keys, func(i, j int) bool { return c.n[keys[i]] > c.n[keys[j]] })
	return keys
}

// page cuts a list to offset and limit.
func page[T any](xs []T, offset, limit int) []T {
	if offset >= len(xs) {
		return []T{}
	}
	end := min(len(xs), offset+max(limit, 0))
	return xs[offset:end]
}

// lower is strings.ToLower.
func lower(s string) string {
	return strings.ToLower(s)
}

// strList reads a JSON list of strings.
func strList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, s := range x {
			out = append(out, pyStr(s))
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// anyList turns strings into a JSON list.
func anyList(xs []string) []any {
	out := make([]any, 0, len(xs))
	for _, x := range xs {
		out = append(out, x)
	}
	return out
}

// unmapped reads what population could not map in a document.
func (g *Gateway) unmapped(ctx context.Context, docID string) ([]store.Row, error) {
	st, err := g.D.Extraction.St.For(ctx, scoped(ctx))
	if err != nil {
		return nil, err
	}
	return st.Rows(ctx, extraction.Unmapped, store.Query{Where: expr.Eq("doc_id", docID)})
}

// pyStr is Python's str of a JSON value.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}
