// Package rdf is a small in-memory RDF graph: terms, triples, prefixes, RDF lists, deterministic Turtle and N-Triples
// output for the exports, and readers of Turtle and RDF/XML for what comes in from outside.
package rdf

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Namespaces the exports use.
const (
	RDF  = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	RDFS = "http://www.w3.org/2000/01/rdf-schema#"
	OWL  = "http://www.w3.org/2002/07/owl#"
	XSD  = "http://www.w3.org/2001/XMLSchema#"
	SKOS = "http://www.w3.org/2004/02/skos/core#"
	SH   = "http://www.w3.org/ns/shacl#"
	PROV = "http://www.w3.org/ns/prov#"
	ONT  = "https://ontosvc.example/ont/"
	RES  = "https://ontosvc.example/id/"
	BT   = "https://ontosvc.example/bitemporal#"
	REV  = "https://ontosvc.example/review#"
)

// TermKind tells IRIs, blank nodes and literals apart.
type TermKind int

const (
	// IRI is a named node.
	IRI TermKind = iota
	// BNode is a blank node.
	BNode
	// Literal is a literal value.
	Literal
)

// Term is one RDF term. A literal has a lexical Value and either a Datatype or a Lang (a plain literal has
// neither).
type Term struct {
	Kind     TermKind
	Value    string
	Datatype string
	Lang     string
}

// I makes an IRI.
func I(iri string) Term { return Term{Kind: IRI, Value: iri} }

// B makes a blank node.
func B(id string) Term { return Term{Kind: BNode, Value: id} }

// L makes a plain literal.
func L(v string) Term { return Term{Kind: Literal, Value: v} }

// Typed makes a typed literal.
func Typed(v, datatype string) Term { return Term{Kind: Literal, Value: v, Datatype: datatype} }

// Int makes an xsd:integer literal.
func Int(n int) Term { return Typed(strconv.Itoa(n), XSD+"integer") }

// TimeLiteral is a valid time as a literal: xsd:date for a day, xsd:dateTime otherwise, in the lexical form rdflib
// normalises to.
func TimeLiteral(v string) Term {
	if len(v) == 10 {
		return Typed(v, XSD+"date")
	}
	return Typed(normDateTime(v), XSD+"dateTime")
}

// DateTime makes an xsd:dateTime literal in the lexical form rdflib normalises to.
func DateTime(v string) Term {
	return Typed(normDateTime(v), XSD+"dateTime")
}

// normDateTime writes an ISO instant as Python's isoformat would: microseconds only when not zero.
func normDateTime(v string) string {
	for _, layout := range []string{"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999"} {
		t, err := time.Parse(layout, v)
		if err != nil {
			continue
		}
		out := t.Format("2006-01-02T15:04:05")
		if us := t.Nanosecond() / 1000; us != 0 {
			out += "." + leftPad(strconv.Itoa(us), 6)
		}
		if layout == "2006-01-02T15:04:05.999999999" {
			return out
		}
		return out + t.Format("-07:00")
	}
	return v
}

// leftPad pads a number with zeros.
func leftPad(s string, n int) string {
	return strings.Repeat("0", max(0, n-len(s))) + s
}

// Triple is one statement.
type Triple struct {
	S, P, O Term
}

// Graph is a set of triples with prefix bindings.
type Graph struct {
	triples  map[Triple]bool
	objects  map[[2]Term][]Term
	subjects map[[2]Term][]Term
	about    map[Term][]Triple
	prefixes map[string]string
	bnodes   int
}

// NewGraph makes an empty graph with the prefixes rdflib binds by default for the vocabularies used here.
func NewGraph() *Graph {
	g := &Graph{triples: map[Triple]bool{}, objects: map[[2]Term][]Term{}, subjects: map[[2]Term][]Term{},
		about: map[Term][]Triple{}, prefixes: map[string]string{}}
	for p, ns := range map[string]string{"rdf": RDF, "rdfs": RDFS, "owl": OWL, "xsd": XSD} {
		g.Bind(p, ns)
	}
	return g
}

// Bind binds a prefix to a namespace.
func (g *Graph) Bind(prefix, ns string) {
	g.prefixes[prefix] = ns
}

// Prefixes returns the bound prefixes.
func (g *Graph) Prefixes() map[string]string {
	return g.prefixes
}

// NewBNode makes a fresh blank node.
func (g *Graph) NewBNode() Term {
	g.bnodes++
	return B("b" + strconv.Itoa(g.bnodes))
}

