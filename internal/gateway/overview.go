// The workbench overview, the ontology map and one element's page: counts across every domain, the ontology with
// instance and fact counts, and a class or property with its history, evidence, members or facts.

package gateway

import (
	"sort"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// summary answers GET /ui/summary.
func (g *Gateway) summary(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	m, err := w.metrics()
	if err != nil {
		return nil, err
	}
	suggested, err := w.r.OpenSuggestions(c.ctx)
	if err != nil {
		return nil, err
	}
	items, err := w.reviewRows(review.Items, expr.Eq("status", "open"))
	if err != nil {
		return nil, err
	}
	open := &counter{}
	for _, i := range items {
		open.add(store.Str(i, "kind"))
	}
	sets, err := w.regRows(registry.ChangeSets, expr.In("status", "applied", "partially_reviewed", "proposed"),
		expr.Desc("created_at"))
	if err != nil {
		return nil, err
	}
	recent, err := w.history(histQuery{humansOnly: true, limit: 8})
	if err != nil {
		return nil, err
	}
	runs, err := w.in.Store().Rows(c.ctx, ingest.Runs, store.Query{Order: []expr.Order{expr.Desc("started_at")},
		Limit: 4})
	if err != nil {
		return nil, err
	}
	mode, _ := review.Mode(c.ctx)
	return map[string]any{"ontology_version": w.o.VersionString(), "backend": backendName(c.ctx),
		"counts": m["counts"], "review": m["review"], "open_items": open.dict(), "suggestions": suggested,
		"changesets_to_review": pickAll(page(sets, 0, 5), "id", "status", "kind", "author", "version_after",
			"rationale", "created_at"),
		"review_mode": modeName(mode), "recent": recent["items"],
		"runs": pickAll(runs, "id", "kind", "status", "started_at", "finished_at")}, nil
}

// modeName names the review mode.
func modeName(gated bool) string {
	if gated {
		return "gated"
	}
	return "incremental"
}

// pickAll keeps some fields of every row.
func pickAll(rows []store.Row, keys ...string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		m := map[string]any{}
		for _, k := range keys {
			m[k] = r[k]
		}
		out = append(out, m)
	}
	return out
}

// metrics are the counts of the overview (service.metrics, the parts the workbench shows).
func (w *wb) metrics() (map[string]any, error) {
	facts, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return nil, err
	}
	by, live, all := &counter{}, &counter{}, &counter{}
	for _, a := range facts {
		st := store.Str(a, "status")
		by.add(st)
		if liveStates[st] || st == "rejected" {
			live.add(w.tagOf(a))
		}
		if st != "retracted" {
			all.add(w.tagOf(a))
		}
	}
	counts, err := w.counts(by)
	if err != nil {
		return nil, err
	}
	rv, err := w.reviewCounts()
	if err != nil {
		return nil, err
	}
	rv["facts"] = live.dict()
	return map[string]any{"counts": counts, "review": rv}, nil
}

// counts are the row counts of the overview.
func (w *wb) counts(byStatus *counter) (map[string]any, error) {
	docs, err := w.in.Store().Count(w.ctx, ingest.Documents, nil)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, e := range w.c.Ents {
		if store.Str(e, "status") == "active" {
			n++
		}
	}
	open, err := w.r.Store().Count(w.ctx, review.Items, expr.Eq("status", "open"))
	if err != nil {
		return nil, err
	}
	proposed, err := w.reg.St.Count(w.ctx, registry.ChangeSets, expr.Eq("status", "proposed"))
	if err != nil {
		return nil, err
	}
	applied, err := w.reg.St.Count(w.ctx, registry.ChangeSets, expr.In("status", "applied", "partially_reviewed"))
	if err != nil {
		return nil, err
	}
	rules, err := w.r.ActiveRules(w.ctx, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"documents": docs, "entities": n, "assertions": byStatus.dict(),
		"open_review_items": open, "proposed_changesets": proposed, "unreviewed_applied_changesets": applied,
		"rules": len(rules)}, nil
}

