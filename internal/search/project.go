// Projection: the denormalised documents search ranks, built from the rows. One builder per kind takes ids (nil for
// all) and returns the documents of the rows that exist. An id that comes back without a document is removed from the
// index. The same builders serve the full build and the refresh that follows the version log, so a document has one
// definition. Rows are read through the stores, so a projection made under a view is of that point. Affected is the
// dependency map: which documents one changed row touches.

package search

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// Kinds are the read models of the knowledge layer, in build order. Those of documents belong to the document store.
var Kinds = port.KnowledgeKinds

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
func factDoc(g *Lookups, a store.Row, evidence []factview.Evidence) Doc {
	f := g.Fact(a)
	path := func(e *factview.Entity) []string {
		if e == nil {
			return []string{}
		}
		return classPath(g.Schema, e.ClassID)
	}
	sp, op := path(f.Subject), path(f.Object)
	d := Doc{"id": f.ID, "property_id": f.Property.ID, "property_label": f.Property.Label,
		"value_norm": a["value_norm"],
		"stance":     f.AssertionStatus, "confidence": a["confidence"], "state": f.State, "live": f.Live(),
		"review": f.Review, "flagged": f.Flagged, "flagged_open": f.Flagged && f.Review == "UNREVIEWED",
		"origin": a["origin"], "locked": f.Locked, "run_id": a["run_id"],
		"created_at": loose.NilIfBlank(port.ISO(a["created_at"])), "view": store.Normalize(f.Cite(evidence)),
		"text":               index.Join([]string{f.SubjectName(), f.Property.Label, index.Text(f.Says())}, " "),
		"subject_class_path": sp, "object_class_path": op, "classes": sortedSet(slices.Concat(sp, op)),
		"proof_count": len(evidence), "has_source": len(evidence) > 0}
	factEnds(d, a, f)
	quotes, docIDs := []string{}, map[string]bool{}
	if f.Sentence != "" {
		quotes = append(quotes, f.Sentence)
	}
	for _, e := range evidence {
		if e.Quote != "" && len(quotes) < maxQuotes {
			quotes = append(quotes, e.Quote)
		}
		docIDs[e.DocID] = true
	}
	d["quotes"], d["doc_ids"] = quotes, basic.SortedKeys(docIDs)
	maps.Copy(d, index.Times(Doc(a)))
	return d
}

// maxQuotes is how many quotes of a fact are searched.
const maxQuotes = 20

