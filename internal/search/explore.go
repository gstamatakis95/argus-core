// Read models of the knowledge graph: a fact joined with its entities, property, review tag and evidence. The fact and
// entity lists with their filters. Every read goes through the knowledge store, so a context that looks at a past point
// reads that point.

package search

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// Explorer reads joined views of the graph.
type Explorer struct {
	K        *store.Store
	Review   knowledge.Review
	Docs     docs.Reader
	Registry Registry
	once     *onceRead
}

// onceRead keeps what Load has read, by the point it was read at.
type onceRead struct {
	mu sync.Mutex
	at map[bitemporal.Point]*Lookups
}

// Once is an explorer that reads the names of things once for each point in time. It is made for one question, and does
// not see entities that come later.
func (x *Explorer) Once() *Explorer {
	out := *x
	out.once = &onceRead{at: map[bitemporal.Point]*Lookups{}}
	return &out
}

// Load reads the vocabulary, the entities and the review tags at the context's point. Nobody may change what it
// returns.
func (x *Explorer) Load(ctx context.Context) (*Lookups, error) {
	if x.once == nil {
		return x.load(ctx)
	}
	x.once.mu.Lock()
	defer x.once.mu.Unlock()
	at := bitemporal.Point{}
	if p := store.ViewOf(ctx); p != nil {
		at = *p
	}
	if g := x.once.at[at]; g != nil {
		return g, nil
	}
	g, err := x.load(ctx)
	if err == nil {
		x.once.at[at] = g
	}
	return g, err
}

// load is Load without the memory.
func (x *Explorer) load(ctx context.Context) (*Lookups, error) {
	o, err := x.Registry.Schema(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := x.K.Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	g := &Lookups{Schema: o, Graph: factview.Graph{Words: o, Entities: make(map[string]store.Row, len(rows)),
		Tags: map[string]string{}}}
	for _, e := range rows {
		g.Entities[store.Str(e, "id")] = e
	}
	if x.Review != nil {
		if g.Tags, err = x.Review.Tags(ctx); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// Lookups is what one read loads once: the ontology, every entity and the review tags.
type Lookups struct {
	factview.Graph
	Schema *Schema
}

// Active are the entities that are not merged away, oldest first.
func (g *Lookups) Active() []store.Row {
	var out []store.Row
	for _, e := range g.Entities {
		if store.Str(e, "status") == "active" {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b store.Row) int {
		return cmp.Or(cmp.Compare(store.Str(a, "created_at"), store.Str(b, "created_at")),
			cmp.Compare(store.Str(a, "id"), store.Str(b, "id")))
	})
	return out
}

// Evidence reads the evidence of facts in text order, each with its document's title.
func (x *Explorer) Evidence(ctx context.Context, ids []string) (map[string][]factview.Evidence, error) {
	out := map[string][]factview.Evidence{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := x.K.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...),
		Order: []expr.Order{expr.Asc("start")}})
	if err != nil || len(rows) == 0 {
		return out, err
	}
	cited := map[string]bool{}
	for _, r := range rows {
		cited[store.Str(r, "doc_id")] = true
	}
	sources, err := titles(ctx, x.Docs, basic.SortedKeys(cited))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		e := factview.EvidenceOf(r)
		e.DocTitle = e.DocID
		if d, ok := sources[e.DocID]; ok {
			e.DocTitle = d.Title
		}
		out[e.TargetID] = append(out[e.TargetID], e)
	}
	for _, es := range out {
		slices.SortStableFunc(es, func(a, b factview.Evidence) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start),
				strings.Compare(sources[a.DocID].CreatedAt, sources[b.DocID].CreatedAt), strings.Compare(a.ID, b.ID))
		})
	}
	return out, nil
}

// FactQuery filters the fact list.
type FactQuery struct {
	Q          string
	Review     string
	State      string
	PropertyID string
	ClassID    string
	EntityID   string
	Limit      int
}

// Facts lists facts, newest first, with their evidence. The total counts every match.
func (x *Explorer) Facts(ctx context.Context, q FactQuery) ([]factview.Cited, int, error) {
	g, err := x.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	var where []expr.Expr
	if q.PropertyID != "" {
		where = append(where, expr.Eq("property_id", q.PropertyID))
	}
	if q.EntityID != "" {
		where = append(where, expr.Or(expr.Eq("subject_id", q.EntityID), expr.Eq("object_id", q.EntityID)))
	}
	rows, err := x.K.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(where...),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, 0, err
	}
	facts := g.filter(rows, q)
	slices.SortStableFunc(facts, func(a, b factview.Fact) int { return cmp.Compare(b.CreatedAt, a.CreatedAt) })
	total := len(facts)
	if q.Limit > 0 && len(facts) > q.Limit {
		facts = facts[:q.Limit]
	}
	out, err := x.Cite(ctx, facts)
	return out, total, err
}

