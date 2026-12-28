// From triples to statements: which predicate says what.

package owl

import (
	"errors"
	"fmt"
	"slices"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// axioms gives the reader of each predicate that says something about classes, properties or individuals.
var axioms map[rdf.Term]func(r *reader, t rdf.Triple) error

// init fills the table, whose functions read expressions again.
func init() {
	axioms = map[rdf.Term]func(r *reader, t rdf.Triple) error{
		rdfType:                             (*reader).typed,
		rdf.I(rdf.RDFS + "subClassOf"):      (*reader).subClass,
		owl("equivalentClass"):              (*reader).equivalent,
		owl("intersectionOf"):               (*reader).defined,
		owl("unionOf"):                      (*reader).defined,
		owl("complementOf"):                 (*reader).defined,
		owl("oneOf"):                        (*reader).defined,
		owl("disjointWith"):                 (*reader).disjoint,
		owl("disjointUnionOf"):              (*reader).disjointUnion,
		subPropertyOf:                       (*reader).subProperty,
		owl("equivalentProperty"):           (*reader).sameProperty,
		owl("inverseOf"):                    (*reader).inverse,
		owl("propertyChainAxiom"):           (*reader).chain,
		owl("propertyDisjointWith"):         (*reader).apart,
		domain:                              (*reader).domain,
		ranges:                              (*reader).rangeOf,
		owl("hasKey"):                       (*reader).key,
		owl("sameAs"):                       (*reader).same,
		owl("differentFrom"):                (*reader).different,
		owl("imports"):                      (*reader).imports,
		owl("onProperty"):                   (*reader).defined,
		owl("deprecated"):                   (*reader).nothing,
		rdf.I(rdf.RDF + "first"):            (*reader).nothing,
		rdf.I(rdf.RDF + "rest"):             (*reader).nothing,
		owl("annotatedSource"):              (*reader).nothing,
		owl("annotatedProperty"):            (*reader).nothing,
		owl("annotatedTarget"):              (*reader).nothing,
		owl("versionIRI"):                   (*reader).note,
		owl("versionInfo"):                  (*reader).note,
		owl("priorVersion"):                 (*reader).note,
		owl("backwardCompatibleWith"):       (*reader).note,
		owl("incompatibleWith"):             (*reader).note,
		rdf.I(rdf.RDFS + "label"):           (*reader).nothing,
		rdf.I(rdf.SKOS + "prefLabel"):       (*reader).nothing,
		rdf.I(rdf.SKOS + "altLabel"):        (*reader).nothing,
		rdf.I(rdf.SKOS + "definition"):      (*reader).nothing,
		rdf.I(rdf.RDFS + "comment"):         (*reader).nothing,
		rdf.I(obo + "IAO_0000115"):          (*reader).nothing,
		rdf.I(oboInOwl + "hasExactSynonym"): (*reader).nothing,
		rdf.I(rdf.RDFS + "seeAlso"):         (*reader).note,
		rdf.I(rdf.RDFS + "isDefinedBy"):     (*reader).note,
	}
	for _, n := range parts {
		axioms[owl(n)] = (*reader).nothing
	}
	axioms[owl("sourceIndividual")] = (*reader).untyped
}

// parts are the predicates inside an expression or a list axiom, which are read with it.
var parts = []string{"someValuesFrom", "allValuesFrom", "hasValue", "hasSelf", "onClass", "onProperties", "onDataRange",
	"cardinality", "minCardinality", "maxCardinality", "qualifiedCardinality", "minQualifiedCardinality",
	"maxQualifiedCardinality", "members", "distinctMembers", "assertionProperty",
	"targetIndividual", "targetValue", "onDatatype", "withRestrictions", "datatypeComplementOf"}

// triple reads one triple.
func (r *reader) triple(t rdf.Triple) {
	read, ok := axioms[t.P]
	if !ok {
		read = (*reader).link
	}
	err := errExtreme
	if !extreme(t.S) && (!extreme(t.O) || t.P == owl("onProperty") || t.P == subPropertyOf) {
		err = read(r, t)
	}
	if err != nil {
		r.skip(says(t), err.Error())
	}
}

// extreme tells whether a term is one of the properties that link everything or nothing.
func extreme(t rdf.Term) bool {
	return t == owl("topObjectProperty") || t == owl("topDataProperty") || t == owl("bottomObjectProperty") ||
		t == owl("bottomDataProperty")
}

// nothing is for triples that are read elsewhere.
func (r *reader) nothing(rdf.Triple) error {
	return nil
}

// note counts an annotation.
func (r *reader) note(rdf.Triple) error {
	r.doc.Annotations++
	return nil
}

// imports says that other documents are not fetched.
func (r *reader) imports(rdf.Triple) error {
	return fmt.Errorf("other documents are not fetched, import that one by itself")
}

// characteristics gives the characteristic each type of property stands for.
var characteristics = map[rdf.Term]reasonerv1.Characteristic{
	owl("TransitiveProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE,
	owl("SymmetricProperty"):         reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC,
	owl("AsymmetricProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC,
	owl("IrreflexiveProperty"):       reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE,
	owl("FunctionalProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL,
	owl("InverseFunctionalProperty"): reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL,
}

// typed reads rdf:type: a characteristic, an axiom written as a node, or the class of an individual.
func (r *reader) typed(t rdf.Triple) error {
	if c, ok := characteristics[t.O]; ok {
		if t.S.Kind != rdf.IRI {
			return errInverse
		}
		r.add(engine.Has(r.property(t.S), c))
		return nil
	}
	switch t.O {
	case owl("AllDisjointClasses"):
		return r.allDisjoint(t.S)
	case owl("AllDisjointProperties"):
		return r.allApart(t.S)
	case owl("AllDifferent"):
		return r.allDifferent(t.S)
	case owl("NegativePropertyAssertion"):
		return r.denied(t.S)
	case owl("ReflexiveProperty"):
		return fmt.Errorf("reflexive properties are not supported")
	}
	if builtin(t.O) && t.O != owl("Thing") && t.O != owl("Nothing") {
		return nil
	}
	if t.S.Kind != rdf.IRI {
		return errAnonymous
	}
	e, err := r.expr(t.O, 0)
	if err != nil {
		return err
	}
	r.add(engine.Typed(r.term(t.S, individual), e))
	return nil
}

// both reads the two sides of an axiom about classes.
func (r *reader) both(t rdf.Triple) (a, b *reasonerv1.ClassExpr, err error) {
	if a, err = r.expr(t.S, 0); err != nil {
		return nil, nil, err
	}
	b, err = r.expr(t.O, 0)
	return a, b, err
}

// subClass reads rdfs:subClassOf. That everything is a thing needs no saying.
func (r *reader) subClass(t rdf.Triple) error {
	if t.O == owl("Thing") {
		r.used[t.S] = true
		return nil
	}
	a, b, err := r.both(t)
	if err != nil {
		return err
	}
	r.add(engine.SubClass(a, b))
	return nil
}

// equivalent reads owl:equivalentClass.
func (r *reader) equivalent(t rdf.Triple) error {
	a, b, err := r.both(t)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_EquivalentClasses{
			EquivalentClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{a, b}}}})
	}
	return err
}

