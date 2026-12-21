// The registry's ABox port and instance exports over the knowledge domain: check_abox (domain, range, datatype,
// enum, cardinality, disjointness, identity, provenance and rejected facts), kb_graph (the instance graph SHACL runs
// over) and the instances and instances-jsonld formats, as ontosvc/validate.py and ontosvc/export.py make them.

package gateway

import (
	"context"
	"fmt"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// abox implements registry.ABox over the knowledge domain.
type abox struct {
	d *Domains
}

var _ registry.ABox = (*abox)(nil)

// aboxData is what the checks read.
type aboxData struct {
	ents  map[string]store.Row
	order []string
	facts []store.Row
	evs   map[string][]store.Row
	docs  map[string]store.Row
	items map[string][]knowledge.Item
}

// load reads the active entities, committed facts, their evidence, the documents and the review items.
func (a *abox) load(ctx context.Context) (*aboxData, error) {
	k, err := a.d.K(ctx)
	if err != nil {
		return nil, err
	}
	out := &aboxData{ents: map[string]store.Row{}, evs: map[string][]store.Row{}, docs: map[string]store.Row{},
		items: map[string][]knowledge.Item{}}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		out.ents[store.Str(e, "id")] = e
		out.order = append(out.order, store.Str(e, "id"))
	}
	if out.facts, err = k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status",
		"committed")}); err != nil {
		return nil, err
	}
	if err := a.loadRest(ctx, k, out); err != nil {
		return nil, err
	}
	return out, nil
}

// loadRest reads the evidence, the documents and the review items.
func (a *abox) loadRest(ctx context.Context, k *knowledge.Knowledge, out *aboxData) error {
	evs, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion")})
	if err != nil {
		return err
	}
	for _, e := range evs {
		out.evs[store.Str(e, "target_id")] = append(out.evs[store.Str(e, "target_id")], e)
	}
	g, err := a.d.G(ctx)
	if err != nil {
		return err
	}
	docs, err := g.Store().Rows(ctx, ingest.Documents, store.Query{})
	if err != nil {
		return err
	}
	for _, d := range docs {
		out.docs[store.Str(d, "id")] = d
	}
	items, err := k.Review().Items(ctx, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		out.items[it.TargetID] = append(out.items[it.TargetID], it)
	}
	return nil
}

// violation makes one finding.
func violation(check, target, detail string) registry.Violation {
	return registry.Violation{Check: check, Target: target, Detail: detail}
}

// CheckABox checks the committed facts against the ontology.
func (a *abox) CheckABox(ctx context.Context, o *registry.Ontology) ([]registry.Violation, error) {
	data, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	var v []registry.Violation
	for _, id := range data.order {
		v = append(v, entityChecks(o, data.ents[id])...)
	}
	current := map[[2]string]map[string]bool{}
	var keys [][2]string
	for _, f := range data.facts {
		v = append(v, factChecks(ctx, o, data, f, current, &keys)...)
	}
	for _, key := range keys {
		p := o.Get(key[1]).(*registry.PropertyDef)
		if p.Cardinality == "one" && len(current[key]) > 1 {
			v = append(v, violation("cardinality", key[0], fmt.Sprintf("%d current values for functional %s",
				len(current[key]), p.Label)))
		}
	}
	return append(v, identityChecks(o, data)...), nil
}

// entityChecks checks one entity's class.
func entityChecks(o *registry.Ontology, e store.Row) []registry.Violation {
	cid := o.Resolve(store.Str(e, "class_id"))
	c, ok := o.Get(cid).(*registry.ClassDef)
	if !ok || c == nil || c.Status != "accepted" {
		return []registry.Violation{violation("tbox_refs", store.Str(e, "id"),
			fmt.Sprintf("entity %s has no active class", store.Str(e, "name")))}
	}
	chain := append([]string{cid}, o.Ancestors(cid)...)
	var out []registry.Violation
	for _, x := range chain {
		xc, _ := o.Get(x).(*registry.ClassDef)
		if xc != nil && anyIn(xc.DisjointWith, chain) {
			out = append(out, violation("disjoint", store.Str(e, "id"),
				store.Str(e, "name")+" is typed with disjoint classes"))
		}
	}
	return out
}

// anyIn tells whether any of xs is in set.
func anyIn(xs, set []string) bool {
	for _, x := range xs {
		for _, y := range set {
			if x == y {
				return true
			}
		}
	}
	return false
}

// activeProperty returns the accepted property a fact names.
func activeProperty(o *registry.Ontology, id string) *registry.PropertyDef {
	p, ok := o.Get(o.Resolve(id)).(*registry.PropertyDef)
	if !ok || p == nil || p.Status != "accepted" {
		return nil
	}
	return p
}

