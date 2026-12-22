// An index of labels, so that adding a class or a property looks at the few elements that may share its label
// instead of all of them.

package registry

import "slices"

// labelIndex maps a normalised label to the ids of the elements that have, or once had, a label like it. Entries
// are never taken out, so whoever looks one up checks that the element still has the label.
type labelIndex struct {
	classes, properties map[string][]string
}

// add records the label an element has now.
func (x *labelIndex) add(n string, el Element) {
	m := x.properties
	if el.isClass() {
		m = x.classes
	}
	if id := *el.common().ID; !slices.Contains(m[n], id) {
		m[n] = append(m[n], id)
	}
}

// index returns the label index, building it the first time. Like norm, it is for an ontology being edited.
func (o *Ontology) index() *labelIndex {
	if o.labels == nil {
		o.labels = &labelIndex{classes: map[string][]string{}, properties: map[string][]string{}}
		for _, c := range o.ClassList() {
			o.labels.add(o.norm(c.Label), c)
		}
		for _, p := range o.PropertyList() {
			o.labels.add(o.norm(p.Label), p)
		}
	}
	return o.labels
}

// labelled keeps the index, when there is one, up to date with an element's new label.
func (o *Ontology) labelled(el Element) {
	if o.labels != nil {
		o.labels.add(o.norm(*el.common().Label), el)
	}
}

// classLabelled returns the active class whose label normalises like label, other than skip, and nil when there is
// none. Of several it is the first by label, then by age.
func (o *Ontology) classLabelled(label, skip string) *ClassDef {
	n := o.norm(label)
	var best *ClassDef
	for _, id := range o.index().classes[n] {
		c, ok := o.Classes[id]
		if !ok || id == skip || c.Status != "accepted" || o.norm(c.Label) != n {
			continue
		}
		if best == nil || c.Label < best.Label ||
			c.Label == best.Label && slices.Index(o.classOrder, id) < slices.Index(o.classOrder, best.ID) {
			best = c
		}
	}
	return best
}

// hasProperty tells whether a class has an active property of a kind whose label normalises like label.
func (o *Ontology) hasProperty(label, kind, domain string) bool {
	n := o.norm(label)
	return slices.ContainsFunc(o.index().properties[n], func(id string) bool {
		p, ok := o.Properties[id]
		return ok && p.Status == "accepted" && p.Kind == kind && p.Domain == domain && o.norm(p.Label) == n
	})
}
