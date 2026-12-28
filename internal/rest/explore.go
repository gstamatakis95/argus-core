// The read models behind the workbench screens: rows of every domain joined with labels, counted, filtered and paged. A
// request loads the ontology, the entities and the review tags once and joins in memory.

package rest

import (
	"context"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// liveStates are the statuses of facts in the live view.
var liveStates = map[string]bool{"committed": true, "pending": true}

// wb is what one workbench request reads: every domain bound to the request's scope and the shared lookups.
type wb struct {
	ctx  context.Context
	g    *API
	k    *knowledge.Knowledge
	r    *review.Review
	in   *ingest.Ingest
	reg  *registry.Store
	o    *registry.Ontology
	c    *search.Lookups
	ents []store.Row
	x    *search.Explorer
}

// load binds the domains to the request's scope and reads the ontology, the entities and the tags.
func (g *API) load(ctx context.Context) (*wb, error) {
	w := &wb{ctx: ctx, g: g}
	var err error
	if w.k, err = g.d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	if w.r, err = g.d.ReviewIn(ctx); err != nil {
		return nil, err
	}
	if w.in, err = g.d.IngestIn(ctx); err != nil {
		return nil, err
	}
	if w.reg, err = g.d.RegistryIn(ctx); err != nil {
		return nil, err
	}
	if w.o, err = w.reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	w.x = &search.Explorer{K: w.k.Store(), Review: w.r, Docs: g.d.Docs,
		Registry: fixedSchema{core.SchemaOf(w.o)}}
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
func (w *wb) docs() (map[string]store.Row, error) {
	all, err := w.g.d.Docs.List(w.ctx, documents.Query{})
	if err != nil {
		return nil, err
	}
	by := make(map[string]store.Row, len(all))
	for _, d := range all {
		by[d.ID] = documentRow(d)
	}
	return by, nil
}

// label names an id: a class or property label, an entity name, else the id itself.
func (w *wb) label(x any) string {
	s, ok := x.(string)
	if !ok {
		return loose.Show(x)
	}
	if el := w.o.Get(s); el != nil {
		return elementLabel(el)
	}
	if e, ok := w.c.Entities[s]; ok {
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

// cited shows fact rows with their first passages, in the order given.
func (w *wb) cited(rows []store.Row) ([]factview.Cited, error) {
	facts := make([]factview.Fact, len(rows))
	for i, a := range rows {
		facts[i] = w.c.Fact(a)
	}
	return w.x.Cite(w.ctx, facts)
}

// factRows reads facts by id, in the order of the ids and without those that are gone.
func (w *wb) factRows(ids []string) ([]store.Row, error) {
	found, err := w.rows(knowledge.Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	by := make(map[string]store.Row, len(found))
	for _, a := range found {
		by[store.Str(a, "id")] = a
	}
	out := make([]store.Row, 0, len(found))
	for _, id := range ids {
		if a, ok := by[id]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// tagOf is the review tag of a row.
func (w *wb) tagOf(r store.Row) string {
	return w.c.ReviewTag(r)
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
func (c *counter) dict() map[string]int {
	if c.n == nil {
		return map[string]int{}
	}
	return c.n
}

// facets lists the counts with the label of what each counts, most common first.
func (c *counter) facets(label func(any) string) []facet {
	out := make([]facet, 0, len(c.order))
	for _, k := range c.common() {
		out = append(out, facet{ID: k, Label: label(k), N: c.n[k]})
	}
	return out
}

// common lists the keys most common first.
func (c *counter) common() []string {
	keys := append([]string(nil), c.order...)
	sort.SliceStable(keys, func(i, j int) bool { return c.n[keys[i]] > c.n[keys[j]] })
	return keys
}

// page cuts a list to offset and limit. A negative one counts as zero.
func page[T any](xs []T, offset, limit int) []T {
	offset = max(offset, 0)
	if offset >= len(xs) {
		return []T{}
	}
	end := min(len(xs), offset+max(limit, 0))
	return xs[offset:end]
}

// list is a list that is never nil, so that JSON writes an empty one as [].
func list[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// strList reads a JSON list of strings.
func strList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, s := range x {
			out = append(out, loose.Show(s))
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
func (g *API) unmapped(ctx context.Context, docID string) ([]store.Row, error) {
	st, err := g.d.Extraction.St.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	return st.Rows(ctx, extraction.Unmapped, store.Query{Where: expr.Eq("doc_id", docID)})
}
