// The change set, source and search screens of the workbench: change sets with their op counts and sentences,
// the document list and one document with its highlighted evidence and mentions, and the quick search.

package gateway

import (
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// uiChangesets answers GET /ui/changesets: the latest hundred change sets with their op counts.
func (g *Gateway) uiChangesets(c *call) (any, error) {
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	sets, err := reg.St.Rows(c.ctx, registry.ChangeSets, store.Query{Order: []expr.Order{expr.Desc("created_at")},
		Limit: 100})
	if err != nil {
		return nil, err
	}
	ops, err := reg.St.Rows(c.ctx, registry.ChangeOps, store.Query{})
	if err != nil {
		return nil, err
	}
	by := map[string]*counter{}
	for _, o := range ops {
		id := store.Str(o, "changeset_id")
		if by[id] == nil {
			by[id] = &counter{}
		}
		by[id].add(store.Str(o, "status"))
	}
	out := make([]map[string]any, 0, len(sets))
	for _, cs := range sets {
		m := map[string]any{}
		for _, k := range []string{"id", "status", "kind", "author", "base_version", "version_after", "rationale",
			"created_at", "decided_at"} {
			m[k] = cs[k]
		}
		cnt := by[store.Str(cs, "id")]
		if cnt == nil {
			cnt = &counter{}
		}
		n := 0
		for _, v := range cnt.n {
			n += v
		}
		m["ops"], m["op_count"] = cnt.dict(), n
		out = append(out, m)
	}
	return out, nil
}

// uiChangeset answers GET /ui/changesets/{id}: a change set with each op worded.
func (g *Gateway) uiChangeset(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	id := c.path("id")
	cs, err := w.reg.St.Get(c.ctx, registry.ChangeSets, id)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFoundErr(id)
	}
	rows, err := w.regRows(registry.ChangeOps, expr.Eq("changeset_id", id), expr.Asc("idx"))
	if err != nil {
		return nil, err
	}
	names := opNames(rows)
	lab := func(x any) string {
		got := w.label(x)
		if s, ok := x.(string); ok && got == s {
			if n, ok := names[s]; ok {
				return n
			}
		}
		return got
	}
	docs, _, err := w.docs()
	if err != nil {
		return nil, err
	}
	ops := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		ops = append(ops, w.changeOp(r, lab, docs))
	}
	out := withScope(c.ctx, cs)
	out["ops"] = ops
	return out, nil
}

// opNames are the labels the ops of a change set give the ids they make.
func opNames(rows []store.Row) map[string]string {
	names := map[string]string{}
	for _, r := range rows {
		op := store.Map(r, "op")
		if id := pyStrOr(op["id"]); id != "" {
			names[id] = pyStrOr(op["label"])
		}
		into, _ := op["into"].([]any)
		for _, p := range into {
			m, _ := p.(map[string]any)
			names[pyStrOr(m["id"])] = pyStrOr(m["label"])
		}
	}
	return names
}

// changeOp is one op of a change set as the review screen shows it.
func (w *wb) changeOp(r store.Row, lab labeler, docs map[string]store.Row) map[string]any {
	op := store.Map(r, "op")
	target := firstOf(op, "id", "target", "source")
	var kind any
	if s, ok := target.(string); ok {
		switch w.o.Get(s).(type) {
		case *registry.ClassDef:
			kind = "class"
		case *registry.PropertyDef:
			kind = "property"
		}
	}
	return map[string]any{"id": r["id"], "op": op, "text": describeOp(op, lab), "status": r["status"],
		"confidence": r["confidence"], "support": r["support"], "reason": r["reason"], "note": r["note"],
		"target": target, "target_kind": kind, "evidence": withTitles(r["evidence"], docs, 3)}
}

// documentsRoute answers GET /ui/documents.
func (g *Gateway) documentsRoute(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 50)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	return w.documents(c.q("q", ""), c.q("source_type", ""), offset, min(limit, 500))
}

