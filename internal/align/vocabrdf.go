// Reading a vocabulary out of any OWL or RDFS graph (the port of vocab.from_rdf), so an operator can add one to
// <ARGUS_STATE_DIR>/vocab. The Go port reads N-Triples; terms are named prefix:local under one namespace.

package align

import (
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

// sdo and dct are the schema.org and Dublin Core namespaces from_rdf reads.
const (
	sdo = "https://schema.org/"
	dct = "http://purl.org/dc/terms/"
)

// rdfReader reads the terms of one namespace out of a graph.
type rdfReader struct {
	g      *rdf.Graph
	ns     string
	prefix string
}

// curie names an IRI of the namespace as prefix:local, false for anything else.
func (r *rdfReader) curie(t rdf.Term) (string, bool) {
	if t.Kind != rdf.IRI || !strings.HasPrefix(t.Value, r.ns) {
		return "", false
	}
	return r.prefix + ":" + t.Value[len(r.ns):], true
}

// english tells whether a literal is untagged or English.
func english(t rdf.Term) bool {
	switch t.Lang {
	case "", "en", "en-US", "en-us":
		return true
	}
	return false
}

// text returns the first predicate's text: the label as is, other texts the longest.
func (r *rdfReader) text(s rdf.Term, preds ...string) string {
	for _, p := range preds {
		var vals []rdf.Term
		for _, o := range r.g.Objects(s, rdf.I(p)) {
			if english(o) {
				vals = append(vals, o)
			}
		}
		if len(vals) == 0 {
			continue
		}
		if p == rdf.RDFS+"label" {
			return vals[0].Value
		}
		sort.SliceStable(vals, func(i, j int) bool { return len([]rune(vals[i].Value)) < len([]rune(vals[j].Value)) })
		return vals[len(vals)-1].Value
	}
	return ""
}

// refs returns the terms of the namespace a subject points at, sorted.
func (r *rdfReader) refs(s rdf.Term, preds ...string) []string {
	var out []string
	for _, p := range preds {
		for _, o := range r.g.Objects(s, rdf.I(p)) {
			if c, ok := r.curie(o); ok && !contains(out, c) {
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// retired tells whether a term is deprecated or superseded.
func (r *rdfReader) retired(s rdf.Term) bool {
	if v, ok := r.g.Value(s, rdf.I(rdf.OWL+"deprecated")); ok && strings.EqualFold(v.Value, "true") {
		return true
	}
	_, ok := r.g.Value(s, rdf.I(sdo+"supersededBy"))
	return ok
}

// term reads one class or property.
func (r *rdfReader) term(s rdf.Term, c, vid, kind string) *Term {
	label := r.text(s, rdf.RDFS+"label", rdf.SKOS+"prefLabel")
	if label == "" {
		label = c[strings.Index(c, ":")+1:]
	}
	alt := []string{}
	for _, o := range r.g.Objects(s, rdf.I(rdf.SKOS+"altLabel")) {
		if o.Value != label && !contains(alt, o.Value) {
			alt = append(alt, o.Value)
		}
	}
	sort.Strings(alt)
	t := &Term{ID: c, IRI: s.Value, Vocab: vid, Kind: kind, Label: label, Alt: alt[:min(6, len(alt))],
		Comment: Clean(r.text(s, rdf.SKOS+"definition", rdf.RDFS+"comment", dct+"description"), 420)}
	if kind == "class" {
		t.Parents = r.refs(s, rdf.RDFS+"subClassOf")
		return t
	}
	t.Parents = r.refs(s, rdf.RDFS+"subPropertyOf")
	t.Domains = r.refs(s, rdf.RDFS+"domain", sdo+"domainIncludes")
	t.Ranges = r.refs(s, rdf.RDFS+"range", sdo+"rangeIncludes")
	return t
}

// FromGraph reads the classes and properties of one namespace out of an OWL or RDFS graph, naming them
// prefix:local. Deprecated and superseded terms are left out.
func FromGraph(g *rdf.Graph, vid, name, ns, prefix string, meta ...string) *Vocabulary {
	m := append(append([]string{}, meta...), "", "", "", "")
	v := NewVocabulary(vid, name, m[0], m[1], m[2], m[3], map[string]string{prefix: ns})
	r := &rdfReader{g: g, ns: ns, prefix: prefix}
	kinds := []struct{ typ, kind string }{{rdf.OWL + "Class", "class"}, {rdf.RDFS + "Class", "class"},
		{rdf.OWL + "ObjectProperty", "property"}, {rdf.OWL + "DatatypeProperty", "property"},
		{rdf.RDF + "Property", "property"}}
	for _, k := range kinds {
		for _, s := range g.Subjects(rdf.I(rdf.RDF+"type"), rdf.I(k.typ)) {
			c, ok := r.curie(s)
			if _, seen := v.Terms[c]; !ok || seen || r.retired(s) {
				continue
			}
			v.Add(r.term(s, c, vid, k.kind))
		}
	}
	return v
}