// filter applies the state, class, text and review filters to fact rows.
func (g *Lookups) filter(rows []store.Row, q FactQuery) []factview.Fact {
	tags := TagSet(q.Review)
	states, classes := StateSet(q.State, tags), g.Schema.Family(q.ClassID)
	text := textutil.Fold(strings.TrimSpace(q.Q))
	var out []factview.Fact
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := g.Fact(a)
		if f.TouchesClass(classes) && (len(tags) == 0 || tags[f.Review]) && Mentions(f, text) {
			out = append(out, f)
		}
	}
	return out
}

// TagSet reads a list of review tags with commas between them.
func TagSet(list string) map[string]bool {
	out := map[string]bool{}
	for t := range strings.SplitSeq(strings.ToUpper(list), ",") {
		if t != "" {
			out[t] = true
		}
	}
	return out
}

// StateSet is the fact states a filter keeps, nil for all of them: "live" (also when empty), "all" or one state. Live
// facts with the tag REJECTED do not exist, so who asks for those means all.
func StateSet(state string, tags map[string]bool) map[string]bool {
	switch {
	case state == "all" || ((state == "" || state == "live") && tags["REJECTED"]):
		return nil
	case state == "" || state == "live":
		return map[string]bool{"committed": true, "pending": true}
	}
	return map[string]bool{state: true}
}

// Mentions tells whether a folded text is in what a fact says.
func Mentions(f factview.Fact, folded string) bool {
	if folded == "" {
		return true
	}
	says := joinNonEmpty([]string{f.SubjectName(), f.Property.Label, f.ObjectName(), Text(f.Value)}, " ")
	return strings.Contains(textutil.Fold(says), folded)
}

// Cite adds the evidence of each fact.
func (x *Explorer) Cite(ctx context.Context, facts []factview.Fact) ([]factview.Cited, error) {
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = f.ID
	}
	evidence, err := x.Evidence(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]factview.Cited, len(facts))
	for i, f := range facts {
		out[i] = f.Cite(evidence[f.ID])
	}
	return out, nil
}

// Fact reads one fact with all its evidence, nil when there is no such fact.
func (x *Explorer) Fact(ctx context.Context, id string) (*factview.Cited, error) {
	got, err := x.FactsNamed(ctx, []string{id})
	if err != nil || len(got) == 0 {
		return nil, err
	}
	return &got[0], nil
}

// FactsNamed reads the facts with the given ids, in that order and with all their evidence, without those that do not
// exist.
func (x *Explorer) FactsNamed(ctx context.Context, ids []string) ([]factview.Cited, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := x.K.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.In("id", ids...)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	g, err := x.Load(ctx)
	if err != nil {
		return nil, err
	}
	evidence, err := x.Evidence(ctx, ids)
	if err != nil {
		return nil, err
	}
	at := map[string]store.Row{}
	for _, a := range rows {
		at[store.Str(a, "id")] = a
	}
	out := make([]factview.Cited, 0, len(rows))
	for _, id := range ids {
		if a := at[id]; a != nil {
			out = append(out, g.Fact(a).CiteAll(evidence[id]))
		}
	}
	return out, nil
}

// Entities lists the entities of a class and its subclasses (every class when empty) at a point or within a period of
// the world, by name. The total counts every match, and undated those of them without a date.
func (x *Explorer) Entities(ctx context.Context, classID string, at When, limit int) (out []factview.Entity, total,
	undated int, err error) {
	g, err := x.Load(store.WithView(ctx, bitemporal.Point{ValidAt: at.ValidAt, TxAt: at.TxAt}))
	if err != nil {
		return nil, 0, 0, err
	}
	classes := g.Schema.Family(classID)
	for _, e := range g.Active() {
		from, to := store.Str(e, "valid_from"), store.Str(e, "valid_to")
		if classes != nil && !classes[store.Str(e, "class_id")] ||
			!bitemporal.Overlaps(from, to, at.ValidFrom, at.ValidTo) {
			continue
		}
		out = append(out, *g.Entity(e))
		if from == "" && to == "" {
			undated++
		}
	}
	slices.SortStableFunc(out, func(a, b factview.Entity) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	total = len(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, undated, nil
}

// str reads a value as a string, nil is empty.
func str(v any) string {
	s, _ := v.(string)
	return s
}