// factChecks checks one committed fact and notes its current value.
func factChecks(ctx context.Context, o *registry.Ontology, data *aboxData, f store.Row,
	current map[[2]string]map[string]bool, keys *[][2]string) []registry.Violation {
	id := store.Str(f, "id")
	p := activeProperty(o, store.Str(f, "property_id"))
	s, ok := data.ents[store.Str(f, "subject_id")]
	if p == nil || !ok {
		return []registry.Violation{violation("tbox_refs", id, "assertion references a missing property or entity")}
	}
	var v []registry.Violation
	if !o.IsA(o.Resolve(store.Str(s, "class_id")), p.Domain) {
		v = append(v, violation("domain", id, fmt.Sprintf("%s is not in the domain of %s", store.Str(s, "name"),
			p.Label)))
	}
	v = append(v, valueChecks(o, data, f, p)...)
	if store.Str(f, "assertion_status") == "asserted" && store.Holds(ctx, f, "") &&
		store.Str(f, "valid_from") <= bitemporal.Today() {
		key := [2]string{store.Str(f, "subject_id"), p.ID}
		if current[key] == nil {
			current[key] = map[string]bool{}
			*keys = append(*keys, key)
		}
		val := store.Str(f, "object_id")
		if val == "" {
			val = store.Str(f, "value_norm")
		}
		current[key][val] = true
	}
	return append(v, provenanceChecks(data, f)...)
}

// valueChecks checks a fact's object or value against the property's range.
func valueChecks(o *registry.Ontology, data *aboxData, f store.Row, p *registry.PropertyDef) []registry.Violation {
	id := store.Str(f, "id")
	if p.Kind == "object" {
		ob, ok := data.ents[store.Str(f, "object_id")]
		if !ok || !o.IsA(o.Resolve(store.Str(ob, "class_id")), p.Range) {
			lab := p.Range
			if c, ok := o.Get(p.Range).(*registry.ClassDef); ok && c != nil {
				lab = c.Label
			}
			return []registry.Violation{violation("range", id, fmt.Sprintf("object of %s is not a %s", p.Label, lab))}
		}
		return nil
	}
	var v []registry.Violation
	want := p.Range
	if want == "string" {
		want = ""
	}
	dtype, _ := knowledge.Normalize(f["value"], want)
	if p.Range != "string" && !knowledge.Compatible(p.Range, dtype) {
		v = append(v, violation("datatype", id, fmt.Sprintf("%s: %s is not %s", p.Label, pyRepr(f["value"]), p.Range)))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !contains(p.EnumValues, store.Str(f, "value_norm")) {
		v = append(v, violation("enum", id, fmt.Sprintf("%s: %s not allowed", p.Label,
			pyRepr(store.Str(f, "value_norm")))))
	}
	return v
}

// provenanceChecks checks a fact's evidence and that no rejected fact is committed.
func provenanceChecks(data *aboxData, f store.Row) []registry.Violation {
	id := store.Str(f, "id")
	evs := data.evs[id]
	var v []registry.Violation
	if len(evs) == 0 {
		v = append(v, violation("provenance", id, "no evidence span"))
	}
	for _, e := range evs {
		d, ok := data.docs[store.Str(e, "doc_id")]
		body := []rune(store.Str(d, "body"))
		s, en := int(store.Int(e, "start")), int(store.Int(e, "end"))
		if !ok || s < 0 || en > len(body) || s > en || string(body[s:en]) != store.Str(e, "quote") {
			v = append(v, violation("provenance", id, "evidence span does not resolve to its quote"))
		}
	}
	if locked, ok := f["locked"].(bool); ok && !locked {
		for _, it := range data.items[id] {
			if it.Status == "rejected" {
				v = append(v, violation("human_locks", id, "a fact rejected by a reviewer is committed"))
				break
			}
		}
	}
	return v
}

// identityChecks finds two entities that share a declared key value.
func identityChecks(o *registry.Ontology, data *aboxData) []registry.Violation {
	var v []registry.Violation
	for _, c := range o.ActiveClasses() {
		if c.Key == nil || *c.Key == "" {
			continue
		}
		seen := map[string]string{}
		for _, f := range data.facts {
			sid := store.Str(f, "subject_id")
			if store.Str(f, "property_id") != *c.Key || store.Str(f, "assertion_status") != "asserted" {
				continue
			}
			if _, ok := data.ents[sid]; !ok {
				continue
			}
			vn := store.Str(f, "value_norm")
			if other, ok := seen[vn]; !ok {
				seen[vn] = sid
			} else if other != sid {
				v = append(v, violation("identity", sid, fmt.Sprintf("key %s shared with %s", vn, other)))
			}
		}
	}
	return v
}

// contains tells whether xs holds x.
func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// pyRepr writes a value as Python's repr does for the strings and numbers a fact carries.
func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return "'" + x + "'"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}

// Graph is kb_graph: committed, asserted facts that hold now, with every entity typed with its class and all its
// ancestors.
func (a *abox) Graph(ctx context.Context, o *registry.Ontology) (*rdf.Graph, error) {
	data, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	g := registry.Bind(rdf.NewGraph())
	typ, lab := rdf.I(rdf.RDF+"type"), rdf.I(rdf.RDFS+"label")
	for _, id := range data.order {
		e := data.ents[id]
		cid := o.Resolve(store.Str(e, "class_id"))
		if c, ok := o.Get(cid).(*registry.ClassDef); !ok || c == nil {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			g.Add(rdf.I(rdf.RES+id), typ, registry.IRI(c))
		}
		g.Add(rdf.I(rdf.RES+id), lab, rdf.L(store.Str(e, "name")))
	}
	for _, f := range data.facts {
		addFact(ctx, g, o, data, f)
	}
	return g, nil
}

