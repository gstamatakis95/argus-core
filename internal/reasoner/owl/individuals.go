// Individuals: links, sameness and what is denied.

package owl

import (
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// link reads a triple whose predicate is not of the OWL vocabulary: a link of an individual, or an annotation.
func (r *reader) link(t rdf.Triple) error {
	p, s := r.terms[t.P.Value], r.terms[t.S.Value]
	declared := p != nil && (p.Kind == object || p.Kind == data)
	about := t.S.Kind == rdf.IRI && (s != nil && s.Kind == individual || r.isIndividual(t.S))
	switch {
	case builtin(t.P) && !declared:
		return errUnknown
	case r.notes[t.P] || !declared && !about:
		return r.note(t)
	case t.S.Kind != rdf.IRI || t.O.Kind == rdf.BNode:
		return errAnonymous
	}
	a := &reasonerv1.PropertyAssertion{Subject: r.term(t.S, individual)}
	r.object(a, t)
	r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{PropertyAssertion: a}})
	return nil
}

// isIndividual tells whether something is typed with a class of the ontology.
func (r *reader) isIndividual(s rdf.Term) bool {
	for _, o := range r.g.Objects(s, rdfType) {
		if !builtin(o) || o == owl("Thing") || o == owl("Nothing") {
			return true
		}
	}
	return false
}

// object fills in the property and the object of a link.
func (r *reader) object(a *reasonerv1.PropertyAssertion, t rdf.Triple) {
	if t.O.Kind != rdf.Literal {
		a.Property = r.property(t.P)
		a.Object = &reasonerv1.PropertyAssertion_Individual{Individual: r.term(t.O, individual)}
		return
	}
	if r.terms[t.P.Value] == nil {
		r.term(t.P, data)
	}
	a.Property = t.P.Value
	a.Object = &reasonerv1.PropertyAssertion_Literal{Literal: &reasonerv1.Literal{Lexical: t.O.Value,
		Datatype: shortDatatype(t.O.Datatype), Lang: t.O.Lang}}
}

// shortDatatype writes an XSD datatype the way statements do.
func shortDatatype(iri string) string {
	if len(iri) > len(rdf.XSD) && iri[:len(rdf.XSD)] == rdf.XSD {
		return "xsd:" + iri[len(rdf.XSD):]
	}
	return iri
}

// pair reads the two sides of an axiom about individuals.
func (r *reader) pair(t rdf.Triple) (*reasonerv1.Names, error) {
	if t.S.Kind != rdf.IRI || t.O.Kind != rdf.IRI {
		return nil, errAnonymous
	}
	return &reasonerv1.Names{Names: []string{r.term(t.S, individual), r.term(t.O, individual)}}, nil
}

// same reads owl:sameAs.
func (r *reader) same(t rdf.Triple) error {
	names, err := r.pair(t)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_SameAs{SameAs: names}})
	}
	return err
}

// different reads owl:differentFrom.
func (r *reader) different(t rdf.Triple) error {
	names, err := r.pair(t)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_DifferentFrom{DifferentFrom: names}})
	}
	return err
}

// allDifferent reads owl:AllDifferent.
func (r *reader) allDifferent(n rdf.Term) error {
	r.used[n] = true
	pred := owl("members")
	if len(r.g.Objects(n, pred)) == 0 {
		pred = owl("distinctMembers")
	}
	items, err := r.listOf(n, pred)
	if err != nil {
		return err
	}
	names := &reasonerv1.Names{}
	for _, t := range items {
		if t.Kind != rdf.IRI {
			return errAnonymous
		}
		names.Names = append(names.Names, r.term(t, individual))
	}
	r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_DifferentFrom{DifferentFrom: names}})
	return nil
}

// untyped reads a denied link that does not say what it is.
func (r *reader) untyped(t rdf.Triple) error {
	if r.g.Has(t.S, rdfType, owl("NegativePropertyAssertion")) {
		return nil
	}
	return r.denied(t.S)
}

// denied reads owl:NegativePropertyAssertion.
func (r *reader) denied(n rdf.Term) error {
	r.used[n] = true
	s, _ := r.g.Value(n, owl("sourceIndividual"))
	p, _ := r.g.Value(n, owl("assertionProperty"))
	o, ok := r.g.Value(n, owl("targetIndividual"))
	if !ok {
		o, ok = r.g.Value(n, owl("targetValue"))
	}
	if !ok || s.Kind != rdf.IRI || p.Kind != rdf.IRI || o.Kind == rdf.BNode || s.Value == "" || p.Value == "" {
		return errAnonymous
	}
	if extreme(p) {
		return errExtreme
	}
	a := &reasonerv1.PropertyAssertion{Subject: r.term(s, individual)}
	r.object(a, rdf.Triple{S: s, P: p, O: o})
	r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_NegativePropertyAssertion{NegativePropertyAssertion: a}})
	return nil
}
