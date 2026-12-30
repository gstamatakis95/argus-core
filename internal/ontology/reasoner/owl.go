// Owl reads an OWL 2 ontology from its RDF form into terms and statements the reasoner understands. Terms are
// named by their IRI. An axiom that cannot be written as a statement is listed with the reason, never dropped in
// silence. Annotations other than labels, definitions and synonyms are only counted.

package reasoner

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// The kinds of terms.
const (
	class      = reasonerv1.TermKind_TERM_KIND_CLASS
	object     = reasonerv1.TermKind_TERM_KIND_OBJECT_PROPERTY
	data       = reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY
	individual = reasonerv1.TermKind_TERM_KIND_INDIVIDUAL
)

// The class of everything and the class of nothing, as the engine calls them.
const (
	OwlThing = "owl:Thing"
	Nothing  = "owl:Nothing"
)

// Enum is the datatype of a data property whose values are listed.
const Enum = "enum"

// OWLTerm is one class, property or individual. Datatypes are the ranges of a data property, and Values the texts
// it may
// have when one of them is Enum.
type OWLTerm struct {
	IRI        string
	Kind       reasonerv1.TermKind
	Label      string
	Definition string
	Aliases    []string
	Datatypes  []string
	Values     []string
}

// Skipped is an axiom that was not read, and why.
type Skipped struct {
	Text   string
	Reason string
}

// OWLDocument is what an ontology says. Terms are in the order of their IRIs.
type OWLDocument struct {
	Terms       []*OWLTerm
	Statements  []*reasonerv1.Statement
	Skipped     []Skipped
	Annotations int
}

// reader reads one graph.
type reader struct {
	g     *rdf.Graph
	doc   *OWLDocument
	terms map[string]*OWLTerm
	notes map[rdf.Term]bool
	gone  map[rdf.Term]bool
	used  map[rdf.Term]bool
}

// ReadOWL reads the ontology a graph holds.
func ReadOWL(g *rdf.Graph) *OWLDocument {
	r := &reader{g: g, doc: &OWLDocument{}, terms: map[string]*OWLTerm{}, notes: map[rdf.Term]bool{},
		gone: map[rdf.Term]bool{}, used: map[rdf.Term]bool{}}
	r.obsolete()
	r.declare()
	links := r.each(g.Triples(), func(t rdf.Triple) bool { return axioms[t.P] != nil })
	r.each(links, func(rdf.Triple) bool { return true })
	r.loose()
	for _, t := range r.terms {
		r.describe(t)
		r.doc.Terms = append(r.doc.Terms, t)
	}
	slices.SortFunc(r.doc.Terms, func(a, b *OWLTerm) int { return strings.Compare(a.IRI, b.IRI) })
	return r.doc
}

// each reads the triples that are wanted and returns the others. Axioms come before links, because an axiom can be the
// only thing that says what kind of property a link has.
func (r *reader) each(ts []rdf.Triple, wanted func(rdf.Triple) bool) []rdf.Triple {
	var rest []rdf.Triple
	for _, t := range ts {
		switch {
		case r.gone[t.S] || r.gone[t.O]:
		case wanted(t):
			r.triple(t)
		default:
			rest = append(rest, t)
		}
	}
	return rest
}

// owlOwl is a term of the OWL vocabulary.
func owlOwl(n string) rdf.Term {
	return rdf.I(rdf.OWL + n)
}

// terms of RDF used below.
var (
	owlRdfType = rdf.I(rdf.RDF + "type")
	owlDomain  = rdf.I(rdf.RDFS + "domain")
	ranges     = rdf.I(rdf.RDFS + "range")

	subPropertyOf = rdf.I(rdf.RDFS + "subPropertyOf")
)

// obsolete leaves out the terms that are marked as deprecated.
func (r *reader) obsolete() {
	yes := rdf.Typed("true", rdf.XSD+"boolean")
	for _, s := range r.g.Subjects(owlOwl("deprecated"), yes) {
		if s.Kind == rdf.IRI {
			r.gone[s] = true
			r.skip(short(s), "it is marked as deprecated")
		}
	}
}