// docCounts are the facts and entities each document backs.
func (w *wb) docCounts() (map[string]map[string]bool, map[string]map[string]bool, error) {
	add := func(m map[string]map[string]bool, k, v string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	evs, err := w.rows(knowledge.Evidence, expr.Eq("target_kind", "assertion"))
	if err != nil {
		return nil, nil, err
	}
	facts, ents := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, e := range evs {
		add(facts, store.Str(e, "doc_id"), store.Str(e, "target_id"))
	}
	ms, err := w.rows(knowledge.Mentions, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		add(ents, store.Str(m, "doc_id"), store.Str(m, "entity_id"))
	}
	return facts, ents, nil
}

// documents is the document list, newest date first, with its source type facet.
func (w *wb) documents(q, sourceType string, offset, limit int) (map[string]any, error) {
	facts, ents, err := w.docCounts()
	if err != nil {
		return nil, err
	}
	all, err := w.in.Store().Rows(w.ctx, ingest.Documents, store.Query{Order: []expr.Order{expr.Desc("created_at")}})
	if err != nil {
		return nil, err
	}
	ql := strings.TrimSpace(lower(q))
	rows := []map[string]any{}
	types := &counter{}
	for _, d := range all {
		if store.Str(d, "status") == "superseded" || (sourceType != "" && store.Str(d, "source_type") != sourceType) {
			continue
		}
		row, ok := docRow(d, ql)
		if !ok {
			continue
		}
		id := store.Str(d, "id")
		row["facts"], row["entities"] = len(facts[id]), len(ents[id])
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := pyStrOr(rows[i]["date"]), pyStrOr(rows[j]["date"])
		if a != b {
			return a > b
		}
		return str(rows[i]["title"]) > str(rows[j]["title"])
	})
	for _, r := range rows {
		types.add(str(r["source_type"]))
	}
	return map[string]any{"total": len(rows), "items": page(rows, offset, limit),
		"facets": map[string]any{"source_type": types.dict()}}, nil
}

// docRow is one document of the list, with a snippet around the query; false when the query misses it.
func docRow(d store.Row, ql string) (map[string]any, bool) {
	body := store.Str(d, "body")
	pos := -1
	if ql != "" {
		pos = runeIndex(lower(body), ql)
		if pos < 0 && !strings.Contains(lower(store.Str(d, "title")), ql) {
			return nil, false
		}
	}
	title := any(store.Str(d, "title"))
	if title == "" {
		title = d["source_ref"]
	}
	var snippet any
	if pos >= 0 {
		r := []rune(body)
		snippet = strings.ReplaceAll(string(r[max(0, pos-60):min(len(r), pos+120)]), "\n", " ")
	}
	return map[string]any{"id": d["id"], "title": title, "source_type": d["source_type"],
		"source_ref": d["source_ref"], "revision": d["revision"], "date": store.Map(d, "meta")["date"],
		"length": len([]rune(body)), "snippet": snippet}, true
}

// runeIndex is the index in runes of a substring, -1 when absent.
func runeIndex(s, sub string) int {
	i := strings.Index(s, sub)
	if i < 0 {
		return -1
	}
	return len([]rune(s[:i]))
}

// documentRoute answers GET /ui/documents/{id}.
func (g *Gateway) documentRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	id := c.path("id")
	d, err := w.in.Store().Get(c.ctx, ingest.Documents, id)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, notFoundErr(id)
	}
	return w.document(d)
}

