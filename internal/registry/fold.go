// Folding a log of ops into an ontology, and the element-level diff between two versions.

package registry

import (
	"reflect"
)

// AuthoredOp is one op of a log with the kind of its author.
type AuthoredOp struct {
	Op     Op
	Author string
}

// Fold rebuilds an ontology from authored ops. Version bumps are applied by the store.
func Fold(ops []AuthoredOp) (*Ontology, error) {
	o := New()
	for _, a := range ops {
		if _, err := o.Apply(a.Op, a.Author); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// FieldChange is one changed field of an element.
type FieldChange struct {
	Field string
	From  any
	To    any
}

// Change is a changed or removed element: its id, label and the fields that differ, in field order.
type Change struct {
	ID     string
	Label  string
	Kind   string
	Fields []FieldChange
}

// DiffResult is the element-level diff: elements added (as they are now), removed (retired) and changed.
type DiffResult struct {
	Added   []Element
	Removed []Change
	Changed []Change
}

// JSON returns the diff as the Python diff shapes it.
func (d DiffResult) JSON() map[string]any {
	added := []any{}
	for _, el := range d.Added {
		added = append(added, asMap(el))
	}
	return map[string]any{"added": added, "removed": changesJSON(d.Removed), "changed": changesJSON(d.Changed)}
}

// changesJSON renders changes as {"id", "label", "fields": {f: {"from", "to"}}}.
func changesJSON(cs []Change) []any {
	out := []any{}
	for _, c := range cs {
		fields := map[string]any{}
		for _, f := range c.Fields {
			fields[f.Field] = map[string]any{"from": f.From, "to": f.To}
		}
		out = append(out, map[string]any{"id": c.ID, "label": c.Label, "fields": fields})
	}
	return out
}

// elementsOf lists the elements of an ontology, classes then properties, with their asdict maps.
func elementsOf(o *Ontology) ([]string, map[string]Element, map[string]map[string]any) {
	var ids []string
	els := map[string]Element{}
	maps := map[string]map[string]any{}
	add := func(id string, el Element) {
		if _, ok := els[id]; !ok {
			ids = append(ids, id)
		}
		els[id], maps[id] = el, asMap(el)
	}
	for _, c := range o.ClassList() {
		add(c.ID, c)
	}
	for _, p := range o.PropertyList() {
		add(p.ID, p)
	}
	return ids, els, maps
}

// Diff compares two versions element by element.
func Diff(a, b *Ontology) DiffResult {
	out := DiffResult{Added: []Element{}, Removed: []Change{}, Changed: []Change{}}
	_, _, da := elementsOf(a)
	ids, els, db := elementsOf(b)
	for _, k := range ids {
		v := db[k]
		before, ok := da[k]
		if !ok {
			out.Added = append(out.Added, els[k])
			continue
		}
		if reflect.DeepEqual(before, v) {
			continue
		}
		order := classFields
		kind := "class"
		if !els[k].isClass() {
			order, kind = propertyFields, "property"
		}
		ch := Change{ID: k, Label: *els[k].common().Label, Kind: kind}
		for _, f := range order {
			if !reflect.DeepEqual(before[f], v[f]) {
				ch.Fields = append(ch.Fields, FieldChange{Field: f, From: before[f], To: v[f]})
			}
		}
		if v["status"] == "deprecated" && before["status"] == "accepted" {
			out.Removed = append(out.Removed, ch)
		} else {
			out.Changed = append(out.Changed, ch)
		}
	}
	return out
}