// defined reads an expression that stands directly on a named class. On a blank node it is part of an axiom.
func (r *reader) defined(t rdf.Triple) error {
	if t.S.Kind == rdf.BNode {
		return nil
	}
	e, err := r.complex(t.S, 0)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_EquivalentClasses{
			EquivalentClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{
				engine.Named(r.term(t.S, class)), e}}}})
	}
	return err
}

// apartClasses is the statement that classes have nothing in common.
func apartClasses(es []*reasonerv1.ClassExpr) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointClasses{
		DisjointClasses: &reasonerv1.ClassList{Items: es}}}
}

// disjoint reads owl:disjointWith.
func (r *reader) disjoint(t rdf.Triple) error {
	a, b, err := r.both(t)
	if err == nil {
		r.add(apartClasses([]*reasonerv1.ClassExpr{a, b}))
	}
	return err
}

// allDisjoint reads owl:AllDisjointClasses.
func (r *reader) allDisjoint(n rdf.Term) error {
	r.used[n] = true
	head, _ := r.g.Value(n, owl("members"))
	es, err := r.members(head)
	if err == nil {
		r.add(apartClasses(es))
	}
	return err
}

// members reads the class expressions of a list.
func (r *reader) members(head rdf.Term) ([]*reasonerv1.ClassExpr, error) {
	items, err := r.list(head)
	if err != nil {
		return nil, err
	}
	out := make([]*reasonerv1.ClassExpr, len(items))
	for i, t := range items {
		if out[i], err = r.expr(t, 1); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// disjointUnion reads owl:disjointUnionOf: the parts have nothing in common and together are the class.
func (r *reader) disjointUnion(t rdf.Triple) error {
	es, err := r.members(t.O)
	if err != nil {
		return err
	}
	whole, err := r.expr(t.S, 0)
	if err != nil {
		return err
	}
	or := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Or{Or: &reasonerv1.ClassList{Items: es}}}
	r.add(apartClasses(es))
	r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_EquivalentClasses{
		EquivalentClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{whole, or}}}})
	return nil
}

// property makes a property known and returns its name.
func (r *reader) property(t rdf.Term) string {
	if old := r.terms[t.Value]; old != nil && old.Kind == data {
		return t.Value
	}
	return r.term(t, object)
}

// named reads the two sides of an axiom about properties, which must have names.
func (r *reader) named(t rdf.Triple) (a, b string, err error) {
	if t.S.Kind != rdf.IRI || t.O.Kind != rdf.IRI {
		return "", "", errInverse
	}
	if r.notes[t.S] || r.notes[t.O] {
		return "", "", errNote
	}
	return r.property(t.S), r.property(t.O), nil
}

