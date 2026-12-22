// Read models of the knowledge graph (the port of the parts of Python's explore that search and ask use): a fact
// joined with its entities, property, review tag and evidence; the fact and entity lists with their filters. Every
// read goes through the knowledge store, so a context that looks at a past point reads that point.

package search

import (
	"context"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/docs"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// LiveFactStates are the statuses of facts in the live view.
var LiveFactStates = []string{"committed", "pending"}

// Explorer reads joined views of the graph.
type Explorer struct {
	K        *store.Store
	Review   knowledge.Review
	Docs     docs.Reader
	Registry Registry
}

// Ctx is what one read loads once: the ontology, every entity and the review tags.
type Ctx struct {
	O    *Schema
	Ents map[string]store.Row
	Tags map[string]string
}

// Load reads the shared lookups at the context's point.
func (x *Explorer) Load(ctx context.Context) (*Ctx, error) {
	o, err := x.Registry.Schema(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := x.K.Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	c := &Ctx{O: o, Ents: map[string]store.Row{}, Tags: map[string]string{}}
	for _, e := range rows {
		c.Ents[store.Str(e, "id")] = e
	}
	if x.Review != nil {
		if c.Tags, err = x.Review.Tags(ctx); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Resolve follows merge redirects to the surviving entity row; nil when there is none.
func Resolve(ents map[string]store.Row, id string) store.Row {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		e, ok := ents[id]
		if !ok {
			return nil
		}
		seen[id] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e
		}
		id = store.Str(e, "merged_into")
	}
	return nil
}

// TagOf is the review tag of a row: its tag, else REJECTED for a rejected row, REVIEWED for a person's,
// UNREVIEWED for an agent's.
func TagOf(r store.Row, tags map[string]string) string {
	if t, ok := tags[store.Str(r, "id")]; ok {
		return t
	}
	if store.Str(r, "status") == "rejected" {
		return "REJECTED"
	}
	if store.Str(r, "origin") == "human" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// EntRef is an entity as a fact view names it.
func (c *Ctx) EntRef(e store.Row) map[string]any {
	if e == nil {
		return nil
	}
	cid := store.Str(e, "class_id")
	var label any
	if cl, ok := c.O.Class(cid); ok {
		label = cl.Label
	}
	return map[string]any{"id": store.Str(e, "id"), "name": store.Str(e, "name"), "class_id": e["class_id"],
		"class": label}
}

// Fact is the view of one fact row; with evidence, its first four passages and their count.
func (c *Ctx) Fact(a store.Row, evidence []map[string]any) map[string]any {
	pid := store.Str(a, "property_id")
	prop := map[string]any{"id": pid, "label": pid, "kind": nil, "range": nil, "cardinality": nil}
	if p, ok := c.O.Property(pid); ok {
		prop = map[string]any{"id": pid, "label": p.Label, "kind": p.Kind, "range": p.Range,
			"cardinality": p.Cardinality}
	}
	s := Resolve(c.Ents, store.Str(a, "subject_id"))
	var ob store.Row
	if store.Str(a, "object_id") != "" {
		ob = Resolve(c.Ents, store.Str(a, "object_id"))
	}
	f := store.Map(a, "features")
	value := a["value"]
	if value == nil {
		value = a["value_norm"]
	}
	violations := f["violations"]
	if violations == nil {
		violations = []any{}
	}
	out := map[string]any{"id": store.Str(a, "id"), "subject": refOrNil(c.EntRef(s)), "object": refOrNil(c.EntRef(ob)),
		"property": prop, "value": value, "value_norm": a["value_norm"], "assertion_status": a["assertion_status"],
		"confidence": a["confidence"], "state": a["status"], "review": TagOf(a, c.Tags),
		"flagged": truthy(f["flagged"]), "violations": violations, "support": f["support"],
		"locked": store.Bool(a, "locked"), "origin": a["origin"], "speaker": a["speaker"],
		"suggested_by": f["suggested_by"],
		"valid_from":   a["valid_from"], "valid_to": a["valid_to"], "created_at": a["created_at"]}
	if evidence != nil {
		out["evidence"] = evidence[:min(4, len(evidence))]
		out["evidence_count"] = len(evidence)
	}
	return out
}

// refOrNil keeps a nil map as an untyped nil, so a missing end reads as null.
func refOrNil(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

// truthy is Python's truth of a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// Evidence reads the evidence of facts in text order, each with its document's title.
func (x *Explorer) Evidence(ctx context.Context, ids []string) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := x.K.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...),
		Order: []expr.Order{expr.Asc("start")}})
	if err != nil || len(rows) == 0 {
		return out, err
	}
	cited := map[string]bool{}
	for _, ev := range rows {
		cited[store.Str(ev, "doc_id")] = true
	}
	sources, err := titles(ctx, x.Docs, keys(cited))
	if err != nil {
		return nil, err
	}
	for _, ev := range rows {
		m := map[string]any{}
		for k, v := range ev {
			if k != "tenant" && k != "namespace" {
				m[k] = v
			}
		}
		did := store.Str(ev, "doc_id")
		m["doc_title"] = did
		if d, ok := sources[did]; ok {
			m["doc_title"] = d.Title
		}
		out[store.Str(ev, "target_id")] = append(out[store.Str(ev, "target_id")], m)
	}
	for _, es := range out {
		sort.SliceStable(es, func(i, j int) bool { return evidenceBefore(es[i], es[j], sources) })
	}
	return out, nil
}

