// The ontology as search and ask read it: classes and properties with their labels, aliases and definitions, the
// class tree and the same ordering rules as Python's ontology (active elements sorted by label). The registry domain
// supplies it through the Registry port; StaticRegistry serves tests and a process without the registry.

package search

import (
	"context"
	"slices"
	"sort"
)

// Class is one ontology class.
type Class struct {
	ID         string
	Label      string
	Definition string
	Aliases    []string
	Parent     string
	Status     string
	Origin     string
	Locked     bool
	MergedInto string
}

// Property is one ontology property.
type Property struct {
	ID          string
	Label       string
	Definition  string
	Aliases     []string
	Kind        string
	Domain      string
	Range       string
	Cardinality string
	Status      string
	Origin      string
	Locked      bool
	MergedInto  string
}

// Schema is one version of the ontology, in the order its elements were made.
type Schema struct {
	classes map[string]Class
	props   map[string]Property
	corder  []string
	porder  []string
	version string
}

// NewSchema builds a schema; status defaults to accepted and cardinality to many.
func NewSchema(version string, classes []Class, props []Property) *Schema {
	s := &Schema{classes: map[string]Class{}, props: map[string]Property{}, version: version}
	for _, c := range classes {
		if c.Status == "" {
			c.Status = "accepted"
		}
		if _, ok := s.classes[c.ID]; !ok {
			s.corder = append(s.corder, c.ID)
		}
		s.classes[c.ID] = c
	}
	for _, p := range props {
		if p.Status == "" {
			p.Status = "accepted"
		}
		if p.Cardinality == "" {
			p.Cardinality = "many"
		}
		if _, ok := s.props[p.ID]; !ok {
			s.porder = append(s.porder, p.ID)
		}
		s.props[p.ID] = p
	}
	return s
}

// Version is the ontology's semantic version.
func (s *Schema) Version() string {
	return s.version
}

// Class looks up a class.
func (s *Schema) Class(id string) (Class, bool) {
	c, ok := s.classes[id]
	return c, ok
}

// Property looks up a property.
func (s *Schema) Property(id string) (Property, bool) {
	p, ok := s.props[id]
	return p, ok
}

// Classes lists every class in the order they were made.
func (s *Schema) Classes() []Class {
	out := make([]Class, len(s.corder))
	for i, id := range s.corder {
		out[i] = s.classes[id]
	}
	return out
}

// Properties lists every property in the order they were made.
func (s *Schema) Properties() []Property {
	out := make([]Property, len(s.porder))
	for i, id := range s.porder {
		out[i] = s.props[id]
	}
	return out
}

// ActiveClasses lists the accepted classes sorted by label.
func (s *Schema) ActiveClasses() []Class {
	var out []Class
	for _, c := range s.Classes() {
		if c.Status == "accepted" {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// ActiveProperties lists the accepted properties of a kind (any kind when empty) sorted by label.
func (s *Schema) ActiveProperties(kind string) []Property {
	var out []Property
	for _, p := range s.Properties() {
		if p.Status == "accepted" && (kind == "" || p.Kind == kind) {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// Ancestors lists the parents of a class, nearest first.
func (s *Schema) Ancestors(id string) []string {
	var out []string
	seen := map[string]bool{id: true}
	cur, ok := s.classes[id]
	for ok && cur.Parent != "" && !seen[cur.Parent] {
		out = append(out, cur.Parent)
		seen[cur.Parent] = true
		cur, ok = s.classes[cur.Parent]
	}
	return out
}

// Descendants lists every active class below one.
func (s *Schema) Descendants(id string) []string {
	active := s.ActiveClasses()
	var out []string
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range active {
			if c.Parent == cur && !slices.Contains(out, c.ID) {
				out = append(out, c.ID)
				stack = append(stack, c.ID)
			}
		}
	}
	return out
}

// IsA tells whether a class is the ancestor or below it.
func (s *Schema) IsA(class, ancestor string) bool {
	return class != "" && ancestor != "" && (class == ancestor || slices.Contains(s.Ancestors(class), ancestor))
}

// Resolve follows merge redirects to the surviving element id.
func (s *Schema) Resolve(id string) string {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		next := ""
		if c, ok := s.classes[id]; ok {
			next = c.MergedInto
		} else if p, ok := s.props[id]; ok {
			next = p.MergedInto
		}
		if next == "" {
			return id
		}
		id = next
	}
	return id
}

// Label is the label of a class or property, else the id itself.
func (s *Schema) Label(id string) string {
	if c, ok := s.classes[id]; ok {
		return c.Label
	}
	if p, ok := s.props[id]; ok {
		return p.Label
	}
	return id
}

// Registry gives the ontology as of the context's point of view (the registry domain implements it).
type Registry interface {
	Schema(ctx context.Context) (*Schema, error)
}

// StaticRegistry is a registry with one fixed schema.
type StaticRegistry struct {
	S *Schema
}

// Schema returns the fixed schema.
func (r StaticRegistry) Schema(context.Context) (*Schema, error) {
	if r.S == nil {
		return NewSchema("0.0.0", nil, nil), nil
	}
	return r.S, nil
}
