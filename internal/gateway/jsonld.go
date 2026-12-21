// JSON-LD output of an instance graph, in the compact shape rdflib's serializer gives with auto_compact: a context
// of every bound prefix (rdflib's default bindings included) and one node per subject.

package gateway

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

// rdflibPrefixes are the namespaces an rdflib Graph binds by default.
var rdflibPrefixes = map[string]string{
	"brick": "https://brickschema.org/schema/Brick#", "csvw": "http://www.w3.org/ns/csvw#",
	"dc": "http://purl.org/dc/elements/1.1/", "dcam": "http://purl.org/dc/dcam/", "dcat": "http://www.w3.org/ns/dcat#",
	"dcmitype": "http://purl.org/dc/dcmitype/", "dcterms": "http://purl.org/dc/terms/",
	"doap": "http://usefulinc.com/ns/doap#", "foaf": "http://xmlns.com/foaf/0.1/",
	"geo": "http://www.opengis.net/ont/geosparql#", "odrl": "http://www.w3.org/ns/odrl/2/",
	"org": "http://www.w3.org/ns/org#", "owl": rdf.OWL, "prof": "http://www.w3.org/ns/dx/prof/",
	"prov": "http://www.w3.org/ns/prov#", "qb": "http://purl.org/linked-data/cube#", "rdf": rdf.RDF, "rdfs": rdf.RDFS,
	"schema": "https://schema.org/", "sh": rdf.SH, "skos": rdf.SKOS, "sosa": "http://www.w3.org/ns/sosa/",
	"ssn": "http://www.w3.org/ns/ssn/", "time": "http://www.w3.org/2006/time#",
	"vann": "http://purl.org/vocab/vann/", "void": "http://rdfs.org/ns/void#",
	"wgs": "https://www.w3.org/2003/01/geo/wgs84_pos#", "xsd": rdf.XSD,
}

// jsonldCtx is the compacting context of a graph.
type jsonldCtx struct {
	ns map[string]string
}

// compact shortens an IRI with the longest matching prefix.
func (c jsonldCtx) compact(iri string) string {
	best, bestNS := "", ""
	for p, ns := range c.ns {
		if strings.HasPrefix(iri, ns) && len(ns) > len(bestNS) && len(iri) > len(ns) {
			best, bestNS = p, ns
		}
	}
	if best == "" {
		return iri
	}
	return best + ":" + iri[len(bestNS):]
}

// value writes one object term.
func (c jsonldCtx) value(t rdf.Term) any {
	switch t.Kind {
	case rdf.IRI:
		return map[string]any{"@id": c.compact(t.Value)}
	case rdf.BNode:
		return map[string]any{"@id": "_:" + t.Value}
	}
	if t.Lang != "" {
		return map[string]any{"@language": t.Lang, "@value": t.Value}
	}
	if t.Datatype != "" && t.Datatype != rdf.XSD+"string" {
		return map[string]any{"@type": c.compact(t.Datatype), "@value": t.Value}
	}
	return t.Value
}

// JSONLD writes a graph as compact JSON-LD, indented by one space as rdflib does.
func JSONLD(g *rdf.Graph) (string, error) {
	c := jsonldCtx{ns: map[string]string{}}
	for p, ns := range rdflibPrefixes {
		c.ns[p] = ns
	}
	for p, ns := range g.Prefixes() {
		c.ns[p] = ns
	}
	ctx := map[string]any{}
	for p, ns := range c.ns {
		ctx[p] = ns
	}
	nodes := map[rdf.Term]map[string][]any{}
	var order []rdf.Term
	for _, t := range g.Triples() {
		n, ok := nodes[t.S]
		if !ok {
			n = map[string][]any{}
			nodes[t.S] = n
			order = append(order, t.S)
		}
		if t.P.Value == rdf.RDF+"type" && t.O.Kind == rdf.IRI {
			n["@type"] = append(n["@type"], c.compact(t.O.Value))
			continue
		}
		key := c.compact(t.P.Value)
		n[key] = append(n[key], c.value(t.O))
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].Value < order[j].Value })
	graph := make([]any, 0, len(order))
	for _, s := range order {
		graph = append(graph, nodeOf(c, s, nodes[s]))
	}
	b, err := json.MarshalIndent(map[string]any{"@context": ctx, "@graph": graph}, "", " ")
	return string(b), err
}

// nodeOf writes one subject: a single value stays a value, several become a list.
func nodeOf(c jsonldCtx, s rdf.Term, props map[string][]any) map[string]any {
	id := c.compact(s.Value)
	if s.Kind == rdf.BNode {
		id = "_:" + s.Value
	}
	out := map[string]any{"@id": id}
	for k, vs := range props {
		if len(vs) == 1 {
			out[k] = vs[0]
		} else {
			out[k] = vs
		}
	}
	return out
}
