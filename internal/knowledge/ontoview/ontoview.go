// Package ontoview shows the registry's ontology as the knowledge domain reads it: classes, properties and
// subsumption through its Registry port. A run fixes the ontology it read on the context, so every write of the run
// sees the same version without reading the registry again.
package ontoview

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Source implements knowledge.Registry over the registry domain.
type Source struct {
	Reg *registry.Store
}

var _ knowledge.Registry = Source{}

type fixedKey struct{}

// Fix fixes the ontology the knowledge writes under ctx see.
func Fix(ctx context.Context, o *registry.Ontology) context.Context {
	return context.WithValue(ctx, fixedKey{}, o)
}

// Ontology returns the ontology fixed on the context, else the registry's latest in the context's scope.
func (s Source) Ontology(ctx context.Context) (knowledge.Ontology, error) {
	if o, ok := ctx.Value(fixedKey{}).(*registry.Ontology); ok && o != nil {
		return View{O: o}, nil
	}
	reg := s.Reg
	if sc, ok := scope.From(ctx); ok && sc != reg.St.Scope() {
		st, err := reg.St.For(ctx, sc)
		if err != nil {
			return nil, err
		}
		reg = registry.NewStore(st)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	return View{O: o}, nil
}

// View adapts a registry ontology to knowledge.Ontology.
type View struct {
	O *registry.Ontology
}

// Class returns a class by id.
func (v View) Class(id string) (knowledge.Class, bool) {
	c, ok := v.O.Classes[id]
	if !ok {
		return knowledge.Class{}, false
	}
	return classOf(c), true
}

// Property returns a property by id.
func (v View) Property(id string) (knowledge.Property, bool) {
	p, ok := v.O.Properties[id]
	if !ok {
		return knowledge.Property{}, false
	}
	return propertyOf(p), true
}

// Classes lists the ids of the classes in use.
func (v View) Classes() []string {
	var out []string
	for _, c := range v.O.ActiveClasses() {
		out = append(out, c.ID)
	}
	return out
}

// Properties lists every property.
func (v View) Properties() []knowledge.Property {
	var out []knowledge.Property
	for _, p := range v.O.PropertyList() {
		out = append(out, propertyOf(p))
	}
	return out
}

// IsA tells whether a class is the ancestor or below it.
func (v View) IsA(class, ancestor string) bool {
	return v.O.IsA(class, ancestor)
}

// Ancestors is the parent chain of a class, nearest first.
func (v View) Ancestors(class string) []string {
	return v.O.Ancestors(class)
}

// Descendants lists the classes below one.
func (v View) Descendants(class string) []string {
	return v.O.Descendants(class)
}

// Version is the ontology's version string.
func (v View) Version() string {
	return v.O.VersionString()
}

// ClassList lists every class.
func ClassList(o *registry.Ontology) []knowledge.Class {
	var out []knowledge.Class
	for _, c := range o.ClassList() {
		out = append(out, classOf(c))
	}
	return out
}

// classOf converts a registry class.
func classOf(c *registry.ClassDef) knowledge.Class {
	return knowledge.Class{ID: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
		Parent: basic.Deref(c.Parent), Key: basic.Deref(c.Key), Status: c.Status, Origin: c.Origin, Locked: c.Locked,
		MergedInto: basic.Deref(c.MergedInto)}
}

// propertyOf converts a registry property.
func propertyOf(p *registry.PropertyDef) knowledge.Property {
	return knowledge.Property{ID: p.ID, Label: p.Label, Definition: p.Definition, Aliases: p.Aliases, Kind: p.Kind,
		Domain: p.Domain, Range: p.Range, Cardinality: p.Cardinality, EnumValues: p.EnumValues, Status: p.Status,
		Origin: p.Origin, Locked: p.Locked, MergedInto: basic.Deref(p.MergedInto)}
}