// evidenceBefore orders evidence by its place in the text, then by when its document arrived (the order the
// Python store keeps rows that start at the same place).
func evidenceBefore(a, b map[string]any, sources map[string]documents.Document) bool {
	if sa, sb := intOf(a["start"]), intOf(b["start"]); sa != sb {
		return sa < sb
	}
	da, db := sources[str(a["doc_id"])], sources[str(b["doc_id"])]
	if da.CreatedAt != db.CreatedAt {
		return da.CreatedAt < db.CreatedAt
	}
	return str(a["id"]) < str(b["id"])
}

// intOf reads a number as an int.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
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

// Facts lists fact views, newest first, with their evidence; the total counts every match.
func (x *Explorer) Facts(ctx context.Context, q FactQuery) ([]map[string]any, int, error) {
	c, err := x.Load(ctx)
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
	out := x.filterFacts(c, rows, q)
	sort.SliceStable(out, func(i, j int) bool { return str(out[i]["created_at"]) > str(out[j]["created_at"]) })
	total := len(out)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, total, x.attach(ctx, out)
}

// filterFacts applies the state, class, text and review filters to fact rows.
func (x *Explorer) filterFacts(c *Ctx, rows []store.Row, q FactQuery) []map[string]any {
	want, states := factStates(q)
	var classes map[string]bool
	if q.ClassID != "" {
		classes = map[string]bool{q.ClassID: true}
		for _, d := range c.O.Descendants(q.ClassID) {
			classes[d] = true
		}
	}
	ql := strings.ToLower(strings.TrimSpace(q.Q))
	var out []map[string]any
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := c.Fact(a, nil)
		if classes != nil && !endIn(f["subject"], classes) && !endIn(f["object"], classes) {
			continue
		}
		if ql != "" && !strings.Contains(factHay(f), ql) {
			continue
		}
		if len(want) > 0 && !want[str(f["review"])] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// factStates are the review tags and the fact statuses a query keeps (nil: every status).
func factStates(q FactQuery) (map[string]bool, map[string]bool) {
	want := map[string]bool{}
	for _, r := range strings.Split(strings.ToUpper(q.Review), ",") {
		if r != "" {
			want[r] = true
		}
	}
	switch q.State {
	case "", "live":
		if want["REJECTED"] {
			return want, nil
		}
		return want, map[string]bool{"committed": true, "pending": true}
	case "all":
		return want, nil
	}
	return want, map[string]bool{q.State: true}
}

// endIn tells whether an end of a fact view is of one of the classes.
func endIn(end any, classes map[string]bool) bool {
	m, ok := end.(map[string]any)
	return ok && classes[str(m["class_id"])]
}

// factHay is the lowercased text a fact view is matched against.
func factHay(f map[string]any) string {
	var parts []string
	for _, v := range []any{nameOf(f["subject"]), f["property"].(map[string]any)["label"], nameOf(f["object"]),
		f["value"]} {
		if s := PyStr(v); s != "" && v != nil {
			parts = append(parts, s)
		}
	}
	return strings.ToLower(strings.Join(parts, " "))
}

// nameOf is the name of an entity reference, or nil.
func nameOf(v any) any {
	if m, ok := v.(map[string]any); ok {
		return m["name"]
	}
	return nil
}

// attach adds the evidence of each fact view.
func (x *Explorer) attach(ctx context.Context, fs []map[string]any) error {
	ids := make([]string, len(fs))
	for i, f := range fs {
		ids[i] = str(f["id"])
	}
	ev, err := x.Evidence(ctx, ids)
	if err != nil {
		return err
	}
	for _, f := range fs {
		e := ev[str(f["id"])]
		if e == nil {
			e = []map[string]any{}
		}
		f["evidence"] = e[:min(4, len(e))]
		f["evidence_count"] = len(e)
	}
	return nil
}

// Fact reads one fact view with all its evidence; nil when there is no such fact.
func (x *Explorer) Fact(ctx context.Context, id string) (map[string]any, error) {
	a, err := x.K.Get(ctx, knowledge.Assertions, id)
	if err != nil || a == nil {
		return nil, err
	}
	c, err := x.Load(ctx)
	if err != nil {
		return nil, err
	}
	ev, err := x.Evidence(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	e := ev[id]
	if e == nil {
		e = []map[string]any{}
	}
	f := c.Fact(a, e)
	f["evidence"] = e
	f["evidence_count"] = len(e)
	return f, nil
}

// Entities lists the entities of a class and its subclasses (every class when empty), by name; the total counts
// every match.
func (x *Explorer) Entities(ctx context.Context, classID string, limit int) ([]map[string]any, int, error) {
	c, err := x.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := x.K.Rows(ctx, knowledge.Entities, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, 0, err
	}
	classes := map[string]bool{classID: true}
	for _, d := range c.O.Descendants(classID) {
		classes[d] = true
	}
	var out []map[string]any
	for _, e := range rows {
		if store.Str(e, "status") == "merged" || (classID != "" && !classes[store.Str(e, "class_id")]) {
			continue
		}
		m := c.EntRef(e)
		m["status"], m["aliases"], m["review"] = e["status"], store.Strings(e, "aliases"), TagOf(e, c.Tags)
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(str(out[i]["name"])) < strings.ToLower(str(out[j]["name"]))
	})
	total := len(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, nil
}

// str reads a value as a string; nil is empty.
func str(v any) string {
	s, _ := v.(string)
	return s
}