// kindsOf gives the kind of a term for each type that declares one.
var kindsOf = map[string]reasonerv1.TermKind{rdf.OWL + "Class": class, rdf.RDFS + "Class": class,
	rdf.OWL + "ObjectProperty": object, rdf.OWL + "DatatypeProperty": data, rdf.OWL + "NamedIndividual": individual,
	rdf.OWL + "TransitiveProperty": object, rdf.OWL + "SymmetricProperty": object,
	rdf.OWL + "AsymmetricProperty": object, rdf.OWL + "ReflexiveProperty": object,
	rdf.OWL + "IrreflexiveProperty": object, rdf.OWL + "InverseFunctionalProperty": object}

// declare finds the terms the graph declares. A term that is only used gets its kind where it is used.
func (r *reader) declare() {
	for _, t := range r.g.Triples() {
		if t.P != owlRdfType || t.S.Kind != rdf.IRI || r.gone[t.S] {
			continue
		}
		if t.O == owlOwl("AnnotationProperty") || t.O == owlOwl("OntologyProperty") {
			r.notes[t.S] = true
		}
		if k, ok := kindsOf[t.O.Value]; ok {
			r.term(t.S, k)
		}
	}
	for _, s := range r.g.Subjects(owlRdfType, rdf.I(rdf.RDF+"Property")) {
		if r.terms[s.Value] != nil || r.notes[s] || s.Kind != rdf.IRI || r.gone[s] {
			continue
		}
		r.term(s, r.propertyKind(s))
	}
}

// propertyKind is the kind of a property that is declared without one: a range that is a datatype makes it a data
// property.
func (r *reader) propertyKind(s rdf.Term) reasonerv1.TermKind {
	if slices.ContainsFunc(r.g.Objects(s, ranges), r.datatype) {
		return data
	}
	return object
}

// builtin tells whether an IRI belongs to a vocabulary rather than to the ontology.
func builtin(t rdf.Term) bool {
	for _, ns := range []string{rdf.OWL, rdf.RDF, rdf.RDFS, rdf.XSD} {
		if strings.HasPrefix(t.Value, ns) {
			return true
		}
	}
	return false
}

// term makes a term known and returns its name. The first kind it is declared with stays, except that a class or
// property may also be an individual.
func (r *reader) term(t rdf.Term, k reasonerv1.TermKind) string {
	switch t {
	case owlOwl("Thing"):
		return OwlThing
	case owlOwl("Nothing"):
		return Nothing
	}
	if old := r.terms[t.Value]; old == nil {
		r.terms[t.Value] = &OWLTerm{IRI: t.Value, Kind: k}
	} else if old.Kind == individual {
		old.Kind = k
	}
	return t.Value
}

// describe reads the label, definition and synonyms of a term.
func (r *reader) describe(t *OWLTerm) {
	s := rdf.I(t.IRI)
	t.Label = r.text(s, rdf.RDFS+"label", rdf.SKOS+"prefLabel")
	t.Definition = r.text(s, rdf.SKOS+"definition", obo+"IAO_0000115", rdf.RDFS+"comment")
	for _, p := range []string{rdf.SKOS + "altLabel", oboInOwl + "hasExactSynonym"} {
		for _, o := range r.g.Objects(s, rdf.I(p)) {
			if o.Kind == rdf.Literal && english(o) && !slices.Contains(t.Aliases, o.Value) && o.Value != t.Label {
				t.Aliases = append(t.Aliases, o.Value)
			}
		}
	}
}

// The namespaces the ontologies of the OBO foundry use for definitions and synonyms.
const (
	obo      = "http://purl.obolibrary.org/obo/"
	oboInOwl = "http://www.geneontology.org/formats/oboInOwl#"
)

