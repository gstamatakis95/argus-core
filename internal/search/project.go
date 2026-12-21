// Projection: the denormalised documents search ranks, built from the rows (the port of ontosvc/search/project.py).
// One builder per kind takes ids (nil for all) and returns the documents of the rows that exist; an id that comes
// back without a document is removed from the index. The same builders serve the full build and the refresh that
// follows the version log, so a document has one definition. Rows are read through the stores, so a projection
// made under a view is of that point. Affected is the dependency map: which documents one changed row touches.

package search

import (
	"context"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// Kinds are the read models, in build order.
var Kinds = []string{"entities", "facts", "documents", "chunks", "schema"}

// Projector builds documents.
type Projector struct {
	X        *Explorer
	Embedder Embedder
}

// Build returns the documents of one kind for the ids (every row when nil).
func (p *Projector) Build(ctx context.Context, kind string, ids []string) ([]Doc, error) {
	var docs []Doc
	var err error
	switch kind {
	case "facts":
		docs, err = p.facts(ctx, ids)
	case "entities":
		docs, err = p.entities(ctx, ids)
	case "documents":
		docs, err = p.documents(ctx, ids)
	case "chunks":
		docs, err = p.chunks(ctx, ids)
	case "schema":
		docs, err = p.schema(ctx, ids)
	}
	if err != nil {
		return nil, err
	}
	return docs, p.vectors(ctx, kind, docs)
}

// idFilter selects rows by id, or every row when ids is nil.
func idFilter(col string, ids []string) expr.Expr {
	if ids == nil {
		return nil
	}
	if len(ids) == 0 {
		return expr.Eq(col, "\x00")
	}
	return expr.In(col, ids...)
}

// facts projects fact rows.
func (p *Projector) facts(ctx context.Context, ids []string) ([]Doc, error) {
	rows, err := p.X.K.Rows(ctx, knowledge.Assertions, store.Query{Where: idFilter("id", ids),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	c, err := p.X.Load(ctx)
	if err != nil {
		return nil, err
	}
	fids := make([]string, len(rows))
	for i, a := range rows {
		fids[i] = store.Str(a, "id")
	}
	ev, err := p.X.Evidence(ctx, fids)
	if err != nil {
		return nil, err
	}
	out := make([]Doc, 0, len(rows))
	for _, a := range rows {
		out = append(out, factDoc(c, a, ev[store.Str(a, "id")]))
	}
	return out, nil
}

// classPath is a class and its ancestors, or just the class when the ontology does not know it.
func classPath(o *Schema, cid string) []string {
	if _, ok := o.Class(cid); ok {
		return append([]string{cid}, o.Ancestors(cid)...)
	}
	return []string{cid}
}

// factDoc projects one fact row.
func factDoc(c *Ctx, a store.Row, evs []map[string]any) Doc {
	if evs == nil {
		evs = []map[string]any{}
	}
	view := c.Fact(a, evs)
	s, _ := view["subject"].(map[string]any)
	ob, _ := view["object"].(map[string]any)
	path := func(e map[string]any) []string {
		if e == nil {
			return []string{}
		}
		return classPath(c.O, str(e["class_id"]))
	}
	sp, op := path(s), path(ob)
	objText := ""
	if ob != nil {
		objText = str(ob["name"])
	} else if view["value"] != nil {
		objText = PyStr(view["value"])
	}
	plabel := str(view["property"].(map[string]any)["label"])
	d := Doc{"id": a["id"], "property_id": a["property_id"], "property_label": plabel, "value_norm": a["value_norm"],
		"stance": a["assertion_status"], "confidence": a["confidence"], "state": a["status"],
		"live":   store.Str(a, "status") == "committed" || store.Str(a, "status") == "pending",
		"review": view["review"], "flagged": view["flagged"], "origin": a["origin"], "locked": store.Bool(a, "locked"),
		"run_id": a["run_id"], "created_at": nullable(ISO(a["created_at"])), "view": view}
	d["flagged_open"] = view["flagged"] == true && view["review"] == "UNREVIEWED"
	ends, subj := factEnds(d, a, s, ob)
	d["text"] = joinNonEmpty([]string{subj, plabel, objText}, " ")
	d["ends"], d["subject_class_path"], d["object_class_path"] = ends, sp, op
	d["classes"] = sortedSet(append(append([]string{}, sp...), op...))
	quotes, docIDs := []string{}, map[string]bool{}
	for _, e := range evs {
		if q := str(e["quote"]); q != "" && len(quotes) < 20 {
			quotes = append(quotes, q)
		}
		docIDs[str(e["doc_id"])] = true
	}
	d["quotes"], d["doc_ids"], d["proof_count"], d["has_source"] = quotes, keys(docIDs), len(evs), len(evs) > 0
	link := s != nil && ob != nil && s["id"] != ob["id"]
	d["link"], d["edge_key"] = link, nil
	if link {
		d["edge_key"] = str(s["id"]) + "|" + store.Str(a, "property_id") + "|" + str(ob["id"])
	}
	for k, v := range Times(Doc(a)) {
		d[k] = v
	}
	return d
}

// factEnds fills a fact document's ends (the entities after merge redirects) and returns their ids and the
// subject's name.
func factEnds(d Doc, a store.Row, s, ob map[string]any) ([]string, string) {
	d["subject_id"], d["object_id"], d["subject_name"], d["object_name"] = a["subject_id"], a["object_id"], nil, nil
	d["subject_class"], d["object_class"] = nil, nil
	var ends []string
	name := ""
	if s != nil {
		d["subject_id"], d["subject_name"], d["subject_class"] = s["id"], s["name"], s["class_id"]
		ends, name = append(ends, str(s["id"])), str(s["name"])
	}
	if ob != nil {
		d["object_id"], d["object_name"], d["object_class"] = ob["id"], ob["name"], ob["class_id"]
		ends = append(ends, str(ob["id"]))
	}
	if len(ends) == 0 {
		ends = []string{store.Str(a, "subject_id")}
	}
	return ends, name
}

// entities projects entity rows.
func (p *Projector) entities(ctx context.Context, ids []string) ([]Doc, error) {
	rows, err := p.X.K.Rows(ctx, knowledge.Entities, store.Query{Where: idFilter("id", ids),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	c, err := p.X.Load(ctx)
	if err != nil {
		return nil, err
	}
	st, err := p.entityStats(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Doc, 0, len(rows))
	for _, e := range rows {
		out = append(out, entityDoc(c, e, st))
	}
	return out, nil
}

// entityStats are the per-entity counts an entity document carries.
type entityStats struct {
	facts     map[string]int
	nbrs      map[string]map[string]bool
	docs      map[string]map[string]bool
	summaries map[string]store.Row
}

// entityStats counts live facts, distinct linked neighbours and documents per entity, and reads current summaries.
func (p *Projector) entityStats(ctx context.Context) (*entityStats, error) {
	st := &entityStats{facts: map[string]int{}, nbrs: map[string]map[string]bool{}, docs: map[string]map[string]bool{},
		summaries: map[string]store.Row{}}
	facts, err := p.X.K.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.In("status", "committed", "pending")})
	if err != nil {
		return nil, err
	}
	add := func(a, b string) {
		if st.nbrs[a] == nil {
			st.nbrs[a] = map[string]bool{}
		}
		st.nbrs[a][b] = true
	}
	for _, a := range facts {
		s, o := store.Str(a, "subject_id"), store.Str(a, "object_id")
		st.facts[s]++
		if o != "" {
			st.facts[o]++
			if s != o {
				add(s, o)
				add(o, s)
			}
		}
	}
	ms, err := p.X.K.Rows(ctx, knowledge.Mentions, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		e := store.Str(m, "entity_id")
		if st.docs[e] == nil {
			st.docs[e] = map[string]bool{}
		}
		st.docs[e][store.Str(m, "doc_id")] = true
	}
	sums, err := p.X.K.Rows(ctx, knowledge.EntitySummaries, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range sums {
		if s["current"] == nil || store.Bool(s, "current") {
			st.summaries[store.Str(s, "entity_id")] = s
		}
	}
	return st, nil
}

// entityDoc projects one entity row.
func entityDoc(c *Ctx, e store.Row, st *entityStats) Doc {
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	aliases := store.Strings(e, "aliases")
	if aliases == nil {
		aliases = []string{}
	}
	var label any
	if cl, ok := c.O.Class(cid); ok {
		label = cl.Label
	}
	d := Doc{"id": id, "name": e["name"], "aliases": aliases, "norm": e["norm"], "class_id": e["class_id"],
		"class_path": classPath(c.O, cid), "class_label": label, "status": e["status"], "merged_into": e["merged_into"],
		"review": TagOf(e, c.Tags), "locked": store.Bool(e, "locked"), "origin": e["origin"], "facts": st.facts[id],
		"documents": len(st.docs[id]), "degree": len(st.nbrs[id]), "summary": nil, "proof_count": nil,
		"created_at": nullable(ISO(e["created_at"]))}
	if sm, ok := st.summaries[id]; ok {
		d["summary"], d["proof_count"] = sm["text"], sm["proof_count"]
	}
	for k, v := range Times(Doc(e)) {
		d[k] = v
	}
	return d
}

// documents projects source documents.
func (p *Projector) documents(ctx context.Context, ids []string) ([]Doc, error) {
	if p.X.Sources == nil {
		return nil, nil
	}
	all, err := p.X.Sources.Documents(ctx)
	if err != nil {
		return nil, err
	}
	want := setOf(ids)
	nf, ne, err := p.docCounts(ctx)
	if err != nil {
		return nil, err
	}
	var out []Doc
	for _, d := range all {
		if ids != nil && !want[d.ID] {
			continue
		}
		title := d.Title
		if title == "" {
			title = d.SourceRef
		}
		doc := Doc{"id": d.ID, "title": title, "body": d.Body, "source_type": d.SourceType, "source_ref": d.SourceRef,
			"revision": d.Revision, "status": d.Status, "date": nullable(d.Date), "facts": len(nf[d.ID]),
			"entities": len(ne[d.ID]), "length": len([]rune(d.Body)), "created_at": nullable(ISO(d.CreatedAt))}
		for k, v := range Times(Doc{"created_at": d.CreatedAt}) {
			doc[k] = v
		}
		out = append(out, doc)
	}
	return out, nil
}

// docCounts counts the distinct facts with evidence in, and the distinct entities mentioned in, each document.
func (p *Projector) docCounts(ctx context.Context) (map[string]map[string]bool, map[string]map[string]bool, error) {
	nf, ne := map[string]map[string]bool{}, map[string]map[string]bool{}
	put := func(m map[string]map[string]bool, k, v string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	evs, err := p.X.K.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion")})
	if err != nil {
		return nil, nil, err
	}
	for _, e := range evs {
		put(nf, store.Str(e, "doc_id"), store.Str(e, "target_id"))
	}
	ms, err := p.X.K.Rows(ctx, knowledge.Mentions, store.Query{})
	if err != nil {
		return nil, nil, err
	}
	for _, m := range ms {
		put(ne, store.Str(m, "doc_id"), store.Str(m, "entity_id"))
	}
	return nf, ne, nil
}

// chunks projects passages; a passage whose document is gone goes with it.
func (p *Projector) chunks(ctx context.Context, ids []string) ([]Doc, error) {
	if p.X.Sources == nil {
		return nil, nil
	}
	all, err := p.X.Sources.Chunks(ctx)
	if err != nil {
		return nil, err
	}
	docs, err := titles(ctx, p.X.Sources)
	if err != nil {
		return nil, err
	}
	want := setOf(ids)
	var out []Doc
	for _, ch := range all {
		d, ok := docs[ch.DocID]
		if (ids != nil && !want[ch.ID]) || !ok {
			continue
		}
		doc := Doc{"id": ch.ID, "doc_id": ch.DocID, "idx": ch.Idx, "start": ch.Start, "end": ch.End, "text": ch.Text,
			"title": d.Title, "source_type": d.SourceType, "status": d.Status, "created_at": nullable(ISO(d.CreatedAt))}
		for k, v := range Times(Doc{"created_at": d.CreatedAt}) {
			doc[k] = v
		}
		out = append(out, doc)
	}
	return out, nil
}

// schema projects the ontology's classes and properties.
func (p *Projector) schema(ctx context.Context, ids []string) ([]Doc, error) {
	o, err := p.X.Registry.Schema(ctx)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	if p.X.Review != nil {
		if tags, err = p.X.Review.Tags(ctx); err != nil {
			return nil, err
		}
	}
	want := setOf(ids)
	var out []Doc
	for _, c := range o.Classes() {
		if ids == nil || want[c.ID] {
			d := schemaDoc("class", c.ID, c.Label, c.Definition, c.Aliases, c.Status, c.Origin, c.Locked, tags)
			d["parent"], d["class_path"], d["hint"] = nullable(c.Parent), classPath(o, c.ID), c.Definition
			out = append(out, d)
		}
	}
	for _, pr := range o.Properties() {
		if ids == nil || want[pr.ID] {
			d := schemaDoc("property", pr.ID, pr.Label, pr.Definition, pr.Aliases, pr.Status, pr.Origin, pr.Locked,
				tags)
			dom, rng := "", pr.Range
			if c, ok := o.Class(pr.Domain); ok {
				dom = c.Label
			}
			if c, ok := o.Class(pr.Range); ok {
				rng = c.Label
			}
			d["domain"], d["range"], d["prop_kind"], d["cardinality"] = pr.Domain, pr.Range, pr.Kind, pr.Cardinality
			d["hint"] = dom + " to " + rng
			out = append(out, d)
		}
	}
	return out, nil
}

// schemaDoc is the part of a schema document classes and properties share.
func schemaDoc(kind, id, label, def string, aliases []string, status, origin string, locked bool,
	tags map[string]string) Doc {
	review := tags[id]
	if review == "" {
		review = "UNREVIEWED"
		if origin == "human" || origin == "seed" {
			review = "REVIEWED"
		}
	}
	if aliases == nil {
		aliases = []string{}
	}
	d := Doc{"id": id, "kind": kind, "label": label, "aliases": aliases, "definition": def,
		"active": status == "accepted", "locked": locked, "origin": origin, "review": review}
	for k, v := range Times(Doc{}) {
		d[k] = v
	}
	return d
}

// vectors embeds the documents of a kind that has vectors.
func (p *Projector) vectors(ctx context.Context, kind string, docs []Doc) error {
	if p.Embedder == nil || len(docs) == 0 || !hasVector(kind) {
		return nil
	}
	texts := make([]string, len(docs))
	for i, d := range docs {
		texts[i] = vectorText(kind, d)
	}
	vs, err := p.Embedder.Embed(ctx, texts)
	if err != nil {
		return err
	}
	for i, d := range docs {
		if i < len(vs) {
			d["vector"] = vs[i]
		}
	}
	return nil
}

// hasVector tells whether a kind is ranked by vectors too.
func hasVector(kind string) bool {
	return kind == "entities" || kind == "facts" || kind == "chunks" || kind == "schema"
}

// vectorText is the text a document's vector is made from.
func vectorText(kind string, d Doc) string {
	switch kind {
	case "facts":
		q := d.Strings("quotes")
		return strings.Join(append([]string{d.Str("text")}, q[:min(2, len(q))]...), " ")
	case "entities":
		return strings.Join(append([]string{d.Str("name")}, d.Strings("aliases")...), " ")
	case "chunks":
		return d.Str("text")
	}
	return joinNonEmpty(append(append([]string{d.Str("label")}, d.Strings("aliases")...), d.Str("definition")), " ")
}

// Affected names the documents to rebuild after a row of a table changed; before is the old row when known.
func (p *Projector) Affected(ctx context.Context, table string, row, before map[string]any) (map[string]map[string]bool,
	error) {
	out := map[string]map[string]bool{}
	add := func(kind string, ids ...any) {
		for _, i := range ids {
			if s, ok := i.(string); ok && s != "" {
				if out[kind] == nil {
					out[kind] = map[string]bool{}
				}
				out[kind][s] = true
			}
		}
	}
	for _, r := range []map[string]any{row, before} {
		if r != nil {
			affectedOne(table, r, add)
		}
	}
	return out, p.ripple(ctx, table, row, add)
}

// affectedOne is the direct part of the dependency map for one row.
func affectedOne(table string, r map[string]any, add func(string, ...any)) {
	switch table {
	case "assertions":
		add("facts", r["id"])
		add("entities", r["subject_id"], r["object_id"])
	case "entities":
		add("entities", r["id"], r["merged_into"])
	case "evidence":
		if tk, ok := r["target_kind"].(string); !ok || tk == "assertion" {
			add("facts", r["target_id"])
		}
		add("documents", r["doc_id"])
	case "mentions":
		add("entities", r["entity_id"])
		add("documents", r["doc_id"])
	case "review_tags":
		kind := map[string]string{"assertion": "facts", "fact": "facts", "entity": "entities"}[str(r["target_kind"])]
		if kind == "" {
			kind = "schema"
		}
		add(kind, r["target_id"])
	case "review_items":
		add("facts", r["target_id"])
	case "documents":
		add("documents", r["id"])
	case "chunks":
		add("chunks", r["id"])
	case "entity_summaries":
		add("entities", r["entity_id"])
	case "fact_links":
		add("facts", r["a_id"], r["b_id"])
	case "class", "property":
		add("schema", r["id"])
	}
}

// ripple adds what a change reaches beyond its own row: an entity's facts carry its name and class, a document's
// passages go with it.
func (p *Projector) ripple(ctx context.Context, table string, row map[string]any, add func(string, ...any)) error {
	id := str(row["id"])
	if table == "entities" && id != "" {
		rows, err := p.X.K.RawRows(ctx, knowledge.Assertions, store.Query{Where: expr.Or(expr.Eq("subject_id", id),
			expr.Eq("object_id", id)), Cols: []string{"id"}, Limit: 50000})
		if err != nil {
			return err
		}
		for _, r := range rows {
			add("facts", r["id"])
		}
	}
	if table == "documents" && id != "" && p.X.Sources != nil {
		chunks, err := p.X.Sources.Chunks(ctx)
		if err != nil {
			return err
		}
		for _, c := range chunks {
			if c.DocID == id {
				add("chunks", c.ID)
			}
		}
	}
	return nil
}

// setOf makes a set of strings.
func setOf(xs []string) map[string]bool {
	out := make(map[string]bool, len(xs))
	for _, x := range xs {
		out[x] = true
	}
	return out
}

// keys lists a set's members in order.
func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// sortedSet is the sorted distinct members of a list.
func sortedSet(xs []string) []string {
	return keys(setOf(xs))
}

// joinNonEmpty joins the non-empty strings.
func joinNonEmpty(xs []string, sep string) string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return strings.Join(out, sep)
}