// factEnds fills in the ends of a fact document, the entities after merges, and the link between two of them.
func factEnds(d Doc, a store.Row, f factview.Fact) {
	d["subject_id"], d["object_id"], d["subject_name"], d["object_name"] = a["subject_id"], a["object_id"], nil, nil
	d["subject_class"], d["object_class"], d["link"], d["edge_key"] = nil, nil, false, nil
	var ends []string
	if s := f.Subject; s != nil {
		d["subject_id"], d["subject_name"], d["subject_class"] = s.ID, s.Name, s.ClassID
		ends = append(ends, s.ID)
	}
	if o := f.Object; o != nil {
		d["object_id"], d["object_name"], d["object_class"] = o.ID, o.Name, o.ClassID
		ends = append(ends, o.ID)
	}
	if len(ends) == 0 {
		ends = []string{store.Str(a, "subject_id")}
	}
	d["ends"] = ends
	if f.Subject != nil && f.Object != nil && f.Subject.ID != f.Object.ID {
		d["link"], d["edge_key"] = true, f.Subject.ID+"|"+f.Property.ID+"|"+f.Object.ID
	}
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
	st, err := p.entityStats(ctx, ids)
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

// entityStats counts live facts, distinct linked neighbours and documents of the entities with the ids (every one when
// nil), and reads their current summaries.
func (p *Projector) entityStats(ctx context.Context, ids []string) (*entityStats, error) {
	st := &entityStats{facts: map[string]int{}, nbrs: map[string]map[string]bool{}, docs: map[string]map[string]bool{},
		summaries: map[string]store.Row{}}
	live := expr.In("status", "committed", "pending")
	if ids != nil {
		live = expr.And(live, expr.Or(idFilter("subject_id", ids), idFilter("object_id", ids)))
	}
	facts, err := p.X.K.Rows(ctx, knowledge.Assertions, store.Query{Where: live})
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
	ms, err := p.X.K.Rows(ctx, knowledge.Mentions, store.Query{Where: idFilter("entity_id", ids)})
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
	sums, err := p.X.K.Rows(ctx, knowledge.EntitySummaries, store.Query{Where: idFilter("entity_id", ids)})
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
func entityDoc(g *Lookups, e store.Row, st *entityStats) Doc {
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	aliases := store.Strings(e, "aliases")
	if aliases == nil {
		aliases = []string{}
	}
	d := Doc{"id": id, "name": e["name"], "aliases": aliases, "norm": e["norm"], "class_id": e["class_id"],
		"class_path": classPath(g.Schema, cid), "class_label": loose.NilIfBlank(g.ClassLabel(cid)),
		"status":      e["status"],
		"merged_into": e["merged_into"],
		"review":      g.ReviewTag(e), "locked": store.Bool(e, "locked"), "origin": e["origin"], "facts": st.facts[id],
		"documents": len(st.docs[id]), "degree": len(st.nbrs[id]), "summary": nil, "proof_count": nil,
		"created_at": loose.NilIfBlank(port.ISO(e["created_at"]))}
	if sm, ok := st.summaries[id]; ok {
		d["summary"], d["proof_count"] = sm["text"], sm["proof_count"]
	}
	maps.Copy(d, index.Times(Doc(e)))
	return d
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
	want := basic.SetOf(ids)
	var out []Doc
	for _, c := range o.Classes() {
		if ids == nil || want[c.ID] {
			d := schemaDoc("class", c.ID, c.Label, c.Definition, c.Aliases, c.Status, c.Origin, c.Locked, tags)
			d["parent"], d["class_path"], d["hint"] = loose.NilIfBlank(c.Parent), classPath(o, c.ID), c.Definition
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
	maps.Copy(d, index.Times(Doc{}))
	return d
}

// vectors embeds the documents of a kind that has vectors.
func (p *Projector) vectors(ctx context.Context, kind string, docs []Doc) error {
	if p.Embedder == nil || len(docs) == 0 || !port.HasVector(kind) {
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

// vectorText is the text a document's vector is made from.
func vectorText(kind string, d Doc) string {
	switch kind {
	case "facts":
		q := d.Strings("quotes")
		return strings.Join(append([]string{d.Str("text")}, q[:min(2, len(q))]...), " ")
	case "entities":
		return strings.Join(append([]string{d.Str("name")}, d.Strings("aliases")...), " ")
	}
	return index.Join(append(append([]string{d.Str("label")}, d.Strings("aliases")...), d.Str("definition")), " ")
}

// Affected names the documents to rebuild after a row of a table changed, before is the old row when known.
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
	case "mentions":
		add("entities", r["entity_id"])
	case "review_tags":
		kind := map[string]string{"assertion": "facts", "fact": "facts",
			"entity": "entities"}[loose.String(r["target_kind"])]
		if kind == "" {
			kind = "schema"
		}
		add(kind, r["target_id"])
	case "review_items":
		add("facts", r["target_id"])
	case "entity_summaries":
		add("entities", r["entity_id"])
	case "fact_links":
		add("facts", r["a_id"], r["b_id"])
	case "class", "property":
		add("schema", r["id"])
	}
}

// ripple adds what a change reaches beyond its own row: an entity's facts carry its name and class.
func (p *Projector) ripple(ctx context.Context, table string, row map[string]any, add func(string, ...any)) error {
	id := loose.String(row["id"])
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
	return nil
}

// sortedSet is the sorted distinct members of a list.
func sortedSet(xs []string) []string {
	return basic.SortedKeys(basic.SetOf(xs))
}