// addFact adds one fact to the instance graph when it is asserted, holds now and names live terms.
func addFact(ctx context.Context, g *rdf.Graph, o *registry.Ontology, data *aboxData, f store.Row) {
	if store.Str(f, "assertion_status") != "asserted" || !store.Holds(ctx, f, "") {
		return
	}
	p := activeProperty(o, store.Str(f, "property_id"))
	sid := store.Str(f, "subject_id")
	if _, ok := data.ents[sid]; p == nil || !ok {
		return
	}
	if p.Kind == "object" {
		if _, ok := data.ents[store.Str(f, "object_id")]; ok {
			g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), rdf.I(rdf.RES+store.Str(f, "object_id")))
		}
		return
	}
	g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), literalOf(p.Range, store.Str(f, "value_norm")))
}

// literalOf types a normalised value by the property's range.
func literalOf(rng, v string) rdf.Term {
	switch rng {
	case "integer":
		if n, err := strconv.Atoi(v); err == nil {
			return rdf.Int(n)
		}
	case "number":
		return rdf.Typed(v, rdf.XSD+"decimal")
	case "date":
		return rdf.Typed(v, rdf.XSD+"date")
	case "boolean":
		return rdf.Typed(v, rdf.XSD+"boolean")
	}
	return rdf.L(v)
}

// instances is the export extras behind alignment: the instance formats.
type instances struct {
	d *Domains
}

var _ registry.Extras = (*instances)(nil)

// ReviewTags returns the review tags of classes and properties.
func (x *instances) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	return review.RegistryExtras{Review: x.d.Review}.ReviewTags(ctx)
}

// AddMappings writes nothing: alignment writes the mappings.
func (x *instances) AddMappings(context.Context, *rdf.Graph, *registry.Ontology, string) error {
	return nil
}

// ExportData writes the instance graph restated in standard terms, as Turtle or JSON-LD.
func (x *instances) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	withReview bool) (string, string, error) {
	kb, err := (&abox{d: x.d}).Graph(ctx, o)
	if err != nil {
		return "", "", err
	}
	rows, err := x.mappings(ctx, mappings)
	if err != nil {
		return "", "", err
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return "", "", err
	}
	g := align.Restate(kb, reg, rows)
	if withReview {
		if err := x.review(ctx, g); err != nil {
			return "", "", err
		}
	}
	if format == "instances" {
		t := g.Turtle()
		if t == "" {
			t = "\n"
		}
		return t, "text/turtle", nil
	}
	s, err := JSONLD(g)
	return s, "application/ld+json", err
}

// mappings reads the mapping rows an export carries.
func (x *instances) mappings(ctx context.Context, mappings string) ([]align.Mapping, error) {
	if mappings == "none" {
		return nil, nil
	}
	a, err := x.d.Aligner.For(ctx, scoped(ctx))
	if err != nil {
		return nil, err
	}
	if mappings == "all" {
		return a.Mappings(ctx, "accepted", "suggested")
	}
	return a.Mappings(ctx, "accepted")
}

// review says on every entity of the graph what review state it is in (instance_review).
func (x *instances) review(ctx context.Context, g *rdf.Graph) error {
	k, err := x.d.K(ctx)
	if err != nil {
		return err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return err
	}
	tags, err := x.tags(ctx)
	if err != nil {
		return err
	}
	typ := rdf.I(rdf.RDF + "type")
	annotate(g, ents, tags, func(id string) (rdf.Term, bool) {
		u := rdf.I(rdf.RES + id)
		return u, len(g.Objects(u, typ)) > 0
	})
	return nil
}

// tags reads the review tag rows by their target.
func (x *instances) tags(ctx context.Context) (map[string]store.Row, error) {
	r, err := x.d.R(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{})
	if err != nil {
		return nil, err
	}
	tags := map[string]store.Row{}
	for _, t := range rows {
		tags[store.Str(t, "target_id")] = t
	}
	return tags, nil
}

// annotate writes the review state of every row (an entity or a fact) that node finds in the graph.
func annotate(g *rdf.Graph, rows []store.Row, tags map[string]store.Row, node func(id string) (rdf.Term, bool)) {
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	first := true
	for _, e := range rows {
		u, ok := node(store.Str(e, "id"))
		if !ok {
			continue
		}
		if first {
			registry.ReviewVocabulary(g)
			first = false
		}
		t, ok := tags[store.Str(e, "id")]
		tag := registry.TagOf(store.Str(e, "id"), store.Str(e, "origin"), store.Str(e, "status"), nil)
		if ok {
			tag = store.Str(t, "tag")
		}
		g.Add(u, rev("status"), rev(tag))
		if ok && store.Str(t, "by") != "" {
			g.Add(u, rev("reviewedBy"), rdf.L(store.Str(t, "by")))
		}
		if ok && store.Str(t, "at") != "" {
			g.Add(u, rev("reviewedAt"), rdf.DateTime(store.Str(t, "at")))
		}
	}
}