// reviewCounts are the tags of entities, classes and properties (review_counts).
func (w *wb) reviewCounts() (map[string]any, error) {
	ents := &counter{}
	for _, e := range w.c.Ents {
		if store.Str(e, "status") != "merged" {
			ents.add(w.tagOf(e))
		}
	}
	view, err := w.g.OntologyView(w.ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]any{"entities": ents.dict()}
	for _, k := range []string{"classes", "properties"} {
		c := &counter{}
		for _, el := range view[k].([]any) {
			c.add(str(el.(map[string]any)["review"]))
		}
		out[k] = c.dict()
	}
	return out, nil
}

// graph answers GET /ui/graph.
func (g *Gateway) graph(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	d, err := g.OntologyView(c.ctx, c.q("version", ""))
	if err != nil {
		return nil, err
	}
	inst, facts := map[string]int{}, map[string]int{}
	for _, e := range w.c.Ents {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		facts[store.Str(a, "property_id")]++
	}
	labels := map[string]string{}
	for _, el := range d["classes"].([]any) {
		m := el.(map[string]any)
		m["instances"] = inst[str(m["id"])]
		labels[str(m["id"])] = str(m["label"])
	}
	for _, el := range d["properties"].([]any) {
		m := el.(map[string]any)
		m["facts"] = facts[str(m["id"])]
		m["domain_label"] = labels[str(m["domain"])]
		m["range_label"] = m["range"]
		if m["kind"] == "object" {
			if l, ok := labels[str(m["range"])]; ok {
				m["range_label"] = l
			}
		}
	}
	d["latest"] = w.o.VersionString()
	return d, nil
}

// element answers GET /ui/elements/{id}.
func (g *Gateway) element(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	eid := c.path("id")
	el := w.o.Get(eid)
	if el == nil {
		return nil, notFoundErr(eid)
	}
	view, err := w.elementView(eid)
	if err != nil {
		return nil, err
	}
	hist, err := w.elementHistory(eid)
	if err != nil {
		return nil, err
	}
	evidence, err := w.elementEvidence(eid, view)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"element": view, "history": page(hist, 0, 30), "evidence": evidence}
	if cl, ok := el.(*registry.ClassDef); ok {
		w.classPage(cl, out)
		return out, nil
	}
	return out, w.propertyPage(eid, view, out)
}

// notFoundErr is the 404 of a missing id, worded as Python's KeyError.
func notFoundErr(id string) error {
	return status(404, "not found: %s", pyRepr(id))
}

// elementView is the element as the ontology view shows it.
func (w *wb) elementView(eid string) (map[string]any, error) {
	d, err := w.g.OntologyView(w.ctx, "")
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"classes", "properties"} {
		for _, el := range d[k].([]any) {
			if m := el.(map[string]any); m["id"] == eid {
				return m, nil
			}
		}
	}
	return nil, notFoundErr(eid)
}

// elementHistory is the TBox log entries about an element, newest first.
func (w *wb) elementHistory(eid string) ([]map[string]any, error) {
	rows, err := w.regRows(registry.OpLog, expr.Eq("layer", "tbox"), expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		op := store.Map(r, "op")
		if !touches(op, eid, "id", "target", "source", "a", "b") {
			continue
		}
		out = append(out, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label), "author": r["author"],
			"author_kind": r["author_kind"], "version": r["version"], "at": r["created_at"],
			"changeset_id": r["changeset_id"]})
	}
	return out, nil
}

// touches says whether one of an op's fields names id.
func touches(op map[string]any, id string, keys ...string) bool {
	for _, k := range keys {
		if s, ok := op[k].(string); ok && s == id {
			return true
		}
	}
	return false
}

// elementEvidence is the evidence of the op that proposed an element; it also sets the view's proposal.
func (w *wb) elementEvidence(eid string, view map[string]any) ([]any, error) {
	ops, err := w.regRows(registry.ChangeOps, nil, expr.Asc("changeset_id"), expr.Asc("idx"))
	if err != nil {
		return nil, err
	}
	for _, co := range ops {
		op := store.Map(co, "op")
		if op["id"] != eid || (op["op"] != "add_class" && op["op"] != "add_property") {
			continue
		}
		docs, _, err := w.docs()
		if err != nil {
			return nil, err
		}
		view["proposal"] = map[string]any{"confidence": co["confidence"], "support": co["support"],
			"changeset_id": co["changeset_id"], "op_id": co["id"], "status": co["status"]}
		return withTitles(co["evidence"], docs, 6), nil
	}
	return []any{}, nil
}

