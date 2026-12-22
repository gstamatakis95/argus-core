// The registry's ontology as the knowledge domain reads it: population writes facts through knowledge, which asks
// for classes, properties and subsumption through its Registry port. A run fixes the ontology it read on the
// context, so every write of the run sees the same version without reading the registry again.

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// OntologySource implements knowledge.Registry over the registry domain.
type OntologySource struct {
	Reg *registry.Store
}

var _ knowledge.Registry = OntologySource{}

type ontoKey struct{}

// withOntology fixes the ontology the knowledge writes under ctx see.
func withOntology(ctx context.Context, o *registry.Ontology) context.Context {
	return context.WithValue(ctx, ontoKey{}, o)
}

// Ontology returns the ontology fixed on the context, else the registry's latest in the context's scope.
func (s OntologySource) Ontology(ctx context.Context) (knowledge.Ontology, error) {
	if o, ok := ctx.Value(ontoKey{}).(*registry.Ontology); ok && o != nil {
		return OntoView{O: o}, nil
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
	return OntoView{O: o}, nil
}

// OntoView adapts a registry ontology to knowledge.Ontology.
type OntoView struct {
	O *registry.Ontology
}

// Class returns a class by id.
func (v OntoView) Class(id string) (knowledge.Class, bool) {
	c, ok := v.O.Classes[id]
	if !ok {
		return knowledge.Class{}, false
	}
	return knowledge.Class{ID: c.ID, Label: c.Label, Parent: str(c.Parent), Key: str(c.Key), Status: c.Status}, true
}

// Property returns a property by id.
func (v OntoView) Property(id string) (knowledge.Property, bool) {
	p, ok := v.O.Properties[id]
	if !ok {
		return knowledge.Property{}, false
	}
	return propOf(p), true
}

// Classes lists the ids of the classes in use.
func (v OntoView) Classes() []string {
	var out []string
	for _, c := range v.O.ActiveClasses() {
		out = append(out, c.ID)
	}
	return out
}

// Properties lists every property.
func (v OntoView) Properties() []knowledge.Property {
	var out []knowledge.Property
	for _, p := range v.O.PropertyList() {
		out = append(out, propOf(p))
	}
	return out
}

// IsA tells whether a class is the ancestor or below it.
func (v OntoView) IsA(class, ancestor string) bool {
	return v.O.IsA(class, ancestor)
}

// Ancestors is the parent chain of a class, nearest first.
func (v OntoView) Ancestors(class string) []string {
	return v.O.Ancestors(class)
}

// Descendants lists the classes below one.
func (v OntoView) Descendants(class string) []string {
	return v.O.Descendants(class)
}

// Version is the ontology's version string.
func (v OntoView) Version() string {
	return v.O.VersionString()
}

// propOf converts a registry property.
func propOf(p *registry.PropertyDef) knowledge.Property {
	return knowledge.Property{ID: p.ID, Label: p.Label, Kind: p.Kind, Domain: p.Domain, Range: p.Range,
		Cardinality: p.Cardinality, Aliases: p.Aliases, EnumValues: p.EnumValues, Status: p.Status}
}

// str dereferences an optional string.
func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
