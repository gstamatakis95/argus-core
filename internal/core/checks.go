// The registry's ABox port over the knowledge domain: domain, range, datatype, enum, cardinality, disjointness,
// identity, provenance and rejected facts.

package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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
	docs  map[string]documents.Document
	items map[string][]knowledge.Item
}

// load reads the active entities, committed facts, their evidence, the documents and the review items.
func (a *abox) load(ctx context.Context) (*aboxData, error) {
	k, err := a.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	out := &aboxData{ents: map[string]store.Row{}, evs: map[string][]store.Row{}, docs: map[string]documents.Document{},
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
	docs, err := a.d.Docs.List(ctx, documents.Query{Body: true})
	if err != nil {
		return err
	}
	for _, d := range docs {
		out.docs[d.ID] = d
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
		if slices.Contains(set, x) {
			return true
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
		v = append(v, violation("datatype", id, fmt.Sprintf("%s: %s is not %s", p.Label, loose.Literal(f["value"]),
			p.Range)))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, store.Str(f, "value_norm")) {
		v = append(v, violation("enum", id, fmt.Sprintf("%s: %s not allowed", p.Label,
			loose.Literal(store.Str(f, "value_norm")))))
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
		body := []rune(d.Body)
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