// text is the first text of the first predicate that has one, in English when there is a choice.
func (r *reader) text(s rdf.Term, preds ...string) string {
	for _, p := range preds {
		all := r.g.Objects(s, rdf.I(p))
		for _, o := range all {
			if o.Kind == rdf.Literal && english(o) {
				return o.Value
			}
		}
		if len(all) > 0 && all[0].Kind == rdf.Literal {
			return all[0].Value
		}
	}
	return ""
}

// english tells whether a literal is in English or says no language.
func english(t rdf.Term) bool {
	return t.Lang == "" || t.Lang == "en" || strings.HasPrefix(t.Lang, "en-")
}

// add keeps a statement.
func (r *reader) add(st *reasonerv1.Statement) {
	r.doc.Statements = append(r.doc.Statements, st)
}

// skip lists an axiom that is not read.
func (r *reader) skip(text, reason string) {
	r.doc.Skipped = append(r.doc.Skipped, Skipped{Text: text, Reason: reason})
}

// short names a term by the last part of its IRI.
func short(t rdf.Term) string {
	switch t.Kind {
	case rdf.BNode:
		return "an expression"
	case rdf.Literal:
		return `"` + t.Value + `"`
	}
	return LocalName(t.Value)
}

// LocalName is the last part of an IRI.
func LocalName(iri string) string {
	trimmed := strings.TrimRight(iri, "#/")
	if i := strings.LastIndexAny(trimmed, "#/:"); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}

// says writes a triple in short names.
func says(t rdf.Triple) string {
	return short(t.S) + " " + short(t.P) + " " + short(t.O)
}

// datatype tells whether a term is a datatype: a known one, or one that the document declares.
func (r *reader) datatype(t rdf.Term) bool {
	return isDatatype(t) || r.g.Has(t, owlRdfType, rdf.I(rdf.RDFS+"Datatype"))
}

// isDatatype tells whether a term is a datatype everybody knows.
func isDatatype(t rdf.Term) bool {
	return strings.HasPrefix(t.Value, rdf.XSD) || t.Value == rdf.RDFS+"Literal" ||
		t.Value == rdf.RDF+"PlainLiteral" || t.Value == rdf.RDF+"langString" || t.Value == rdf.RDF+"XMLLiteral" ||
		t == owlOwl("real") || t == owlOwl("rational")
}

// From triples to statements: which predicate says what.

// axioms gives the reader of each predicate that says something about classes, properties or individuals.
var axioms map[rdf.Term]func(r *reader, t rdf.Triple) error

// init fills the table, whose functions read expressions again.
func init() {
	axioms = map[rdf.Term]func(r *reader, t rdf.Triple) error{
		owlRdfType:                          (*reader).typed,
		rdf.I(rdf.RDFS + "subClassOf"):      (*reader).subClass,
		owlOwl("equivalentClass"):           (*reader).equivalent,
		owlOwl("intersectionOf"):            (*reader).defined,
		owlOwl("unionOf"):                   (*reader).defined,
		owlOwl("complementOf"):              (*reader).defined,
		owlOwl("oneOf"):                     (*reader).defined,
		owlOwl("disjointWith"):              (*reader).disjoint,
		owlOwl("disjointUnionOf"):           (*reader).disjointUnion,
		subPropertyOf:                       (*reader).subProperty,
		owlOwl("equivalentProperty"):        (*reader).sameProperty,
		owlOwl("inverseOf"):                 (*reader).inverse,
		owlOwl("propertyChainAxiom"):        (*reader).chain,
		owlOwl("propertyDisjointWith"):      (*reader).apart,
		owlDomain:                           (*reader).domain,
		ranges:                              (*reader).rangeOf,
		owlOwl("hasKey"):                    (*reader).key,
		owlOwl("sameAs"):                    (*reader).same,
		owlOwl("differentFrom"):             (*reader).different,
		owlOwl("imports"):                   (*reader).imports,
		owlOwl("onProperty"):                (*reader).defined,
		owlOwl("deprecated"):                (*reader).nothing,
		rdf.I(rdf.RDF + "first"):            (*reader).nothing,
		rdf.I(rdf.RDF + "rest"):             (*reader).nothing,
		owlOwl("annotatedSource"):           (*reader).nothing,
		owlOwl("annotatedProperty"):         (*reader).nothing,
		owlOwl("annotatedTarget"):           (*reader).nothing,
		owlOwl("versionIRI"):                (*reader).note,
		owlOwl("versionInfo"):               (*reader).note,
		owlOwl("priorVersion"):              (*reader).note,
		owlOwl("backwardCompatibleWith"):    (*reader).note,
		owlOwl("incompatibleWith"):          (*reader).note,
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
		axioms[owlOwl(n)] = (*reader).nothing
	}
	axioms[owlOwl("sourceIndividual")] = (*reader).untyped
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
	if !extreme(t.S) && (!extreme(t.O) || t.P == owlOwl("onProperty") || t.P == subPropertyOf) {
		err = read(r, t)
	}
	if err != nil {
		r.skip(says(t), err.Error())
	}
}

