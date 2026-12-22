// One look at the graph for a team call (explore._ctx): the ontology, every entity by id and the review tags, and
// how a fact, an entity or any target reads in a list.

package review

import (
	"context"
	"fmt"
	"strconv"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// LiveFactStates are the states of a fact that is part of the live graph.
var LiveFactStates = []string{"committed", "pending"}

// live tells whether a fact is in a live state.
func live(a store.Row) bool {
	s := store.Str(a, "status")
	return s == "committed" || s == "pending"
}

// view is what a team call reads once.
type view struct {
	o     *registry.Ontology
	ents  map[string]store.Row
	order []string
	tags  map[string]string
}

// look reads the ontology, the entities and the tags. A missing port gives an empty part.
func (r *Review) look(ctx context.Context) (*view, error) {
	v := &view{o: registry.New(), ents: map[string]store.Row{}}
	var err error
	if r.schema != nil {
		if v.o, err = r.schema.Ontology(ctx); err != nil {
			return nil, err
		}
	}
	if r.graph != nil {
		ents, err := r.graph.Entities(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			id := store.Str(e, "id")
			v.ents[id] = e
			v.order = append(v.order, id)
		}
	}
	if v.tags, err = r.Tags(ctx); err != nil {
		return nil, err
	}
	return v, nil
}

// resolve follows an entity id through merges to the entity that stands for it now, nil when there is none.
func (v *view) resolve(eid string) store.Row {
	seen := map[string]bool{}
	for eid != "" && !seen[eid] {
		e, ok := v.ents[eid]
		if !ok {
			return nil
		}
		seen[eid] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e
		}
		eid = store.Str(e, "merged_into")
	}
	return nil
}

// ent is an entity as a list shows it.
func (v *view) ent(e store.Row) map[string]any {
	if e == nil {
		return nil
	}
	cid := store.Str(e, "class_id")
	var cls any
	if c, ok := v.o.Classes[cid]; ok {
		cls = c.Label
	}
	return map[string]any{"id": e["id"], "name": e["name"], "class_id": e["class_id"], "class": cls}
}

// fact is a fact as a list shows it, with up to four pieces of evidence when they are given.
func (v *view) fact(a store.Row, evidence []store.Row) map[string]any {
	pid := store.Str(a, "property_id")
	prop := map[string]any{"id": pid, "label": pid, "kind": nil, "range": nil, "cardinality": nil}
	if p, ok := v.o.Properties[pid]; ok {
		prop = map[string]any{"id": pid, "label": p.Label, "kind": p.Kind, "range": p.Range,
			"cardinality": p.Cardinality}
	}
	var obj map[string]any
	if oid := store.Str(a, "object_id"); oid != "" {
		obj = v.ent(v.resolve(oid))
	}
	value := a["value"]
	if value == nil {
		value = a["value_norm"]
	}
	f := store.Map(a, "features")
	viol := store.List(f, "violations")
	if viol == nil {
		viol = []any{}
	}
	out := map[string]any{"id": a["id"], "subject": v.ent(v.resolve(store.Str(a, "subject_id"))), "object": obj,
		"property": prop, "value": value, "value_norm": a["value_norm"], "assertion_status": a["assertion_status"],
		"confidence": a["confidence"], "state": a["status"], "review": tagOf(a, v.tags),
		"flagged": truthy(f["flagged"]), "violations": viol, "support": f["support"],
		"locked": store.Bool(a, "locked"), "origin": a["origin"], "speaker": a["speaker"],
		"suggested_by": f["suggested_by"],
		"valid_from":   a["valid_from"], "valid_to": a["valid_to"], "created_at": a["created_at"]}
	if evidence != nil {
		out["evidence"] = evidence[:min(4, len(evidence))]
		out["evidence_count"] = len(evidence)
	}
	return out
}

// describe is the label and link of anything a comment, assignment or notification can point at.
func (r *Review) describe(ctx context.Context, v *view, kind, id string) (string, string, error) {
	switch kind {
	case "class", "property":
		if _, l, ok := elementOf(v.o, id); ok {
			return l, "#/ontology/" + id, nil
		}
		return id, "#/ontology/" + id, nil
	case "entity":
		if e := v.resolve(id); e != nil {
			return store.Str(e, "name"), "#/entities/" + store.Str(e, "id"), nil
		}
		return id, "#/entities/" + id, nil
	case "fact":
		return r.describeFact(ctx, v, id)
	case "proposal":
		p, err := r.st.Get(ctx, Proposals, id)
		if err != nil || p == nil {
			return id, "#/proposals/" + id, err
		}
		return store.Str(p, "title"), "#/proposals/" + id, nil
	case "document":
		return id, "#/sources/" + id, nil
	}
	return id, "#/overview", nil
}

// describeFact reads a fact as "subject, property, object".
func (r *Review) describeFact(ctx context.Context, v *view, id string) (string, string, error) {
	link := "#/item/fact/" + id
	if r.graph == nil {
		return "a fact", link, nil
	}
	a, err := r.graph.Fact(ctx, id)
	if err != nil || a == nil {
		return "a fact", link, err
	}
	f := v.fact(a, nil)
	obj := f["value"]
	if o, ok := f["object"].(map[string]any); ok && o != nil {
		obj = o["name"]
	}
	subj := any("?")
	if s, ok := f["subject"].(map[string]any); ok && s != nil {
		subj = s["name"]
	}
	prop, _ := f["property"].(map[string]any)
	return fmt.Sprintf("%v, %v, %v", subj, prop["label"], pyShow(obj)), link, nil
}

// pyShow shows a value as Python's f-string does for the values a fact holds.
func pyShow(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		return pyStrOf(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}
