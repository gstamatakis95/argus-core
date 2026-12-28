// The relations of an import. The registry holds a relation with one domain and one range, how many values it may have
// and its opposite. A relation without them is known to the reasoner only.

package reasoner

import (
	"fmt"
	"slices"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/owl"
)

// ends are the domain and range a document gives a relation, as ids, single says that the relation leads to one
// value at most.
type ends struct {
	domain, rng string
	single      bool
	opposite    string
}

// datatypeOf gives the registry's datatype for one of XSD or RDF, by the last part of its IRI. Any literal at
// all is text.
var datatypeOf = map[string]string{"string": "string", "normalizedString": "string", "token": "string",
	"anyURI": "string", "language": "string", "integer": "integer", "int": "integer", "long": "integer",
	"short": "integer", "byte": "integer", "nonNegativeInteger": "integer", "positiveInteger": "integer",
	"unsignedInt": "integer", "unsignedLong": "integer", "decimal": "number", "double": "number", "float": "number",
	"date": "date", "dateTime": "date", "boolean": "boolean", "Literal": "string", "PlainLiteral": "string",
	"langString": "string", "money": "money", owl.Enum: "enum"}

// addRelations gives the registry the new relations it can hold.
func (p *plan) addRelations(relations []*owl.Term) {
	found := p.ends()
	added := map[string]*registryv1.AddProperty{}
	for _, t := range relations {
		e := found[t.IRI]
		if e == nil {
			e = &ends{}
		}
		if t.Kind == dataTerm && len(t.Datatypes) == 1 {
			e.rng = datatypeOf[owl.Local(t.Datatypes[0])]
		}
		switch id := p.relation(t, e); {
		case id != "":
			p.matched(t, id)
			p.counts(t, id, e)
		case e.domain != "" && e.rng != "":
			added[t.IRI] = p.addRelation(t, e)
		default:
			p.termOnly(t)
			if len(t.Datatypes) > 0 && t.Datatypes[0] != rdf.RDFS+"Literal" {
				p.skip(titled(t)+" holds "+owl.Local(t.Datatypes[0]),
					"only the ontology keeps datatypes, and it needs a domain and one datatype it knows")
			}
		}
	}
	p.dropFunctional()
	p.opposites(added, found)
	p.keys()
}

// relation finds the relation a document means: by its id, or by its label among those of the same kind. In the
// registry several relations may share a label, so the domain has to agree when the document gives one.
func (p *plan) relation(t *owl.Term, e *ends) string {
	if id := p.newID(t, "prp"); p.held[id] {
		return id
	}
	kind, key := registryKind(t.Kind), labelKey(relationTerm, titled(t))
	var ids []string
	for _, q := range p.v.onto.GetProperties() {
		if q.GetKind() == kind && labelKey(relationTerm, q.GetLabel()) == key && !p.claimed[q.GetId()] &&
			!p.owned[q.GetId()] &&
			(e.domain == "" || e.domain == q.GetDomain()) {
			ids = append(ids, q.GetId())
		}
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return p.byLabel(t)
}

// registryKind is the registry's word for a kind of relation.
func registryKind(k reasonerv1.TermKind) registryv1.PropertyKind {
	if k == dataTerm {
		return registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	return registryv1.PropertyKind_PROPERTY_KIND_OBJECT
}

// skip lists an axiom that is left out.
func (p *plan) skip(text, reason string) {
	p.skipped = append(p.skipped, &reasonerv1.SkippedAxiom{Text: text, Reason: reason})
}

// ends reads what the document says about the ends of its relations. The first named domain and range count.
func (p *plan) ends() map[string]*ends {
	out := map[string]*ends{}
	of := func(iri string) *ends {
		if out[iri] == nil {
			out[iri] = &ends{}
		}
		return out[iri]
	}
	for _, st := range p.sts {
		switch a := st.GetAxiom().(type) {
		case *reasonerv1.Statement_Domain:
			if e := of(a.Domain.GetProperty()); e.domain == "" {
				e.domain = p.named(a.Domain.GetDomain())
			}
		case *reasonerv1.Statement_Range:
			if e := of(a.Range.GetProperty()); e.rng == "" {
				e.rng = p.named(a.Range.GetRange())
			}
		case *reasonerv1.Statement_Characteristic:
			if a.Characteristic.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL {
				of(a.Characteristic.GetProperty()).single = true
			}
		case *reasonerv1.Statement_InverseOf:
			of(a.InverseOf.GetProperty()).opposite = a.InverseOf.GetInverse()
		}
	}
	return out
}

// addRelation adds one relation to the plan's ops and to the ontology as it will be.
func (p *plan) addRelation(t *owl.Term, e *ends) *registryv1.AddProperty {
	label := titled(t)
	for _, q := range append(p.v.onto.GetProperties(), p.added.GetProperties()...) {
		if q.GetDomain() == e.domain && labelKey(relationTerm, q.GetLabel()) == labelKey(relationTerm, label) {
			label = p.free(t)
			break
		}
	}
	id, many := p.newID(t, "prp"), registryv1.Cardinality_CARDINALITY_MANY
	p.settle(t, id, label, reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED)
	if e.single {
		many = registryv1.Cardinality_CARDINALITY_ONE
		p.functional[t.IRI] = true
	}
	add := &registryv1.AddProperty{Id: id, Kind: registryKind(t.Kind), Label: label, Domain: e.domain, Range: e.rng,
		Definition: t.Definition, Aliases: t.Aliases, Cardinality: many, EnumValues: t.Values}
	p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_AddProperty{AddProperty: add}})
	p.added.Properties = append(p.added.Properties, &registryv1.PropertyDef{Id: id, Kind: add.GetKind(), Label: label,
		Domain: e.domain, Range: e.rng})
	return add
}