// extreme tells whether a term is one of the properties that link everything or nothing.
func extreme(t rdf.Term) bool {
	return t == owlOwl("topObjectProperty") || t == owlOwl("topDataProperty") || t == owlOwl("bottomObjectProperty") ||
		t == owlOwl("bottomDataProperty")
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
	owlOwl("TransitiveProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE,
	owlOwl("SymmetricProperty"):         reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC,
	owlOwl("AsymmetricProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC,
	owlOwl("IrreflexiveProperty"):       reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE,
	owlOwl("FunctionalProperty"):        reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL,
	owlOwl("InverseFunctionalProperty"): reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL,
}

// typed reads rdf:type: a characteristic, an axiom written as a node, or the class of an individual.
func (r *reader) typed(t rdf.Triple) error {
	if c, ok := characteristics[t.O]; ok {
		if t.S.Kind != rdf.IRI {
			return errInverse
		}
		r.add(Has(r.property(t.S), c))
		return nil
	}
	switch t.O {
	case owlOwl("AllDisjointClasses"):
		return r.allDisjoint(t.S)
	case owlOwl("AllDisjointProperties"):
		return r.allApart(t.S)
	case owlOwl("AllDifferent"):
		return r.allDifferent(t.S)
	case owlOwl("NegativePropertyAssertion"):
		return r.denied(t.S)
	case owlOwl("ReflexiveProperty"):
		return fmt.Errorf("reflexive properties are not supported")
	}
	if builtin(t.O) && t.O != owlOwl("Thing") && t.O != owlOwl("Nothing") {
		return nil
	}
	if t.S.Kind != rdf.IRI {
		return errAnonymous
	}
	e, err := r.expr(t.O, 0)
	if err != nil {
		return err
	}
	r.add(Typed(r.term(t.S, individual), e))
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
	if t.O == owlOwl("Thing") {
		r.used[t.S] = true
		return nil
	}
	a, b, err := r.both(t)
	if err != nil {
		return err
	}
	r.add(SubClass(a, b))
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
				Named(r.term(t.S, class)), e}}}})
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
	head, _ := r.g.Value(n, owlOwl("members"))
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
	case owlOwl("topObjectProperty"), owlOwl("topDataProperty"):
		return nil
	case owlOwl("bottomObjectProperty"), owlOwl("bottomDataProperty"):
		return errExtreme
	}
	a, b, err := r.named(t)
	if errors.Is(err, errNote) {
		return r.note(t)
	}
	if err == nil {
		r.add(KindOf(a, b))
	}
	return err
}

