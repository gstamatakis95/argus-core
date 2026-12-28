// Package owl reads an OWL 2 ontology from its RDF form into terms and statements the reasoner understands. Terms are
// named by their IRI. An axiom that cannot be written as a statement is listed with the reason, never dropped in
// silence. Annotations other than labels, definitions and synonyms are only counted.
package owl

import (
	"slices"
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
	Thing   = "owl:Thing"
	Nothing = "owl:Nothing"
)

// Enum is the datatype of a data property whose values are listed.
const Enum = "enum"

// Term is one class, property or individual. Datatypes are the ranges of a data property, and Values the texts it may
// have when one of them is Enum.
type Term struct {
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

// Document is what an ontology says. Terms are in the order of their IRIs.
type Document struct {
	Terms       []*Term
	Statements  []*reasonerv1.Statement
	Skipped     []Skipped
	Annotations int
}

// reader reads one graph.
type reader struct {
	g     *rdf.Graph
	doc   *Document
	terms map[string]*Term
	notes map[rdf.Term]bool
	gone  map[rdf.Term]bool
	used  map[rdf.Term]bool
}

// Read reads the ontology a graph holds.
func Read(g *rdf.Graph) *Document {
	r := &reader{g: g, doc: &Document{}, terms: map[string]*Term{}, notes: map[rdf.Term]bool{},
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
	slices.SortFunc(r.doc.Terms, func(a, b *Term) int { return strings.Compare(a.IRI, b.IRI) })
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

// owl is a term of the OWL vocabulary.
func owl(n string) rdf.Term {
	return rdf.I(rdf.OWL + n)
}

// terms of RDF used below.
var (
	rdfType = rdf.I(rdf.RDF + "type")
	domain  = rdf.I(rdf.RDFS + "domain")
	ranges  = rdf.I(rdf.RDFS + "range")

	subPropertyOf = rdf.I(rdf.RDFS + "subPropertyOf")
)

// obsolete leaves out the terms that are marked as deprecated.
func (r *reader) obsolete() {
	yes := rdf.Typed("true", rdf.XSD+"boolean")
	for _, s := range r.g.Subjects(owl("deprecated"), yes) {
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
		if t.P != rdfType || t.S.Kind != rdf.IRI || r.gone[t.S] {
			continue
		}
		if t.O == owl("AnnotationProperty") || t.O == owl("OntologyProperty") {
			r.notes[t.S] = true
		}
		if k, ok := kindsOf[t.O.Value]; ok {
			r.term(t.S, k)
		}
	}
	for _, s := range r.g.Subjects(rdfType, rdf.I(rdf.RDF+"Property")) {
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
	case owl("Thing"):
		return Thing
	case owl("Nothing"):
		return Nothing
	}
	if old := r.terms[t.Value]; old == nil {
		r.terms[t.Value] = &Term{IRI: t.Value, Kind: k}
	} else if old.Kind == individual {
		old.Kind = k
	}
	return t.Value
}

// describe reads the label, definition and synonyms of a term.
func (r *reader) describe(t *Term) {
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
	return Local(t.Value)
}

// Local is the last part of an IRI.
func Local(iri string) string {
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
	return isDatatype(t) || r.g.Has(t, rdfType, rdf.I(rdf.RDFS+"Datatype"))
}

// isDatatype tells whether a term is a datatype everybody knows.
func isDatatype(t rdf.Term) bool {
	return strings.HasPrefix(t.Value, rdf.XSD) || t.Value == rdf.RDFS+"Literal" ||
		t.Value == rdf.RDF+"PlainLiteral" || t.Value == rdf.RDF+"langString" || t.Value == rdf.RDF+"XMLLiteral" ||
		t == owl("real") || t == owl("rational")
}