// subProperty reads rdfs:subPropertyOf.
func (r *reader) subProperty(t rdf.Triple) error {
	switch t.O {
	case owl("topObjectProperty"), owl("topDataProperty"):
		return nil
	case owl("bottomObjectProperty"), owl("bottomDataProperty"):
		return errExtreme
	}
	a, b, err := r.named(t)
	if errors.Is(err, errNote) {
		return r.note(t)
	}
	if err == nil {
		r.add(engine.KindOf(a, b))
	}
	return err
}

// sameProperty reads owl:equivalentProperty.
func (r *reader) sameProperty(t rdf.Triple) error {
	a, b, err := r.named(t)
	if err == nil {
		r.add(engine.KindOf(a, b))
		r.add(engine.KindOf(b, a))
	}
	return err
}

// inverse reads owl:inverseOf between two properties. On a blank node it is an expression.
func (r *reader) inverse(t rdf.Triple) error {
	if t.S.Kind == rdf.BNode {
		return nil
	}
	a, b, err := r.named(t)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
			InverseOf: &reasonerv1.InverseOf{Property: a, Inverse: b}}})
	}
	return err
}

// properties reads a list of properties, which must have names.
func (r *reader) properties(head rdf.Term) ([]string, error) {
	items, err := r.list(head)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(items))
	for i, t := range items {
		switch {
		case t.Kind != rdf.IRI:
			return nil, errInverse
		case extreme(t):
			return nil, errExtreme
		}
		out[i] = r.property(t)
	}
	return out, nil
}

// chain reads owl:propertyChainAxiom.
func (r *reader) chain(t rdf.Triple) error {
	if t.S.Kind != rdf.IRI {
		return errInverse
	}
	ps, err := r.properties(t.O)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_SubPropertyOf{
			SubPropertyOf: &reasonerv1.SubPropertyOf{Chain: ps, Sup: r.property(t.S)}}})
	}
	return err
}

// apartProperties is the statement that properties never link the same two things.
func apartProperties(ps ...string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointProperties{
		DisjointProperties: &reasonerv1.Names{Names: ps}}}
}

// apart reads owl:propertyDisjointWith.
func (r *reader) apart(t rdf.Triple) error {
	a, b, err := r.named(t)
	if err == nil {
		r.add(apartProperties(a, b))
	}
	return err
}

// allApart reads owl:AllDisjointProperties.
func (r *reader) allApart(n rdf.Term) error {
	r.used[n] = true
	head, _ := r.g.Value(n, owl("members"))
	ps, err := r.properties(head)
	if err == nil {
		r.add(apartProperties(ps...))
	}
	return err
}

// domain reads rdfs:domain.
func (r *reader) domain(t rdf.Triple) error {
	if r.notes[t.S] {
		return r.note(t)
	}
	if t.S.Kind != rdf.IRI {
		return errInverse
	}
	if t.O == owl("Thing") {
		return nil
	}
	e, err := r.expr(t.O, 0)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
			Domain: &reasonerv1.PropertyDomain{Property: r.property(t.S), Domain: e}}})
	}
	return err
}

// datatypeOf gives a data property one of its datatypes: a named one, or a list of texts to choose from.
func (r *reader) datatypeOf(property, datatype rdf.Term) error {
	name := datatype.Value
	var values []string
	if datatype.Kind == rdf.BNode {
		items, err := r.listOf(datatype, owl("oneOf"))
		if err != nil || slices.ContainsFunc(items, func(t rdf.Term) bool { return t != rdf.L(t.Value) }) {
			return errDatatype
		}
		name = Enum
		for _, t := range items {
			values = append(values, t.Value)
		}
	}
	p := r.terms[r.term(property, data)]
	p.Kind = data
	p.Datatypes, p.Values = append(p.Datatypes, name), append(p.Values, values...)
	return nil
}

// rangeOf reads rdfs:range: the datatype of a data property, or the class an object property leads to.
func (r *reader) rangeOf(t rdf.Triple) error {
	switch {
	case r.notes[t.S]:
		return r.note(t)
	case t.S.Kind != rdf.IRI:
		return errInverse
	case t.O == owl("Thing"):
		return nil
	case r.datatype(t.O):
		return r.datatypeOf(t.S, t.O)
	}
	if p := r.terms[t.S.Value]; p != nil && p.Kind == data {
		return errDatatype
	}
	e, err := r.expr(t.O, 0)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
			Range: &reasonerv1.PropertyRange{Property: r.property(t.S), Range: e}}})
	}
	return err
}

// key reads owl:hasKey.
func (r *reader) key(t rdf.Triple) error {
	if t.S.Kind != rdf.IRI {
		return errAnonymous
	}
	ps, err := r.properties(t.O)
	if err == nil {
		r.add(&reasonerv1.Statement{Axiom: &reasonerv1.Statement_HasKey{
			HasKey: &reasonerv1.HasKey{Class: r.term(t.S, class), Properties: ps}}})
	}
	return err
}