// sameProperty reads owl:equivalentProperty.
func (r *reader) sameProperty(t rdf.Triple) error {
	a, b, err := r.named(t)
	if err == nil {
		r.add(KindOf(a, b))
		r.add(KindOf(b, a))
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
	head, _ := r.g.Value(n, owlOwl("members"))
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
	if t.O == owlOwl("Thing") {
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
		items, err := r.listOf(datatype, owlOwl("oneOf"))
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
	case t.O == owlOwl("Thing"):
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

// Class expressions: restrictions, intersections, unions and complements.

// Why an axiom is not read.
var (
	errInverse   = errors.New("the inverse of a property has to have a name of its own")
	errAnonymous = errors.New("things without a name are not supported")
	errDatatype  = errors.New("restrictions on the values of data are not supported, SHACL shapes can check them")
	errNote      = errors.New("it is about an annotation")
	errUnknown   = errors.New("this word of OWL is not known")
	errOneOf     = errors.New("classes that list their members are not supported")
	errExtreme   = errors.New("the properties that link everything or nothing are not supported")
	errDeep      = errors.New("the expression is nested too deep")
)

// maxNesting bounds expressions inside expressions.
const maxNesting = 50

// expr reads a class expression.
func (r *reader) expr(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	switch {
	case depth > maxNesting:
		return nil, errDeep
	case t.Kind == rdf.Literal || isDatatype(t):
		return nil, errDatatype
	case r.gone[t]:
		return nil, fmt.Errorf("%s is marked as deprecated", short(t))
	case t.Kind == rdf.IRI:
		return Named(r.term(t, class)), nil
	}
	r.used[t] = true
	return r.complex(t, depth)
}

// complex reads the expression a node stands for: a restriction or a combination of classes.
func (r *reader) complex(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	if p, ok := r.g.Value(t, owlOwl("onProperty")); ok {
		return r.restriction(t, p, depth)
	}
	return r.combined(t, depth)
}

// combined reads an intersection, a union or a complement.
func (r *reader) combined(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	for _, n := range []string{"intersectionOf", "unionOf"} {
		if len(r.g.Objects(t, owlOwl(n))) == 0 {
			continue
		}
		items, err := r.listOf(t, owlOwl(n))
		if err != nil {
			return nil, err
		}
		l := &reasonerv1.ClassList{}
		for _, i := range items {
			e, err := r.expr(i, depth+1)
			if err != nil {
				return nil, err
			}
			l.Items = append(l.Items, e)
		}
		if n == "unionOf" {
			return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Or{Or: l}}, nil
		}
		return and(l.Items...), nil
	}
	if c, ok := r.g.Value(t, owlOwl("complementOf")); ok {
		e, err := r.expr(c, depth+1)
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: e}}, err
	}
	if len(r.g.Objects(t, owlOwl("oneOf"))) > 0 {
		return nil, errOneOf
	}
	return nil, errors.New("the expression cannot be read")
}

// and is an intersection.
func and(items ...*reasonerv1.ClassExpr) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_And{And: &reasonerv1.ClassList{Items: items}}}
}

// listOf reads the one list a node has under a predicate.
func (r *reader) listOf(n, pred rdf.Term) ([]rdf.Term, error) {
	heads := r.g.Objects(n, pred)
	if len(heads) != 1 {
		return nil, errors.New("exactly one list is needed")
	}
	return r.list(heads[0])
}

// list reads a list, which may not be empty.
func (r *reader) list(head rdf.Term) ([]rdf.Term, error) {
	items := r.g.ReadList(head)
	if len(items) == 0 {
		return nil, errors.New("the list is empty")
	}
	if slices.ContainsFunc(items, func(t rdf.Term) bool { return r.gone[t] }) {
		return nil, errors.New("a member of the list is marked as deprecated")
	}
	return items, nil
}

// restriction reads a restriction on a property.
func (r *reader) restriction(t, p rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	switch {
	case p.Kind != rdf.IRI:
		return nil, errInverse
	case extreme(p):
		return nil, errExtreme
	}
	if known := r.terms[p.Value]; known != nil && known.Kind == data {
		return nil, errDatatype
	}
	property := r.property(p)
	if v, ok := r.g.Value(t, owlOwl("someValuesFrom")); ok {
		f, err := r.expr(v, depth+1)
		return SomeExpr(property, f), err
	}
	if v, ok := r.g.Value(t, owlOwl("allValuesFrom")); ok {
		f, err := r.expr(v, depth+1)
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
			All: &reasonerv1.Restriction{Property: property, Filler: f}}}, err
	}
	if v, ok := r.g.Value(t, owlOwl("hasValue")); ok {
		if v.Kind != rdf.IRI {
			return nil, errDatatype
		}
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: property, Individual: r.term(v, individual)}}}, nil
	}
	return r.counted(t, property, depth)
}