// document is one document with its segments, evidence spans, mentions, facts and unmapped words.
func (w *wb) document(d store.Row) (map[string]any, error) {
	id := store.Str(d, "id")
	spans, facts, err := w.docEvidence(id)
	if err != nil {
		return nil, err
	}
	mentions, err := w.docMentions(id)
	if err != nil {
		return nil, err
	}
	segs, err := w.in.Store().Rows(w.ctx, ingest.Segments, store.Query{Where: expr.Eq("doc_id", id),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	um, err := w.g.unmapped(w.ctx, id)
	if err != nil {
		return nil, err
	}
	unmapped := []map[string]any{}
	for _, u := range um {
		unmapped = append(unmapped, map[string]any{"label": u["label"], "kind": u["kind"], "context": u["context"]})
	}
	segments := make([]map[string]any, 0, len(segs))
	for _, s := range segs {
		segments = append(segments, withScope(w.ctx, s))
	}
	title := any(store.Str(d, "title"))
	if title == "" {
		title = d["source_ref"]
	}
	meta := store.Map(d, "meta")
	if meta == nil {
		meta = map[string]any{}
	}
	return map[string]any{"id": id, "title": title, "source_type": d["source_type"], "source_ref": d["source_ref"],
		"revision": d["revision"], "meta": meta, "body": d["body"], "segments": segments, "evidence": spans,
		"mentions": mentions, "facts": facts, "unmapped": unmapped}, nil
}

// docEvidence are a document's evidence spans, each with the facts read there, and those facts.
func (w *wb) docEvidence(id string) ([]map[string]any, map[string]any, error) {
	evs, err := w.rows(knowledge.Evidence, expr.And(expr.Eq("doc_id", id), expr.Eq("target_kind", "assertion")),
		expr.Asc("start"))
	if err != nil {
		return nil, nil, err
	}
	facts := map[string]any{}
	spans := []map[string]any{}
	if len(evs) == 0 {
		return spans, facts, nil
	}
	ids := make([]string, 0, len(evs))
	for _, e := range evs {
		ids = append(ids, store.Str(e, "target_id"))
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, nil, err
	}
	for _, a := range rows {
		facts[store.Str(a, "id")] = w.fact(a, nil)
	}
	type key struct{ s, e int64 }
	at := map[key][]any{}
	var order []key
	for _, e := range evs {
		k, t := key{store.Int(e, "start"), store.Int(e, "end")}, store.Str(e, "target_id")
		if _, ok := facts[t]; !ok || contains(strList(at[k]), t) {
			continue
		}
		if at[k] == nil {
			order = append(order, k)
		}
		at[k] = append(at[k], t)
	}
	sort.Slice(order, func(i, j int) bool {
		return order[i].s < order[j].s || (order[i].s == order[j].s && order[i].e < order[j].e)
	})
	for _, k := range order {
		spans = append(spans, map[string]any{"start": k.s, "end": k.e, "facts": at[k]})
	}
	return spans, facts, nil
}

// docMentions are the places a document names an entity.
func (w *wb) docMentions(id string) ([]map[string]any, error) {
	ms, err := w.rows(knowledge.Mentions, expr.Eq("doc_id", id), expr.Asc("start"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, m := range ms {
		if e := knowledgeResolve(w, store.Str(m, "entity_id")); e != nil {
			out = append(out, map[string]any{"start": m["start"], "end": m["end"], "entity_id": e["id"],
				"name": e["name"], "class_id": e["class_id"]})
		}
	}
	return out, nil
}

// uiSearch answers GET /ui/search: the best classes, properties, entities, facts and documents for a query.
func (g *Gateway) uiSearch(c *call) (any, error) {
	ql := strings.TrimSpace(lower(c.q("q", "")))
	empty := map[string]any{"classes": []any{}, "properties": []any{}, "entities": []any{}, "facts": []any{},
		"documents": []any{}}
	if ql == "" {
		return empty, nil
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	var cls, prp, ent []ranked
	for _, cl := range w.o.ActiveClasses() {
		if r := rank(ql, cl.Label, cl.Aliases); r >= 0 {
			cls = append(cls, ranked{r, map[string]any{"id": cl.ID, "label": cl.Label, "hint": cl.Definition}})
		}
	}
	for _, p := range w.o.ActiveProperties("") {
		if r := rank(ql, p.Label, p.Aliases); r >= 0 {
			hint := pyStrOr(w.className(p.Domain)) + " to " + p.Range
			if cl, ok := w.o.Classes[p.Range]; ok {
				hint = pyStrOr(w.className(p.Domain)) + " to " + cl.Label
			}
			prp = append(prp, ranked{r, map[string]any{"id": p.ID, "label": p.Label, "hint": hint}})
		}
	}
	for _, e := range w.ents {
		if store.Str(e, "status") != "active" {
			continue
		}
		if r := rank(ql, store.Str(e, "name"), strList(e["aliases"])); r >= 0 {
			ent = append(ent, ranked{r, map[string]any{"id": e["id"], "label": e["name"],
				"hint": firstOr(w.className(store.Str(e, "class_id")), "")}})
		}
	}
	facts, err := w.facts(factQuery{q: c.q("q", ""), state: "live", sort: "-confidence", limit: 6})
	if err != nil {
		return nil, err
	}
	docs, err := w.documents(c.q("q", ""), "", 0, 6)
	if err != nil {
		return nil, err
	}
	return map[string]any{"classes": top(cls), "properties": top(prp), "entities": top(ent),
		"facts": facts["items"], "documents": docs["items"]}, nil
}

// ranked is a search hit with its rank.
type ranked struct {
	r int
	v map[string]any
}

// rank is 0 for an exact name, 1 for a prefix, 2 for a substring, -1 for no match.
func rank(ql, label string, aliases []string) int {
	names := append([]string{lower(label)}, aliases...)
	best := -1
	for i, n := range names {
		if i > 0 {
			n = lower(n)
		}
		r := -1
		switch {
		case n == ql:
			r = 0
		case strings.HasPrefix(n, ql):
			r = 1
		case strings.Contains(n, ql):
			r = 2
		}
		if r >= 0 && (best < 0 || r < best) {
			best = r
		}
	}
	return best
}

// top is the six best hits by rank, then label.
func top(rows []ranked) []map[string]any {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].r != rows[j].r {
			return rows[i].r < rows[j].r
		}
		return lower(str(rows[i].v["label"])) < lower(str(rows[j].v["label"]))
	})
	out := []map[string]any{}
	for _, r := range page(rows, 0, 6) {
		out = append(out, r.v)
	}
	return out
}