// opposites fills in the opposite of new relations when both are new.
func (p *plan) opposites(added map[string]*registryv1.AddProperty, found map[string]*ends) {
	defs := map[string]*registryv1.PropertyDef{}
	for _, d := range p.added.GetProperties() {
		defs[d.GetId()] = d
	}
	for iri, a := range added {
		if e := found[iri]; e != nil && added[e.opposite] != nil {
			a.Inverse = added[e.opposite].GetId()
			defs[a.GetId()].Inverse = a.GetInverse()
		}
	}
}

// counts lists what a document says about how many values a relation of the registry has: the registry keeps that,
// and an import does not change what is there.
func (p *plan) counts(t *owl.Term, id string, e *ends) {
	if !e.single || !p.held[id] {
		return
	}
	p.functional[t.IRI] = true
	for _, q := range p.v.onto.GetProperties() {
		if q.GetId() == id && q.GetCardinality() == registryv1.Cardinality_CARDINALITY_ONE {
			return
		}
	}
	p.skip(titled(t)+" has one value at most", "the ontology says how many values its relations have, change it there")
}

// keys gives the registry the keys it can hold: one data property it has. As a statement such a key would make two
// entities one wherever a source has a wrong value. A class that was there before keeps the key it has.
func (p *plan) keys() {
	p.sts = slices.DeleteFunc(p.sts, func(st *reasonerv1.Statement) bool {
		k := st.GetHasKey()
		if len(k.GetProperties()) != 1 {
			return false
		}
		id, key := p.name[classTerm][k.GetClass()], p.name[relationTerm][k.GetProperties()[0]]
		if !p.held[id] || !p.isData(key) {
			return false
		}
		p.key(id, key)
		return true
	})
}

// key sets the key of a new class, and lists one that differs from what a class of the registry has.
func (p *plan) key(id, key string) {
	i := slices.IndexFunc(p.v.onto.GetClasses(), func(c *registryv1.ClassDef) bool { return c.GetId() == id })
	switch {
	case i < 0:
		p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_SetKey{
			SetKey: &registryv1.SetKey{Target: id, Property: key}}})
	case p.v.onto.GetClasses()[i].GetKey() != key:
		p.skip(fmt.Sprintf("%s has the key %s", p.names.labels[classTerm][id], p.names.labels[relationTerm][key]),
			"the ontology says what the key of its classes is, change it there")
	}
}

// isData tells whether an id is of a data property the registry has or gets.
func (p *plan) isData(id string) bool {
	for _, q := range slices.Concat(p.v.onto.GetProperties(), p.added.GetProperties()) {
		if q.GetId() == id {
			return q.GetKind() == registryv1.PropertyKind_PROPERTY_KIND_DATA
		}
	}
	return false
}

// dropFunctional removes the statements that a relation of the registry leads to one thing at most, which as a rule
// would make two entities one wherever extraction found a value too many.
func (p *plan) dropFunctional() {
	p.sts = slices.DeleteFunc(p.sts, func(st *reasonerv1.Statement) bool {
		c := st.GetCharacteristic()
		return p.functional[c.GetProperty()] &&
			c.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	})
}