// counted reads a restriction on how many values there are.
func (r *reader) counted(t rdf.Term, property string, depth int) (*reasonerv1.ClassExpr, error) {
	filler := Named(OwlThing)
	if c, ok := r.g.Value(t, owlOwl("onClass")); ok {
		var err error
		if filler, err = r.expr(c, depth+1); err != nil {
			return nil, err
		}
	}
	for _, n := range []string{"cardinality", "minCardinality", "maxCardinality"} {
		v, ok := r.g.Value(t, owlOwl(n))
		if !ok {
			if v, ok = r.g.Value(t, owlOwl(qualified[n])); !ok {
				continue
			}
		}
		count, err := strconv.Atoi(v.Value)
		if err != nil || count < 0 {
			return nil, fmt.Errorf("%q is not a count", v.Value)
		}
		return countExpr(n, count, property, filler)
	}
	return nil, errors.New("this kind of restriction is not supported")
}

// qualified gives the predicate that goes with owl:onClass.
var qualified = map[string]string{"cardinality": "qualifiedCardinality", "minCardinality": "minQualifiedCardinality",
	"maxCardinality": "maxQualifiedCardinality"}

// countExpr writes a count as an expression, which works for none, one and at most one.
func countExpr(kind string, n int, property string, filler *reasonerv1.ClassExpr) (*reasonerv1.ClassExpr, error) {
	some := SomeExpr(property, filler)
	most := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
		MaxCard: &reasonerv1.Cardinality{Property: property, N: uint32(n), Filler: filler}}}
	switch {
	case n > 1:
		return nil, errors.New("counts above one are not supported, SHACL shapes can check them")
	case kind == "maxCardinality" || kind == "cardinality" && n == 0:
		return most, nil
	case kind == "minCardinality" && n == 0:
		return Named(OwlThing), nil
	case kind == "minCardinality":
		return some, nil
	}
	return and(some, most), nil
}

// loose lists the expressions that belong to no axiom, so that nothing is left out in silence. Those inside an axiom
// that was skipped are listed with it.
func (r *reader) loose() {
	held := map[rdf.Term]bool{}
	for _, t := range r.g.Triples() {
		held[t.O] = true
	}
	for _, k := range []string{"Restriction", "Class"} {
		for _, n := range r.g.Subjects(owlRdfType, owlOwl(k)) {
			says := len(r.g.Objects(n, rdf.I(rdf.RDFS+"subClassOf"))) + len(r.g.Objects(n, owlOwl("equivalentClass")))
			if n.Kind == rdf.BNode && !r.used[n] && !held[n] && says == 0 {
				r.skip("an expression", "it belongs to no axiom")
			}
		}
	}
}

// Individuals: links, sameness and what is denied.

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
	for _, o := range r.g.Objects(s, owlRdfType) {
		if !builtin(o) || o == owlOwl("Thing") || o == owlOwl("Nothing") {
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
	pred := owlOwl("members")
	if len(r.g.Objects(n, pred)) == 0 {
		pred = owlOwl("distinctMembers")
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
	if r.g.Has(t.S, owlRdfType, owlOwl("NegativePropertyAssertion")) {
		return nil
	}
	return r.denied(t.S)
}

// denied reads owl:NegativePropertyAssertion.
func (r *reader) denied(n rdf.Term) error {
	r.used[n] = true
	s, _ := r.g.Value(n, owlOwl("sourceIndividual"))
	p, _ := r.g.Value(n, owlOwl("assertionProperty"))
	o, ok := r.g.Value(n, owlOwl("targetIndividual"))
	if !ok {
		o, ok = r.g.Value(n, owlOwl("targetValue"))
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