// Add adds a triple.
func (g *Graph) Add(s, p, o Term) {
	t := Triple{s, p, o}
	if g.triples[t] {
		return
	}
	g.triples[t] = true
	g.about[s] = append(g.about[s], t)
	g.objects[[2]Term{s, p}] = append(g.objects[[2]Term{s, p}], o)
	g.subjects[[2]Term{p, o}] = append(g.subjects[[2]Term{p, o}], s)
}

// Has tells whether the graph holds a triple.
func (g *Graph) Has(s, p, o Term) bool {
	return g.triples[Triple{s, p, o}]
}

// Len is the number of triples.
func (g *Graph) Len() int {
	return len(g.triples)
}

// Triples returns every triple in a fixed order.
func (g *Graph) Triples() []Triple {
	out := make([]Triple, 0, len(g.triples))
	for t := range g.triples {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return lessTriple(out[i], out[j]) })
	return out
}

// Objects returns the objects of a subject and predicate, in order.
func (g *Graph) Objects(s, p Term) []Term {
	out := slices.Clone(g.objects[[2]Term{s, p}])
	sort.Slice(out, func(i, j int) bool { return lessTerm(out[i], out[j]) })
	return out
}

// Subjects returns the subjects with a predicate and object, in order.
func (g *Graph) Subjects(p, o Term) []Term {
	out := slices.Clone(g.subjects[[2]Term{p, o}])
	sort.Slice(out, func(i, j int) bool { return lessTerm(out[i], out[j]) })
	return out
}

// Value returns one object of a subject and predicate, and whether there is one.
func (g *Graph) Value(s, p Term) (Term, bool) {
	objs := g.Objects(s, p)
	if len(objs) == 0 {
		return Term{}, false
	}
	return objs[0], true
}

// List writes an RDF list of items and returns its head (rdf:nil when empty).
func (g *Graph) List(items []Term) Term {
	head := I(RDF + "nil")
	for i := len(items) - 1; i >= 0; i-- {
		n := g.NewBNode()
		g.Add(n, I(RDF+"first"), items[i])
		g.Add(n, I(RDF+"rest"), head)
		head = n
	}
	return head
}

// ReadList reads the items of an RDF list.
func (g *Graph) ReadList(head Term) []Term {
	var out []Term
	seen := map[Term]bool{}
	for head != I(RDF+"nil") && !seen[head] {
		seen[head] = true
		first, ok := g.Value(head, I(RDF+"first"))
		if !ok {
			break
		}
		out = append(out, first)
		if head, ok = g.Value(head, I(RDF+"rest")); !ok {
			break
		}
	}
	return out
}

// lessTerm orders terms: IRIs, then blank nodes, then literals, each by value.
func lessTerm(a, b Term) bool {
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.Value != b.Value {
		return a.Value < b.Value
	}
	if a.Datatype != b.Datatype {
		return a.Datatype < b.Datatype
	}
	return a.Lang < b.Lang
}

// lessTriple orders triples by subject, predicate, object.
func lessTriple(a, b Triple) bool {
	if a.S != b.S {
		return lessTerm(a.S, b.S)
	}
	if a.P != b.P {
		return lessTerm(a.P, b.P)
	}
	return lessTerm(a.O, b.O)
}

// QName writes an IRI as prefix:local when a bound prefix covers it, else nil-safe <iri>.
func (g *Graph) QName(iri string) (string, bool) {
	best, bestNS := "", ""
	for p, ns := range g.prefixes {
		if strings.HasPrefix(iri, ns) && len(ns) > len(bestNS) {
			best, bestNS = p, ns
		} else if strings.HasPrefix(iri, ns) && len(ns) == len(bestNS) && p < best {
			best = p
		}
	}
	if bestNS == "" {
		return "", false
	}
	local := iri[len(bestNS):]
	if !validLocal(local) {
		return "", false
	}
	return best + ":" + local, true
}

// validLocal tells whether a local name can be written in a prefixed name without escapes.
func validLocal(s string) bool {
	if s == "" {
		return true
	}
	for i, r := range s {
		ok := nameChar(r) || (r == '.' && i > 0 && i < len(s)-1)
		if !ok || (i == 0 && r == '-') {
			return false
		}
	}
	return true
}

// nameChar tells whether a rune may appear anywhere in a local name.
func nameChar(r rune) bool {
	return r == '_' || r == '-' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		r > 0x7f
}