// withTitles copies up to n evidence entries, each with its document's title.
func withTitles(v any, docs map[string]store.Row, n int) []any {
	list, _ := v.([]any)
	out := []any{}
	for _, e := range page(list, 0, n) {
		m := map[string]any{}
		for k, x := range e.(map[string]any) {
			m[k] = x
		}
		m["doc_title"] = ""
		if d, ok := docs[str(m["doc_id"])]; ok {
			m["doc_title"] = d["title"]
		}
		out = append(out, m)
	}
	return out
}

// classPage adds a class's line, children, properties and members.
func (w *wb) classPage(cl *registry.ClassDef, out map[string]any) {
	eid := cl.ID
	line := append([]string{eid}, w.o.Ancestors(eid)...)
	var props []map[string]any
	for _, p := range w.o.ActiveProperties("") {
		inLine := contains(line, p.Domain)
		rangeIn := p.Kind == "object" && contains(line, p.Range)
		if !inLine && !rangeIn {
			continue
		}
		props = append(props, w.classProperty(p, eid, inLine, rangeIn))
	}
	ids := append([]string{eid}, w.o.Descendants(eid)...)
	var members []store.Row
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && contains(ids, store.Str(e, "class_id")) {
			members = append(members, e)
		}
	}
	sort.SliceStable(members, func(i, j int) bool {
		a, b := store.Str(members[i], "name"), store.Str(members[j], "name")
		return a < b || (a == b && store.Str(members[i], "id") < store.Str(members[j], "id"))
	})
	var inst []map[string]any
	for _, e := range page(members, 0, 24) {
		inst = append(inst, map[string]any{"id": e["id"], "name": e["name"], "review": w.tagOf(e)})
	}
	anc := w.o.Ancestors(eid)
	ancestors := []map[string]any{}
	for i := len(anc) - 1; i >= 0; i-- {
		ancestors = append(ancestors, map[string]any{"id": anc[i], "label": w.label(anc[i])})
	}
	children := []map[string]any{}
	for _, ch := range w.o.Children(eid) {
		children = append(children, map[string]any{"id": ch, "label": w.label(ch)})
	}
	out["kind"], out["ancestors"], out["children"] = "class", ancestors, children
	out["properties"], out["instance_count"], out["instances"] = orEmpty(props), len(members), orEmpty(inst)
}

// orEmpty keeps a nil list as an empty JSON list.
func orEmpty(xs []map[string]any) []map[string]any {
	if xs == nil {
		return []map[string]any{}
	}
	return xs
}

// classProperty is one property on a class's page.
func (w *wb) classProperty(p *registry.PropertyDef, eid string, inLine, rangeIn bool) map[string]any {
	rl := p.Range
	if p.Kind == "object" {
		rl = w.label(p.Range)
	}
	tag := w.c.Tags[p.ID]
	if tag == "" {
		tag = "UNREVIEWED"
		if p.Origin == "human" || p.Origin == "seed" {
			tag = "REVIEWED"
		}
	}
	return map[string]any{"id": p.ID, "label": p.Label, "kind": p.Kind, "domain": p.Domain,
		"domain_label": w.label(p.Domain), "range": p.Range, "range_label": rl, "cardinality": p.Cardinality,
		"inherited": p.Domain != eid && inLine, "incoming": rangeIn && !inLine, "review": tag, "locked": p.Locked}
}

// propertyPage adds a property's labels and its first live facts.
func (w *wb) propertyPage(eid string, view map[string]any, out map[string]any) error {
	where := expr.And(expr.Eq("property_id", eid), expr.In("status", "committed", "pending"))
	all, err := w.rows(knowledge.Assertions, where, expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return err
	}
	rows := page(all, 0, 12)
	ids := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, store.Str(a, "id"))
	}
	ev, err := w.evidence(ids)
	if err != nil {
		return err
	}
	facts := []map[string]any{}
	for _, a := range rows {
		facts = append(facts, w.factWithEvidence(a, ev))
	}
	rl := view["range"]
	if view["kind"] == "object" {
		rl = w.label(view["range"])
	}
	out["kind"], out["domain_label"], out["range_label"] = "property", w.label(view["domain"]), rl
	out["fact_count"], out["facts"] = len(all), facts
	return nil
}
