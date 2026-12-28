// What alignment adds to the exports: mapping axioms in OWL, an sssom mapping table, a JSON-LD context, and the
// instance graph restated in standard terms. Extras plugs them into the registry's export.

package align

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// semapv is the namespace of the mapping justifications sssom uses.
const semapv = "https://w3id.org/semapv/vocab/"

// usedPrefixes are the prefixes of the mapped terms.
func usedPrefixes(rows []Mapping) map[string]bool {
	used := map[string]bool{}
	for _, r := range rows {
		used[strings.SplitN(r.Term, ":", 2)[0]] = true
	}
	return used
}

// bindVocabularies binds the prefixes of the vocabularies the mapped terms come from, and align.
func bindVocabularies(g *rdf.Graph, reg *Registry, rows []Mapping) {
	used := usedPrefixes(rows)
	for _, v := range reg.List() {
		for p, ns := range v.Prefixes {
			if used[p] {
				g.Bind(p, ns)
			}
		}
	}
	g.Bind("align", registry.ALIGN)
}

// decimal writes a number with at least one decimal.
func decimal(x float64) string {
	s := strconv.FormatFloat(x, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// addMappings writes mappings into an OWL graph. An accepted mapping becomes a SKOS mapping assertion and, where
// the relation has one, the OWL axiom a reasoner can use (exactMatch: equivalence, broadMatch: subsumption). Every
// mapping, accepted or merely suggested, is also an annotated axiom carrying its status and confidence, so no tool
// takes a suggestion for a fact.
func addMappings(g *rdf.Graph, o *registry.Ontology, reg *Registry, rows []Mapping) int {
	bindVocabularies(g, reg, rows)
	rdfType, ann := rdf.I(rdf.RDF+"type"), rdf.I(rdf.OWL+"AnnotationProperty")
	for _, p := range []string{"confidence", "status", "decidedBy", "decidedAt", "evidence"} {
		g.Add(rdf.I(registry.ALIGN+p), rdfType, ann)
	}
	al := func(p string) rdf.Term { return rdf.I(registry.ALIGN + p) }
	n := 0
	for _, r := range rows {
		if o.Get(r.ElementID) == nil || r.Relation == "" {
			continue
		}
		s, t, pred := registry.IRI(r.ElementID), rdf.I(r.IRI), rdf.I(rdf.SKOS+r.Relation)
		if r.Status == "accepted" {
			addAccepted(g, reg, r, s, t, pred)
		}
		ax := g.NewBNode()
		g.Add(ax, rdfType, rdf.I(rdf.OWL+"Axiom"))
		g.Add(ax, rdf.I(rdf.OWL+"annotatedSource"), s)
		g.Add(ax, rdf.I(rdf.OWL+"annotatedProperty"), pred)
		g.Add(ax, rdf.I(rdf.OWL+"annotatedTarget"), t)
		g.Add(ax, al("status"), rdf.L(r.Status))
		g.Add(ax, al("confidence"), rdf.Typed(decimal(basic.Round(r.Confidence, 3)), rdf.XSD+"decimal"))
		if r.DecidedBy != nil && *r.DecidedBy != "" {
			g.Add(ax, al("decidedBy"), rdf.L(*r.DecidedBy))
			g.Add(ax, al("decidedAt"), rdf.DateTime(basic.Deref(r.DecidedAt)))
		}
		for _, w := range r.Why {
			g.Add(ax, al("evidence"), rdf.L(w))
		}
		n++
	}
	return n
}

// addAccepted writes the assertion and axiom of an accepted mapping, and names the standard term.
func addAccepted(g *rdf.Graph, reg *Registry, r Mapping, s, t, pred rdf.Term) {
	isClass := r.ElementKind == "class"
	g.Add(s, pred, t)
	switch {
	case r.Relation == "exactMatch" && isClass:
		g.Add(s, rdf.I(rdf.OWL+"equivalentClass"), t)
	case r.Relation == "exactMatch":
		g.Add(s, rdf.I(rdf.OWL+"equivalentProperty"), t)
	case r.Relation == "broadMatch" && isClass:
		g.Add(s, rdf.I(rdf.RDFS+"subClassOf"), t)
	case r.Relation == "broadMatch":
		g.Add(s, rdf.I(rdf.RDFS+"subPropertyOf"), t)
	}
	g.Add(t, rdf.I(rdf.RDFS+"label"), rdf.L(r.Label))
	if v, ok := reg.ByID[r.Vocab]; ok {
		g.Add(t, rdf.I(rdf.RDFS+"isDefinedBy"), rdf.I(v.Homepage))
	}
}

// tsvField quotes a field that holds a tab, a quote or a line break.
func tsvField(s string) string {
	if strings.ContainsAny(s, "\t\"\n\r") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// labelOf is the label of an element.
func labelOf(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return ""
}

// subjectType is the OWL type of a mapped element.
func subjectType(o *registry.Ontology, r Mapping) string {
	if r.ElementKind == "class" {
		return "owl:Class"
	}
	if p, ok := o.Properties[r.ElementID]; ok && p.Kind == "object" {
		return "owl:ObjectProperty"
	}
	return "owl:DatatypeProperty"
}

// ontCURIE is the short form of an element's IRI, which has the same encoding as in the other exports.
func ontCURIE(id string) string {
	return "ont:" + rdf.ElementName(id)
}

// sssomRow is one line of the mapping table.
func sssomRow(o *registry.Ontology, r Mapping) []string {
	just := "semapv:LexicalMatching"
	if r.Origin == "human" {
		just = "semapv:ManualMappingCuration"
	}
	comment := "suggested, not reviewed"
	if r.Status == "accepted" {
		comment = "accepted by a reviewer"
	}
	if r.Note != nil && *r.Note != "" {
		comment += ", " + *r.Note
	}
	at := basic.Deref(r.DecidedAt)
	return []string{ontCURIE(r.ElementID), labelOf(o, r.ElementID), subjectType(o, r), "skos:" + r.Relation, r.Term,
		r.Label, just, strconv.FormatFloat(r.Confidence, 'f', 2, 64), basic.Deref(r.DecidedBy), at[:min(10, len(at))],
		comment}
}

// sssom writes the mappings as an sssom table (https://w3id.org/sssom), the interchange format mapping tools
// read. today is the mapping date of the set.
func sssom(o *registry.Ontology, reg *Registry, rows []Mapping, ontNS, today string) string {
	prefixes := map[string]string{"ont": ontNS, "skos": rdf.SKOS, "semapv": semapv}
	used := usedPrefixes(rows)
	for _, v := range reg.List() {
		for p, ns := range v.Prefixes {
			if used[p] {
				prefixes[p] = ns
			}
		}
	}
	keys := make([]string, 0, len(prefixes))
	for p := range prefixes {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# curie_map:\n")
	for _, p := range keys {
		fmt.Fprintf(&b, "#   %s: \"%s\"\n", p, prefixes[p])
	}
	fmt.Fprintf(&b, "# mapping_set_id: \"%smappings\"\n# mapping_set_version: \"%s\"\n", ontNS, o.VersionString())
	b.WriteString("# license: \"https://creativecommons.org/publicdomain/zero/1.0/\"\n")
	fmt.Fprintf(&b, "# mapping_tool: \"argus align\"\n# mapping_date: \"%s\"\n", today)
	b.WriteString("subject_id\tsubject_label\tsubject_type\tpredicate_id\tobject_id\tobject_label\t" +
		"mapping_justification\tconfidence\treviewer_label\tmapping_date\tcomment\n")
	sorted := append([]Mapping(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, c := sorted[i], sorted[j]
		if a.ElementKind != c.ElementKind {
			return a.ElementKind < c.ElementKind
		}
		if la, lc := labelOf(o, a.ElementID), labelOf(o, c.ElementID); la != lc {
			return la < lc
		}
		return a.Term < c.Term
	})
	for _, r := range sorted {
		fields := sssomRow(o, r)
		for i := range fields {
			fields[i] = tsvField(fields[i])
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	return b.String()
}

// jsonKV is one key and value of an ordered JSON object.
type jsonKV struct {
	K string
	V any
}

// jsonObj is a JSON object that keeps its key order.
type jsonObj []jsonKV

// MarshalJSON writes the object in key order.
func (o jsonObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	for i, kv := range o {
		if i > 0 {
			b.WriteString(",")
		}
		k, err := marshal(kv.K)
		if err != nil {
			return nil, err
		}
		v, err := marshal(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteString(":")
		b.Write(v)
	}
	b.WriteString("}")
	return b.Bytes(), nil
}

// marshal writes JSON without HTML escapes.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// has tells whether an ordered object has a key.
func (o jsonObj) has(k string) bool {
	for _, kv := range o {
		if kv.K == k {
			return true
		}
	}
	return false
}

// contextKey names an element in a JSON-LD context: UpperCamel for classes, lowerCamel for properties.
func contextKey(label string, isClass bool) string {
	var b strings.Builder
	for w := range strings.FieldsSeq(strings.ReplaceAll(label, "-", " ")) {
		r := []rune(w)
		b.WriteString(strings.ToUpper(string(r[:1])) + string(r[1:]))
	}
	s := []rune(b.String())
	if isClass || len(s) == 0 {
		return string(s)
	}
	return string(unicode.ToLower(s[0])) + string(s[1:])
}

// bestExact picks, per element, the accepted exact (else close) match, schema.org first.
func bestExact(rows []Mapping) map[string]Mapping {
	order := map[string]int{"exactMatch": 0, "closeMatch": 1}
	rank := func(r Mapping) [2]int {
		n := 0
		if r.Vocab != "schema" {
			n = 1
		}
		return [2]int{order[r.Relation], n}
	}
	best := map[string]Mapping{}
	for _, r := range rows {
		if _, ok := order[r.Relation]; r.Status != "accepted" || !ok {
			continue
		}
		cur, ok := best[r.ElementID]
		a, c := rank(r), rank(cur)
		if !ok || a[0] < c[0] || (a[0] == c[0] && a[1] < c[1]) {
			best[r.ElementID] = r
		}
	}
	return best
}

// freeKey is a key for a property that its context does not have yet: the property's name, else with the class it
// belongs to, else also with a number.
func freeKey(ctx jsonObj, o *registry.Ontology, p *registry.PropertyDef) string {
	k := contextKey(p.Label, false)
	if !ctx.has(k) {
		return k
	}
	of := p.ID
	if c, ok := o.Classes[p.Domain]; ok {
		of = contextKey(c.Label, true)
	}
	k += "Of" + of
	free := k
	for n := 2; ctx.has(free); n++ {
		free = k + strconv.Itoa(n)
	}
	return free
}

// jsonldContext writes a JSON-LD context that names every class and property by its label and points it at the
// standard IRI where an exact or close match was accepted, and at our own IRI otherwise.
func jsonldContext(o *registry.Ontology, rows []Mapping, ontNS string) (string, error) {
	best := bestExact(rows)
	ctx := jsonObj{{"ont", ontNS}}
	for _, c := range o.ActiveClasses() {
		v := ontCURIE(c.ID)
		if b, ok := best[c.ID]; ok {
			v = b.IRI
		}
		ctx = append(ctx, jsonKV{contextKey(c.Label, true), v})
	}
	for _, p := range o.ActiveProperties("") {
		k := freeKey(ctx, o, p)
		id := ontCURIE(p.ID)
		if b, ok := best[p.ID]; ok {
			id = b.IRI
		}
		d := jsonObj{{"@id", id}}
		switch {
		case p.Kind == "object":
			d = append(d, jsonKV{"@type", "@id"})
		case p.Range == "date":
			d = append(d, jsonKV{"@type", rdf.XSD + "date"})
		case p.Range == "integer" || p.Range == "boolean":
			d = append(d, jsonKV{"@type", rdf.XSD + p.Range})
		}
		ctx = append(ctx, jsonKV{k, d})
	}
	raw, err := marshal(jsonObj{{"@context", ctx}})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return "", err
	}
	return out.String(), nil
}

// Restate returns the instance graph in standard terms: every entity also typed with the standard classes its
// class maps to (exact, close or broader), every fact repeated with the standard property.
func Restate(kb *rdf.Graph, reg *Registry, rows []Mapping) *rdf.Graph {
	g := rdf.NewGraph()
	for p, ns := range kb.Prefixes() {
		g.Bind(p, ns)
	}
	bindVocabularies(g, reg, rows)
	cls, prop := map[rdf.Term][]rdf.Term{}, map[rdf.Term][]rdf.Term{}
	for _, r := range rows {
		if r.Status != "accepted" || !slices.Contains([]string{"exactMatch", "closeMatch", "broadMatch"}, r.Relation) {
			continue
		}
		m := prop
		if r.ElementKind == "class" {
			m = cls
		}
		u := registry.IRI(r.ElementID)
		m[u] = append(m[u], rdf.I(r.IRI))
	}
	rdfType := rdf.I(rdf.RDF + "type")
	for _, t := range kb.Triples() {
		g.Add(t.S, t.P, t.O)
		if t.P == rdfType {
			for _, x := range cls[t.O] {
				g.Add(t.S, rdfType, x)
			}
			continue
		}
		for _, x := range prop[t.P] {
			g.Add(t.S, x, t.O)
		}
	}
	return g
}

// Extras plugs alignment into the registry's export: the mapping axioms of the OWL export and the sssom and
// jsonld-context formats. Review tags and the instance formats go to Next (the review and knowledge domains'
// own extras) when it is set.
type Extras struct {
	Al   *Aligner
	Next registry.Extras
}

var _ registry.Extras = (*Extras)(nil)

// bound returns the aligner bound to the context's scope and to the ontology being exported, which can be an older
// version than the one the aligner reads by itself.
func (e *Extras) bound(ctx context.Context, o *registry.Ontology) (*Aligner, error) {
	sc, ok := scope.From(ctx)
	if !ok {
		sc = e.Al.St.Scope()
	}
	a, err := e.Al.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	a.Onto = staticOntology{O: o}
	return a, nil
}

// rows returns the mappings an export carries (mappings: accepted, all, none).
func (e *Extras) rows(ctx context.Context, o *registry.Ontology, mappings string) ([]Mapping, error) {
	if mappings == "none" {
		return []Mapping{}, nil
	}
	a, err := e.bound(ctx, o)
	if err != nil {
		return nil, err
	}
	if mappings == "all" {
		return a.Mappings(ctx, "accepted", "suggested")
	}
	return a.Mappings(ctx, "accepted")
}

// ReviewTags returns the review tags of Next, else of the aligner's tag port.
func (e *Extras) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	if e.Next != nil {
		return e.Next.ReviewTags(ctx)
	}
	return e.Al.reviewTags(ctx)
}

// AddMappings writes the mappings into an OWL export.
func (e *Extras) AddMappings(ctx context.Context, g *rdf.Graph, o *registry.Ontology, mappings string) error {
	rows, err := e.rows(ctx, o, mappings)
	if err != nil {
		return err
	}
	reg, err := Vocabularies()
	if err != nil {
		return err
	}
	addMappings(g, o, reg, rows)
	return nil
}

// ExportData writes the sssom and jsonld-context formats, the instance formats go to Next.
func (e *Extras) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	review bool) (string, error) {
	switch format {
	case "sssom", "jsonld-context":
	default:
		if e.Next == nil {
			return "", registry.ErrFormat{Format: format, Needs: "the knowledge domain"}
		}
		return e.Next.ExportData(ctx, o, format, mappings, review)
	}
	rows, err := e.rows(ctx, o, mappings)
	if err != nil {
		return "", err
	}
	reg, err := Vocabularies()
	if err != nil {
		return "", err
	}
	if format == "sssom" {
		return sssom(o, reg, rows, rdf.ONT, store.Now()[:10]), nil
	}
	return jsonldContext(o, rows, rdf.ONT)
}
