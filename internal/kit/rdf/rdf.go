// Package rdf is a small in-memory RDF graph: terms, triples, prefixes, RDF lists, deterministic Turtle and N-Triples
// output for the exports, and readers of Turtle and RDF/XML for what comes in from outside.
package rdf

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Namespaces the exports use.
const (
	RDF   = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	RDFS  = "http://www.w3.org/2000/01/rdf-schema#"
	OWL   = "http://www.w3.org/2002/07/owl#"
	XSD   = "http://www.w3.org/2001/XMLSchema#"
	SKOS  = "http://www.w3.org/2004/02/skos/core#"
	TERMS = "http://purl.org/dc/terms/"
	SH    = "http://www.w3.org/ns/shacl#"
	PROV  = "http://www.w3.org/ns/prov#"
	ONT   = "https://argus.example/ont/"
	RES   = "https://argus.example/id/"
	BT    = "https://argus.example/bitemporal#"
	REV   = "https://argus.example/review#"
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

// normDateTime writes an ISO instant with microseconds only when not zero.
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
	for _, item := range slices.Backward(items) {
		n := g.NewBNode()
		g.Add(n, I(RDF+"first"), item)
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

// validLocal tells whether a local name can be written in a prefixed name without escapes. It takes what the reader
// takes, but for the colon, which is legal in Turtle and refused by older readers.
func validLocal(s string) bool {
	if s == "" {
		return true
	}
	for i, r := range s {
		if r == ':' || !localRune(r, i == 0) || r == '.' && i == len(s)-1 {
			return false
		}
	}
	return true
}

// IRIs: the one an ontology element has in every export, and resolving a reference against a base (RFC 3986, section
// 5), without the escaping net/url does.

// iriParts splits an IRI into scheme, authority, path, query and fragment (RFC 3986, appendix B).
var iriParts = regexp.MustCompile(`^(([A-Za-z][A-Za-z0-9+.-]*):)?(//([^/?#]*))?([^?#]*)(\?([^#]*))?(#(.*))?$`)

// resolveIRI resolves a reference against a base. An absolute reference is kept as it is written.
func resolveIRI(base, ref string) string {
	r := iriParts.FindStringSubmatch(ref)
	if r == nil || r[1] != "" || base == "" {
		return ref
	}
	b := iriParts.FindStringSubmatch(base)
	if b == nil {
		return ref
	}
	authority, path, query := b[3], b[5], b[6]
	switch {
	case r[3] != "":
		authority, path, query = r[3], dotless(r[5]), r[6]
	case r[5] == "" && r[6] != "":
		query = r[6]
	case strings.HasPrefix(r[5], "/"):
		path, query = dotless(r[5]), r[6]
	case r[5] != "":
		path, query = dotless(merged(authority, path, r[5])), r[6]
	}
	return b[1] + authority + path + query + r[8]
}

// merged puts a relative path in the folder of the base path.
func merged(authority, base, ref string) string {
	if authority != "" && base == "" {
		return "/" + ref
	}
	return base[:strings.LastIndexByte(base, '/')+1] + ref
}

// dotless removes the "." and ".." segments of a path.
func dotless(path string) string {
	var out []string
	segs := strings.Split(path, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		switch s {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 1 || len(out) == 1 && out[0] != "" {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return strings.Join(out, "/")
}

const (
	// maxName is the longest namespace or base, which is repeated in every name under it.
	maxName = 2000
	// maxNames is how much text the names of a document may take that are longer than what is written there.
	maxNames = 64 << 20
)

// errNames is the answer to a document with more.
var errNames = errors.New("the names of the document take more than " + strconv.Itoa(maxNames>>20) + " MB")

// names keeps each name that a reader puts together from a namespace or a base once, and counts them. A short document
// can name a long namespace any number of times.
type names struct {
	made map[string]string
	size int
}

// keep returns the one copy of a name.
func (n *names) keep(name string) (string, error) {
	if known, ok := n.made[name]; ok {
		return known, nil
	}
	if err := n.count(len(name)); err != nil {
		return "", err
	}
	if n.made == nil {
		n.made = map[string]string{}
	}
	n.made[name] = name
	return name, nil
}

// count adds text to the names.
func (n *names) count(letters int) error {
	if n.size += letters; n.size > maxNames {
		return errNames
	}
	return nil
}

// resolve is resolveIRI for the reference of a document. One that is absolute is in the document already.
func (n *names) resolve(base, ref string) (string, error) {
	iri := resolveIRI(base, ref)
	if iri == ref {
		return ref, nil
	}
	return n.keep(iri)
}

// NotInID tells whether a character may not stand in the id of a new element: those an IRI cannot have, and the
// percent sign, which encodes them there.
func NotInID(c rune) bool {
	return c == '%' || notInIRI(c)
}

// Element is the IRI of a class or property.
func Element(id string) Term {
	return I(ONT + ElementName(id))
}

// ElementName is what follows the namespace in the IRI of a class or property. No two ids share one: characters that
// an IRI cannot have are percent-encoded, and so is the percent sign. ElementID reads it back.
func ElementName(id string) string {
	return encode(id, NotInID)
}

// ElementID is the id of the class or property with a name made by ElementName. A percent sign that encodes nothing
// stays as it is.
func ElementID(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '%' && i+2 < len(name) && isHex(name[i+1]) && isHex(name[i+2]) {
			c, _ := strconv.ParseUint(name[i+1:i+3], 16, 8)
			b.WriteByte(byte(c))
			i += 2
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

// encode percent-encodes the characters that are to go. All of them are ASCII.
func encode(s string, goes func(rune) bool) string {
	if !strings.ContainsFunc(s, goes) {
		return s
	}
	var b strings.Builder
	for _, c := range s {
		if goes(c) {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

// JSON-LD output of an instance graph, in the compact shape rdflib's serializer gives with auto_compact: a context
// of every bound prefix (rdflib's default bindings included) and one node per subject.

// rdflibPrefixes are the namespaces an rdflib Graph binds by default.
var rdflibPrefixes = map[string]string{
	"brick": "https://brickschema.org/schema/Brick#", "csvw": "http://www.w3.org/ns/csvw#",
	"dc": "http://purl.org/dc/elements/1.1/", "dcam": "http://purl.org/dc/dcam/", "dcat": "http://www.w3.org/ns/dcat#",
	"dcmitype": "http://purl.org/dc/dcmitype/", "dcterms": "http://purl.org/dc/terms/",
	"doap": "http://usefulinc.com/ns/doap#", "foaf": "http://xmlns.com/foaf/0.1/",
	"geo": "http://www.opengis.net/ont/geosparql#", "odrl": "http://www.w3.org/ns/odrl/2/",
	"org": "http://www.w3.org/ns/org#", "owl": OWL, "prof": "http://www.w3.org/ns/dx/prof/",
	"prov": "http://www.w3.org/ns/prov#", "qb": "http://purl.org/linked-data/cube#", "rdf": RDF, "rdfs": RDFS,
	"schema": "https://schema.org/", "sh": SH, "skos": SKOS, "sosa": "http://www.w3.org/ns/sosa/",
	"ssn": "http://www.w3.org/ns/ssn/", "time": "http://www.w3.org/2006/time#",
	"vann": "http://purl.org/vocab/vann/", "void": "http://rdfs.org/ns/void#",
	"wgs": "https://www.w3.org/2003/01/geo/wgs84_pos#", "xsd": XSD,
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
func (c jsonldCtx) value(t Term) any {
	switch t.Kind {
	case IRI:
		return map[string]any{"@id": c.compact(t.Value)}
	case BNode:
		return map[string]any{"@id": "_:" + t.Value}
	}
	if t.Lang != "" {
		return map[string]any{"@language": t.Lang, "@value": t.Value}
	}
	if t.Datatype != "" && t.Datatype != XSD+"string" {
		return map[string]any{"@type": c.compact(t.Datatype), "@value": t.Value}
	}
	return t.Value
}

// JSONLD writes a graph as compact JSON-LD, indented by one space as rdflib does.
func JSONLD(g *Graph) (string, error) {
	c := jsonldCtx{ns: map[string]string{}}
	maps.Copy(c.ns, rdflibPrefixes)
	maps.Copy(c.ns, g.Prefixes())
	ctx := map[string]any{}
	for p, ns := range c.ns {
		ctx[p] = ns
	}
	nodes := map[Term]map[string][]any{}
	var order []Term
	for _, t := range g.Triples() {
		n, ok := nodes[t.S]
		if !ok {
			n = map[string][]any{}
			nodes[t.S] = n
			order = append(order, t.S)
		}
		if t.P.Value == RDF+"type" && t.O.Kind == IRI {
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
func nodeOf(c jsonldCtx, s Term, props map[string][]any) map[string]any {
	id := c.compact(s.Value)
	if s.Kind == BNode {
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

// Reading RDF/XML (RDF 1.1), the format most OWL files are published in. The W3C test suite runs against it.

// names of the RDF namespace with a meaning in the syntax.
var (
	syntaxNames = []string{"RDF", "ID", "about", "parseType", "resource", "nodeID", "datatype"}
	oldNames    = []string{"aboutEach", "aboutEachPrefix", "bagID"}
	bareNames   = []string{"ID", "about", "resource", "parseType", "type"}
)

// xmlReader turns XML elements into triples.
type xmlReader struct {
	g     *Graph
	nodes map[string]Term
	ids   map[string]bool
	names names
	err   error // what is wrong with the names, said when the document is read
}

// name is a term for a name put together from its namespace.
func (x *xmlReader) name(space, local string) Term {
	return x.checked(x.names.keep(space + local))
}

// resolve is a term for a reference.
func (x *xmlReader) resolve(base, ref string) Term {
	return x.checked(x.names.resolve(base, ref))
}

// checked is a term for a name, and keeps the first error.
func (x *xmlReader) checked(name string, err error) Term {
	if x.err == nil {
		x.err = err
	}
	return I(name)
}

// ReadRDFXML reads an RDF/XML document. Relative IRIs resolve against base.
func ReadRDFXML(text, base string) (*Graph, error) {
	root, err := parseXML(strings.TrimPrefix(text, "\ufeff"), base)
	if err != nil {
		return nil, err
	}
	x := &xmlReader{g: NewGraph(), nodes: map[string]Term{}, ids: map[string]bool{}}
	for p, ns := range root.scope.names {
		if p != "xml" {
			x.g.Bind(p, ns)
		}
	}
	err = x.document(root)
	if x.err != nil {
		return nil, x.err
	}
	if err != nil {
		return nil, err
	}
	return x.g, nil
}

// document reads the nodes of a document, which may be a single one.
func (x *xmlReader) document(root *element) error {
	if x.name(root.space, root.local) != I(RDF+"RDF") {
		_, err := x.node(root)
		return err
	}
	if strings.TrimSpace(root.text()) != "" {
		return fmt.Errorf("there is text directly inside %s", root.raw)
	}
	for _, e := range root.elements() {
		if _, err := x.node(e); err != nil {
			return err
		}
	}
	return nil
}

// syntax splits the attributes of an element into those of the syntax, by local name, and those that say something.
func syntax(e *element) (map[string]string, []attr, error) {
	known, said := map[string]string{}, []attr{}
	for _, a := range e.attrs {
		if a.space == "" && slices.Contains(bareNames, a.local) {
			a.space = RDF
		}
		switch {
		case a.space == xmlNS || a.space == "" && strings.HasPrefix(strings.ToLower(a.local), "xml"):
		case a.space == "":
			return nil, nil, fmt.Errorf("the attribute %s of %s has no namespace", a.raw, e.raw)
		case a.space != RDF:
			said = append(said, a)
		case slices.Contains(oldNames, a.local) || slices.Contains([]string{"RDF", "li", "Description"}, a.local):
			return nil, nil, fmt.Errorf("the attribute %s is not allowed on %s", a.raw, e.raw)
		case slices.Contains(syntaxNames, a.local):
			known[a.local] = a.value
		default:
			said = append(said, a)
		}
	}
	return known, said, nil
}

// only refuses syntax attributes other than the allowed ones.
func only(e *element, known map[string]string, allowed ...string) error {
	for k := range known {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("rdf:%s is not allowed on %s here", k, e.raw)
		}
	}
	return nil
}

// reserved tells whether an element has a name that belongs to the syntax, or one more that is not allowed.
func reserved(e *element, more string) bool {
	return e.space == RDF && (slices.Contains(syntaxNames, e.local) || slices.Contains(oldNames, e.local) ||
		e.local == more)
}

// ncName tells whether a string is a name without a colon.
func ncName(s string) bool {
	for i, c := range s {
		if i == 0 && !pnStart(c) && c != '_' || !pnChar(c) && c != '.' {
			return false
		}
	}
	return s != ""
}

// id is the IRI an rdf:ID stands for. The same ID cannot be used twice.
func (x *xmlReader) id(e *element, v string) (Term, error) {
	iri := x.resolve(e.base, "#"+v)
	if x.err != nil {
		return iri, x.err
	}
	if !ncName(v) || x.ids[iri.Value] {
		return Term{}, fmt.Errorf("rdf:ID %q is not a name, or is used twice", v)
	}
	x.ids[iri.Value] = true
	return iri, nil
}

// nodeID is the blank node an rdf:nodeID stands for.
func (x *xmlReader) nodeID(v string) (Term, error) {
	if !ncName(v) {
		return Term{}, fmt.Errorf("rdf:nodeID %q is not a name", v)
	}
	if _, ok := x.nodes[v]; !ok {
		x.nodes[v] = x.g.NewBNode()
	}
	return x.nodes[v], nil
}

// node reads a node element and returns what it stands for.
func (x *xmlReader) node(e *element) (Term, error) {
	if reserved(e, "li") {
		return Term{}, fmt.Errorf("%s cannot be a node", e.raw)
	}
	known, said, err := syntax(e)
	if err != nil {
		return Term{}, err
	}
	if err := only(e, known, "ID", "about", "nodeID"); err != nil {
		return Term{}, err
	}
	s, err := x.naming(e, known)
	if err != nil {
		return s, err
	}
	if t := x.name(e.space, e.local); t != I(RDF+"Description") {
		x.g.Add(s, I(RDF+"type"), t)
	}
	x.say(e, s, said)
	return s, x.properties(e, s)
}

// naming finds the term a node element describes.
func (x *xmlReader) naming(e *element, known map[string]string) (Term, error) {
	if len(known) > 1 {
		return Term{}, fmt.Errorf("%s has more than one name", e.raw)
	}
	if v, ok := known["ID"]; ok {
		return x.id(e, v)
	}
	if v, ok := known["nodeID"]; ok {
		return x.nodeID(v)
	}
	if v, ok := known["about"]; ok {
		return x.resolve(e.base, v), nil
	}
	return x.g.NewBNode(), nil
}

// say adds what the attributes of an element say about a subject.
func (x *xmlReader) say(e *element, s Term, said []attr) {
	for _, a := range said {
		p := x.name(a.space, a.local)
		if p == I(RDF+"type") {
			x.g.Add(s, p, x.resolve(e.base, a.value))
			continue
		}
		x.g.Add(s, p, Term{Kind: Literal, Value: a.value, Lang: e.lang})
	}
}

// properties reads the property elements of a node.
func (x *xmlReader) properties(e *element, s Term) error {
	if strings.TrimSpace(e.text()) != "" {
		return fmt.Errorf("there is text directly inside %s", e.raw)
	}
	li := 0
	for _, p := range e.elements() {
		if reserved(p, "Description") {
			return fmt.Errorf("%s cannot be a property", p.raw)
		}
		pred := x.name(p.space, p.local)
		if pred == I(RDF+"li") {
			li++
			pred = I(RDF + "_" + strconv.Itoa(li))
		}
		if err := x.property(p, s, pred); err != nil {
			return err
		}
	}
	return nil
}

// property reads one property element, and its reification when it has an rdf:ID.
func (x *xmlReader) property(p *element, s, pred Term) error {
	known, said, err := syntax(p)
	if err != nil {
		return err
	}
	o, err := x.value(p, known, said)
	if err != nil {
		return err
	}
	x.g.Add(s, pred, o)
	v, ok := known["ID"]
	if !ok {
		return nil
	}
	r, err := x.id(p, v)
	if err != nil {
		return err
	}
	x.g.Add(r, I(RDF+"type"), I(RDF+"Statement"))
	x.g.Add(r, I(RDF+"subject"), s)
	x.g.Add(r, I(RDF+"predicate"), pred)
	x.g.Add(r, I(RDF+"object"), o)
	return nil
}

// value reads what a property element says: a node, a literal, or what rdf:parseType asks for.
func (x *xmlReader) value(p *element, known map[string]string, said []attr) (Term, error) {
	if _, ok := known["parseType"]; ok {
		return x.parsed(p, known, said)
	}
	if err := only(p, known, "ID", "resource", "nodeID", "datatype"); err != nil {
		return Term{}, err
	}
	_, resource := known["resource"]
	_, node := known["nodeID"]
	dt, typed := known["datatype"]
	kids := p.elements()
	if resource || node || len(said) > 0 {
		if typed || len(kids) > 0 || strings.TrimSpace(p.text()) != "" {
			return Term{}, fmt.Errorf("%s has content and attributes that say what it refers to", p.raw)
		}
		return x.reference(p, known, said)
	}
	if len(kids) == 0 {
		return x.textValue(p, dt), nil
	}
	if len(kids) > 1 || typed || strings.TrimSpace(p.text()) != "" {
		return Term{}, fmt.Errorf("%s must hold one node or text", p.raw)
	}
	return x.node(kids[0])
}

// textValue is the literal a property element with text holds.
func (x *xmlReader) textValue(p *element, datatype string) Term {
	if datatype == "" {
		return Term{Kind: Literal, Value: p.text(), Lang: p.lang}
	}
	if t := x.resolve(p.base, datatype); t != I(XSD+"string") {
		return Typed(p.text(), t.Value)
	}
	return L(p.text())
}

// reference reads an empty property element that names its object or describes it with attributes.
func (x *xmlReader) reference(p *element, known map[string]string, said []attr) (Term, error) {
	v, resource := known["resource"]
	id, node := known["nodeID"]
	o := x.g.NewBNode()
	switch {
	case resource && node:
		return o, fmt.Errorf("%s has rdf:resource and rdf:nodeID", p.raw)
	case resource:
		o = x.resolve(p.base, v)
	case node:
		var err error
		if o, err = x.nodeID(id); err != nil {
			return o, err
		}
	}
	x.say(p, o, said)
	return o, nil
}

// parsed reads the content of a property element the way its rdf:parseType asks for.
func (x *xmlReader) parsed(p *element, known map[string]string, said []attr) (Term, error) {
	if err := only(p, known, "ID", "parseType"); err != nil {
		return Term{}, err
	}
	if len(said) > 0 {
		return Term{}, fmt.Errorf("%s has rdf:parseType and other attributes", p.raw)
	}
	switch known["parseType"] {
	case "Resource":
		n := x.g.NewBNode()
		return n, x.properties(p, n)
	case "Collection":
		if strings.TrimSpace(p.text()) != "" {
			return Term{}, fmt.Errorf("there is text directly inside %s", p.raw)
		}
		var items []Term
		for _, e := range p.elements() {
			n, err := x.node(e)
			if err != nil {
				return n, err
			}
			items = append(items, n)
		}
		return x.g.List(items), nil
	}
	var b strings.Builder
	p.inner(&b, nil)
	return Typed(b.String(), RDF+"XMLLiteral"), x.names.count(b.Len())
}

// Reading Turtle (RDF 1.1), which N-Triples is a part of. The W3C test suite runs against it.

// maxDepth bounds nested blank nodes and lists.
const maxDepth = 500

// reader reads one Turtle document.
type reader struct {
	s      string
	i      int
	base   string
	g      *Graph
	prefix map[string]string
	labels map[string]Term
	names  names
	depth  int
	said   bool
}

// ReadTurtle reads a Turtle or N-Triples document. Relative IRIs resolve against base.
func ReadTurtle(text, base string) (*Graph, error) {
	r := &reader{s: strings.TrimPrefix(text, "\ufeff"), base: base, g: NewGraph(), prefix: map[string]string{},
		labels: map[string]Term{}}
	if !utf8.ValidString(text) {
		return nil, fmt.Errorf("the document is not UTF-8")
	}
	for {
		r.space()
		if r.i >= len(r.s) {
			break
		}
		if err := r.statement(); err != nil {
			line := 1 + strings.Count(r.s[:min(r.i, len(r.s))], "\n")
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
	}
	for p, ns := range r.prefix {
		r.g.Bind(p, ns)
	}
	return r.g, nil
}

// space skips white space and comments.
func (r *reader) space() {
	for r.i < len(r.s) {
		switch r.s[r.i] {
		case ' ', '\t', '\r', '\n':
			r.i++
		case '#':
			end := strings.IndexAny(r.s[r.i:], "\r\n")
			if end < 0 {
				r.i = len(r.s)
				return
			}
			r.i += end
		default:
			return
		}
	}
}

// peek is the next byte, 0 at the end.
func (r *reader) peek() byte {
	if r.i < len(r.s) {
		return r.s[r.i]
	}
	return 0
}

// expect reads one character after white space.
func (r *reader) expect(c byte) error {
	r.space()
	if r.peek() != c {
		return fmt.Errorf("%q is expected, not %s", c, r.near())
	}
	r.i++
	return nil
}

// near quotes what comes next, for messages.
func (r *reader) near() string {
	if r.i >= len(r.s) {
		return "the end"
	}
	rest := []rune(r.s[r.i:min(len(r.s), r.i+60)])
	return fmt.Sprintf("%q", string(rest[:min(len(rest), 15)]))
}

// word reads a keyword, folded ignores its case. The keyword must end where a name would.
func (r *reader) word(w string, folded bool) bool {
	if len(r.s)-r.i < len(w) {
		return false
	}
	got := r.s[r.i : r.i+len(w)]
	if got != w && (!folded || !strings.EqualFold(got, w)) {
		return false
	}
	if next, _ := utf8.DecodeRuneInString(r.s[r.i+len(w):]); r.i+len(w) < len(r.s) && (pnChar(next) || next == ':') {
		return false
	}
	r.i += len(w)
	return true
}

// statement reads a directive or the triples of one subject.
func (r *reader) statement() error {
	switch {
	case r.word("@prefix", false):
		return r.prefixDecl(true)
	case r.word("@base", false):
		return r.baseDecl(true)
	case r.word("PREFIX", true):
		return r.prefixDecl(false)
	case r.word("BASE", true):
		return r.baseDecl(false)
	}
	if err := r.triples(); err != nil {
		return err
	}
	return r.expect('.')
}

// prefixDecl reads the rest of a prefix directive.
func (r *reader) prefixDecl(dot bool) error {
	r.space()
	name := r.takePrefix()
	if r.peek() != ':' {
		return fmt.Errorf("a prefix is expected, not %s", r.near())
	}
	r.i++
	r.space()
	iri, err := r.iriRef()
	if err != nil {
		return err
	}
	if len(iri) > maxName {
		return fmt.Errorf("the namespace of %s: is longer than %d letters", name, maxName)
	}
	r.prefix[name] = iri
	if dot {
		return r.expect('.')
	}
	return nil
}

// baseDecl reads the rest of a base directive.
func (r *reader) baseDecl(dot bool) error {
	r.space()
	iri, err := r.iriRef()
	if err != nil {
		return err
	}
	if len(iri) > maxName {
		return fmt.Errorf("the base is longer than %d letters", maxName)
	}
	r.base = iri
	if dot {
		return r.expect('.')
	}
	return nil
}

// triples reads a subject and what is said about it.
func (r *reader) triples() error {
	if r.peek() == '[' {
		s, err := r.anonymous()
		if err != nil {
			return err
		}
		if r.space(); r.peek() == '.' {
			return r.bare()
		}
		return r.predicates(s)
	}
	s, err := r.subject()
	if err != nil {
		return err
	}
	return r.predicates(s)
}

// bare allows a blank node property list to stand alone when it says something.
func (r *reader) bare() error {
	if r.said {
		return nil
	}
	return fmt.Errorf("an empty blank node needs a predicate")
}

// subject reads an IRI, a blank node label or a list.
func (r *reader) subject() (Term, error) {
	switch r.peek() {
	case '(':
		return r.collection()
	case '_':
		return r.blank()
	}
	return r.iri()
}

// predicates reads `p o, o ; p o` about a subject.
func (r *reader) predicates(s Term) error {
	for {
		r.space()
		p, err := r.verb()
		if err != nil {
			return err
		}
		if err := r.objectList(s, p); err != nil {
			return err
		}
		more := false
		for r.space(); r.peek() == ';'; r.space() {
			r.i++
			more = true
		}
		if c := r.peek(); !more || c == '.' || c == ']' || c == 0 {
			return nil
		}
	}
}

// verb reads a predicate.
func (r *reader) verb() (Term, error) {
	if r.word("a", false) {
		return I(RDF + "type"), nil
	}
	return r.iri()
}

// objectList reads "o, o".
func (r *reader) objectList(s, p Term) error {
	for {
		r.space()
		o, err := r.object()
		if err != nil {
			return err
		}
		r.g.Add(s, p, o)
		if r.space(); r.peek() != ',' {
			return nil
		}
		r.i++
	}
}

// object reads any term.
func (r *reader) object() (Term, error) {
	switch c := r.peek(); {
	case c == '[':
		return r.anonymous()
	case c == '(':
		return r.collection()
	case c == '_':
		return r.blank()
	case c == '"' || c == '\'':
		return r.literal()
	case c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.':
		return r.number()
	}
	for _, b := range []string{"true", "false"} {
		if r.word(b, false) {
			return Typed(b, XSD+"boolean"), nil
		}
	}
	return r.iri()
}

// enter counts nesting.
func (r *reader) enter() error {
	if r.depth++; r.depth > maxDepth {
		return fmt.Errorf("nested more than %d deep", maxDepth)
	}
	return nil
}

// anonymous reads [ ... ].
func (r *reader) anonymous() (Term, error) {
	if err := r.enter(); err != nil {
		return Term{}, err
	}
	defer func() { r.depth-- }()
	r.i++
	n := r.g.NewBNode()
	if r.space(); r.peek() == ']' {
		r.i++
		r.said = false
		return n, nil
	}
	if err := r.predicates(n); err != nil {
		return n, err
	}
	r.said = true
	return n, r.expect(']')
}

// collection reads ( ... ).
func (r *reader) collection() (Term, error) {
	if err := r.enter(); err != nil {
		return Term{}, err
	}
	defer func() { r.depth-- }()
	r.i++
	var items []Term
	for r.space(); r.peek() != ')'; r.space() {
		o, err := r.object()
		if err != nil {
			return o, err
		}
		items = append(items, o)
	}
	r.i++
	return r.g.List(items), nil
}

// blank reads _:label.
func (r *reader) blank() (Term, error) {
	if !strings.HasPrefix(r.s[r.i:], "_:") {
		return Term{}, fmt.Errorf("a blank node label is expected, not %s", r.near())
	}
	start := r.i + 2
	end := start
	for end < len(r.s) {
		c, n := utf8.DecodeRuneInString(r.s[end:])
		digit := c >= '0' && c <= '9'
		if end == start && !pnStart(c) && c != '_' && !digit || end > start && !pnChar(c) && c != '.' {
			break
		}
		end += n
	}
	label := strings.TrimRight(r.s[start:end], ".")
	if label == "" {
		return Term{}, fmt.Errorf("a blank node label is expected, not %s", r.near())
	}
	r.i = start + len(label)
	if _, ok := r.labels[label]; !ok {
		r.labels[label] = r.g.NewBNode()
	}
	return r.labels[label], nil
}

// The terms of Turtle: IRIs, prefixed names, strings and numbers.

// pnStart tells whether a rune may start a name (PN_CHARS_BASE).
func pnStart(c rune) bool {
	if c < 0x80 {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for _, x := range [][2]rune{{0xC0, 0xD6}, {0xD8, 0xF6}, {0xF8, 0x2FF}, {0x370, 0x37D}, {0x37F, 0x1FFF},
		{0x200C, 0x200D}, {0x2070, 0x218F}, {0x2C00, 0x2FEF}, {0x3001, 0xD7FF}, {0xF900, 0xFDCF}, {0xFDF0, 0xFFFD},
		{0x10000, 0xEFFFF}} {
		if c >= x[0] && c <= x[1] {
			return true
		}
	}
	return false
}

// pnChar tells whether a rune may be inside a name (PN_CHARS).
func pnChar(c rune) bool {
	return pnStart(c) || c == '_' || c == '-' || c >= '0' && c <= '9' || c == 0xB7 || c >= 0x300 && c <= 0x36F ||
		c >= 0x203F && c <= 0x2040
}

// takePrefix reads the part of a prefixed name before its colon, which may be empty.
func (r *reader) takePrefix() string {
	end := r.i
	for end < len(r.s) {
		c, n := utf8.DecodeRuneInString(r.s[end:])
		if end == r.i && !pnStart(c) || end > r.i && !pnChar(c) && c != '.' {
			break
		}
		end += n
	}
	name := r.s[r.i:end]
	if strings.HasSuffix(name, ".") {
		return ""
	}
	r.i = end
	return name
}

// iri reads <...> or a prefixed name.
func (r *reader) iri() (Term, error) {
	if r.peek() == '<' {
		v, err := r.iriRef()
		return I(v), err
	}
	from := r.i
	name := r.takePrefix()
	if r.peek() != ':' {
		r.i = from
		return Term{}, fmt.Errorf("a term is expected, not %s", r.near())
	}
	r.i++
	ns, ok := r.prefix[name]
	if !ok {
		return Term{}, fmt.Errorf("the prefix %q is not declared", name)
	}
	local, err := r.local()
	if err != nil {
		return Term{}, err
	}
	v, err := r.names.keep(ns + local)
	return I(v), err
}

// iriRef reads <...>, resolved against the base.
func (r *reader) iriRef() (string, error) {
	if r.peek() != '<' {
		return "", fmt.Errorf("an IRI is expected, not %s", r.near())
	}
	var b strings.Builder
	for i := r.i + 1; i < len(r.s); {
		c := r.s[i]
		switch {
		case c == '>':
			r.i = i + 1
			return r.names.resolve(r.base, b.String())
		case c == '\\':
			v, n, err := uescape(r.s[i:])
			if err != nil {
				return "", err
			}
			if notInIRI(v) {
				return "", fmt.Errorf("%q cannot be in an IRI", v)
			}
			b.WriteRune(v)
			i += n
		case c <= ' ' || strings.IndexByte("<\"{}|^`", c) >= 0:
			return "", fmt.Errorf("%q cannot be in an IRI", c)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", fmt.Errorf("an IRI is not closed")
}

// uescape reads \uXXXX or \UXXXXXXXX and its length.
func uescape(s string) (rune, int, error) {
	size := 0
	if strings.HasPrefix(s, `\u`) {
		size = 4
	} else if strings.HasPrefix(s, `\U`) {
		size = 8
	}
	if size == 0 || len(s) < 2+size {
		return 0, 0, fmt.Errorf("bad escape %.10q", s)
	}
	v, err := strconv.ParseUint(s[2:2+size], 16, 32)
	if err != nil || !utf8.ValidRune(rune(v)) {
		return 0, 0, fmt.Errorf("bad escape %.10q", s)
	}
	return rune(v), 2 + size, nil
}

// local reads the part of a prefixed name after its colon.
func (r *reader) local() (string, error) {
	var b strings.Builder
	start, dots := r.i, 0
	for r.i < len(r.s) {
		c, n := utf8.DecodeRuneInString(r.s[r.i:])
		switch {
		case c == '%':
			if len(r.s)-r.i < 3 || !isHex(r.s[r.i+1]) || !isHex(r.s[r.i+2]) {
				return "", fmt.Errorf("bad escape %s", r.near())
			}
			n = 3
			b.WriteString(r.s[r.i : r.i+3])
		case c == '\\':
			if r.i+1 >= len(r.s) || strings.IndexByte("_~.-!$&'()*+,;=/?#@%", r.s[r.i+1]) < 0 {
				return "", fmt.Errorf("bad escape %s", r.near())
			}
			n = 2
			b.WriteByte(r.s[r.i+1])
		case localRune(c, r.i == start):
			b.WriteRune(c)
		default:
			r.i -= dots
			return b.String()[:b.Len()-dots], nil
		}
		r.i += n
		if dots++; c != '.' {
			dots = 0
		}
	}
	r.i -= dots
	return b.String()[:b.Len()-dots], nil
}

// localRune tells whether a rune may stand unescaped in a local name, at its start or later.
func localRune(c rune, first bool) bool {
	if pnStart(c) || c == '_' || c == ':' || c >= '0' && c <= '9' {
		return true
	}
	return !first && (pnChar(c) || c == '.')
}

// isHex tells whether a byte is a hexadecimal digit.
func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

var (
	numberRe = regexp.MustCompile(`^[+-]?(\d+\.\d*[eE][+-]?\d+|\.?\d+[eE][+-]?\d+|\d*\.\d+|\d+)`)
	langRe   = regexp.MustCompile(`^@[a-zA-Z]+(-[a-zA-Z0-9]+)*`)
)

// number reads an integer, decimal or double.
func (r *reader) number() (Term, error) {
	v := numberRe.FindString(r.s[r.i:])
	if v == "" {
		return Term{}, fmt.Errorf("a number is expected, not %s", r.near())
	}
	r.i += len(v)
	switch {
	case strings.ContainsAny(v, "eE"):
		return Typed(v, XSD+"double"), nil
	case strings.Contains(v, "."):
		return Typed(v, XSD+"decimal"), nil
	}
	return Typed(v, XSD+"integer"), nil
}

// literal reads a string with its language or datatype. A string typed xsd:string is a plain one.
func (r *reader) literal() (Term, error) {
	v, err := r.quoted()
	if err != nil {
		return Term{}, err
	}
	t := L(v)
	switch {
	case strings.HasPrefix(r.s[r.i:], "^^"):
		r.i += 2
		dt, err := r.iri()
		if err != nil {
			return t, err
		}
		if dt.Value != XSD+"string" {
			t.Datatype = dt.Value
		}
	case r.peek() == '@':
		tag := langRe.FindString(r.s[r.i:])
		if tag == "" {
			return t, fmt.Errorf("a language tag is expected, not %s", r.near())
		}
		r.i += len(tag)
		t.Lang = strings.ToLower(tag[1:])
	}
	return t, nil
}

// quoted reads a string in any of the four kinds of quotes.
func (r *reader) quoted() (string, error) {
	q := r.s[r.i : r.i+1]
	long := strings.HasPrefix(r.s[r.i:], q+q+q)
	if long {
		q = q + q + q
	}
	var b strings.Builder
	for i := r.i + len(q); i < len(r.s); {
		switch c := r.s[i]; {
		case strings.HasPrefix(r.s[i:], q):
			r.i = i + len(q)
			return b.String(), nil
		case c == '\\':
			v, n, err := escaped(r.s[i:])
			if err != nil {
				return "", err
			}
			b.WriteRune(v)
			i += n
		case !long && (c == '\n' || c == '\r'):
			return "", fmt.Errorf("a string is not closed on its line")
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", fmt.Errorf("a string is not closed")
}

// escaped reads one escape sequence of a string and its length.
func escaped(s string) (rune, int, error) {
	if len(s) > 1 {
		if at := strings.IndexByte(`tbnrf"'\`, s[1]); at >= 0 {
			return rune("\t\b\n\r\f\"'\\"[at]), 2, nil
		}
	}
	return uescape(s)
}

// Serialising graphs: Turtle (prefixed, subjects sorted, single-use blank nodes nested and lists as collections)
// and N-Triples, both deterministic.

// NTriples writes the graph as sorted N-Triples.
func (g *Graph) NTriples() string {
	var b strings.Builder
	for _, t := range g.Triples() {
		b.WriteString(ntTerm(t.S) + " " + ntTerm(t.P) + " " + ntTerm(t.O) + " .\n")
	}
	return b.String()
}

// ntTerm writes one term in N-Triples.
func ntTerm(t Term) string {
	switch t.Kind {
	case IRI:
		return iriRef(t.Value)
	case BNode:
		return "_:" + t.Value
	}
	s := quote(t.Value)
	if t.Lang != "" {
		return s + "@" + t.Lang
	}
	if t.Datatype != "" {
		return s + "^^" + iriRef(t.Datatype)
	}
	return s
}

// notInIRI tells whether a character may not stand in an IRI.
func notInIRI(c rune) bool {
	return c <= ' ' || strings.ContainsRune("<>\"{}|^`\\", c)
}

// iriRef writes <...>. A character that an IRI cannot have is percent-encoded: Turtle has no other way to write it,
// since a \u escape of such a character is an error there too. A percent sign stays, it belongs to the IRI.
func iriRef(v string) string {
	return "<" + encode(v, notInIRI) + ">"
}

// escapes are what both formats need inside a string literal.
var escapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// quote writes a string literal.
func quote(s string) string {
	return `"` + escapes.Replace(s) + `"`
}

// Turtle writes the graph as Turtle.
func (g *Graph) Turtle() string {
	w := turtle{g: g, inline: g.inlineable(), used: map[string]bool{}}
	var body strings.Builder
	for _, s := range w.subjects() {
		body.WriteString(w.subject(s))
	}
	var head strings.Builder
	var prefixes []string
	for p := range w.used {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	for _, p := range prefixes {
		fmt.Fprintf(&head, "@prefix %s: %s .\n", p, iriRef(g.prefixes[p]))
	}
	if head.Len() > 0 {
		head.WriteString("\n")
	}
	return head.String() + body.String()
}

type turtle struct {
	g      *Graph
	inline map[Term]bool
	used   map[string]bool
}

// inlineable finds the blank nodes used exactly once as an object, which are written nested in their user. Those that
// use each other in a circle are left out, since none of them has a user that is written.
func (g *Graph) inlineable() map[Term]bool {
	users, refs := map[Term]Term{}, map[Term]int{}
	for t := range g.triples {
		if t.O.Kind == BNode {
			users[t.O] = t.S
			refs[t.O]++
		}
	}
	out, seen := map[Term]bool{}, map[Term]bool{}
	for b, n := range refs {
		out[b] = n == 1
	}
	for b := range users {
		var path []Term
		for out[b] && !seen[b] {
			seen[b] = true
			path = append(path, b)
			b = users[b]
		}
		if i := slices.Index(path, b); i >= 0 {
			for _, x := range path[i:] {
				out[x] = false
			}
		}
	}
	return out
}

// subjects lists the subjects written at the top level in rdflib's order: members of rdfs:Class first, then
// named nodes before blank ones, the least referenced first (references count uses as an object), then by value.
func (w *turtle) subjects() []Term {
	seen := map[Term]bool{}
	refs := map[Term]int{}
	var out []Term
	for t := range w.g.triples {
		refs[t.O]++
		if !seen[t.S] && !w.inline[t.S] {
			seen[t.S] = true
			out = append(out, t.S)
		}
	}
	top := map[Term]bool{}
	for _, s := range w.g.Subjects(I(RDF+"type"), I(RDFS+"Class")) {
		top[s] = true
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if top[a] != top[b] {
			return top[a]
		}
		if (a.Kind == BNode) != (b.Kind == BNode) {
			return b.Kind == BNode
		}
		if !top[a] && refs[a] != refs[b] {
			return refs[a] < refs[b]
		}
		return lessTerm(a, b)
	})
	return out
}

// subject writes one top-level subject and everything said of it.
func (w *turtle) subject(s Term) string {
	return w.term(s, 0) + " " + w.predicates(s, 1) + " .\n\n"
}

// predicates writes the predicate-object list of a subject at a nesting depth.
func (w *turtle) predicates(s Term, depth int) string {
	byPred := map[Term][]Term{}
	var preds []Term
	for _, t := range w.g.About(s) {
		if _, ok := byPred[t.P]; !ok {
			preds = append(preds, t.P)
		}
		byPred[t.P] = append(byPred[t.P], t.O)
	}
	rank := map[Term]int{I(RDF + "type"): 0, I(RDFS + "label"): 1}
	sort.SliceStable(preds, func(i, j int) bool {
		ri, ok := rank[preds[i]]
		if !ok {
			ri = 2
		}
		rj, ok := rank[preds[j]]
		if !ok {
			rj = 2
		}
		return ri < rj
	})
	ind := strings.Repeat("    ", depth)
	parts := make([]string, len(preds))
	for i, p := range preds {
		name := "a"
		if p != I(RDF+"type") {
			name = w.term(p, depth)
		}
		objs := make([]string, len(byPred[p]))
		for k, o := range byPred[p] {
			objs[k] = w.term(o, depth+1)
		}
		parts[i] = name + " " + strings.Join(objs, ",\n"+ind+"    ")
	}
	return strings.Join(parts, " ;\n"+ind)
}

// term writes one term, nesting inlined blank nodes and lists.
func (w *turtle) term(t Term, depth int) string {
	switch t.Kind {
	case IRI:
		if q, ok := w.g.QName(t.Value); ok {
			w.used[q[:strings.Index(q, ":")]] = true
			return q
		}
		return iriRef(t.Value)
	case BNode:
		if !w.inline[t] {
			return "_:" + t.Value
		}
		if items, ok := w.list(t); ok {
			if _, bound := w.g.prefixes["rdf"]; bound {
				w.used["rdf"] = true
			}
			parts := make([]string, len(items))
			for i, x := range items {
				parts[i] = w.term(x, depth)
			}
			return "( " + strings.Join(parts, " ") + " )"
		}
		return "[ " + w.predicates(t, depth+1) + " ]"
	}
	return w.literal(t)
}

// list reads a well-formed list whose cells are all inlined, for writing as a collection.
func (w *turtle) list(head Term) ([]Term, bool) {
	var items []Term
	for cur := head; cur != I(RDF+"nil"); {
		if cur.Kind != BNode || !w.inline[cur] || len(w.g.about[cur]) != 2 {
			return nil, false
		}
		first, ok1 := w.g.Value(cur, I(RDF+"first"))
		rest, ok2 := w.g.Value(cur, I(RDF+"rest"))
		if !ok1 || !ok2 {
			return nil, false
		}
		items = append(items, first)
		cur = rest
	}
	return items, true
}

// About returns the triples whose subject is s, in a fixed order.
func (g *Graph) About(s Term) []Triple {
	out := slices.Clone(g.about[s])
	sort.Slice(out, func(i, j int) bool { return lessTriple(out[i], out[j]) })
	return out
}

// literal writes a literal, integers and booleans bare.
func (w *turtle) literal(t Term) string {
	switch {
	case t.Lang != "":
		return quote(t.Value) + "@" + t.Lang
	case t.Datatype == XSD+"integer" && isInteger(t.Value):
		return t.Value
	case t.Datatype == XSD+"boolean" && (t.Value == "true" || t.Value == "false"):
		return t.Value
	case t.Datatype != "":
		return quote(t.Value) + "^^" + w.term(I(t.Datatype), 0)
	}
	return quote(t.Value)
}

// isInteger tells whether a lexical form is a plain integer.
func isInteger(s string) bool {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "-"), "+")
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Canonical returns the triples with each blank node named by what it says, recursively, so two graphs that
// differ only in blank node labels give the same lines. It handles the acyclic blank nodes the exports make.
func (g *Graph) Canonical() []string {
	names := map[Term]string{}
	var name func(b Term, depth int) string
	name = func(b Term, depth int) string {
		if n, ok := names[b]; ok {
			return n
		}
		if depth > 50 {
			return "_:cycle"
		}
		var parts []string
		for _, t := range g.about[b] {
			o := ntTerm(t.O)
			if t.O.Kind == BNode {
				o = name(t.O, depth+1)
			}
			parts = append(parts, ntTerm(t.P)+" "+o)
		}
		sort.Strings(parts)
		n := "[" + strings.Join(parts, " ; ") + "]"
		names[b] = n
		return n
	}
	var out []string
	for _, t := range g.Triples() {
		s, o := ntTerm(t.S), ntTerm(t.O)
		if t.S.Kind == BNode {
			s = name(t.S, 0)
		}
		if t.O.Kind == BNode {
			o = name(t.O, 0)
		}
		out = append(out, s+" "+ntTerm(t.P)+" "+o)
	}
	sort.Strings(out)
	return out
}

// The XML under RDF/XML: elements with their namespaces, base and language, and the canonical text of XML literals.

// xmlNS is the namespace the xml prefix is always bound to.
const xmlNS = "http://www.w3.org/XML/1998/namespace"

// attr is one attribute: its expanded name, its name as written and its value.
type attr struct {
	space, local, raw, value string
}

// element is an XML element. Its children are strings and elements.
type element struct {
	space, local, raw string
	attrs             []attr
	kids              []any
	scope             *scope
	base, lang        string
}

// scope holds the namespaces an element declares, by prefix, and links to those declared around it.
type scope struct {
	names map[string]string
	outer *scope
}

// get finds the namespace of a prefix.
func (s *scope) get(prefix string) (string, bool) {
	for ; s != nil; s = s.outer {
		if ns, ok := s.names[prefix]; ok {
			return ns, true
		}
	}
	return "", false
}

// maxEntities is how much text the entities of a document may add to it.
const maxEntities = 16 << 20

var (
	// entityRe finds the internal entities a document type declares.
	entityRe = regexp.MustCompile(`<!ENTITY\s+([\w.-]+)\s+(?:"([^"]*)"|'([^']*)')\s*>`)
	// useRe finds the places where an entity is used.
	useRe = regexp.MustCompile(`&([\w.-]+);`)
)

// parseXML reads a document into its root element.
func parseXML(text, base string) (*element, error) {
	d := xml.NewDecoder(strings.NewReader(text))
	d.Entity = map[string]string{}
	top := &element{scope: &scope{names: map[string]string{"xml": xmlNS}}, base: base}
	open := []*element{top}
	for {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return rootOf(top, len(open))
		}
		if err == nil {
			open, err = build(open, t)
		}
		if doctype, ok := t.(xml.Directive); ok && err == nil {
			err = declare(d.Entity, string(doctype), text)
		}
		if err != nil {
			line, _ := d.InputPos()
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
	}
}

// rootOf is the one element of a document whose elements are all closed.
func rootOf(top *element, open int) (*element, error) {
	kids := top.elements()
	if len(kids) != 1 || open != 1 {
		return nil, fmt.Errorf("the document must have one element, with every element closed")
	}
	return kids[0], nil
}

// build adds a token to the innermost open element and returns the elements open after it.
func build(open []*element, t xml.Token) ([]*element, error) {
	in := open[len(open)-1]
	switch t := t.(type) {
	case xml.StartElement:
		if len(open) > maxDepth {
			return nil, fmt.Errorf("nested more than %d deep", maxDepth)
		}
		e, err := newElement(in, t)
		if err != nil {
			return nil, err
		}
		in.kids = append(in.kids, e)
		return append(open, e), nil
	case xml.EndElement:
		if len(open) == 1 || rawName(t.Name) != in.raw {
			return nil, fmt.Errorf("</%s> closes nothing", rawName(t.Name))
		}
		return open[:len(open)-1], nil
	case xml.CharData:
		in.kids = append(in.kids, string(t))
	}
	return open, nil
}

// declare keeps the entities of a document type. One entity can be used any number of times, so the text they add
// to the document is counted before any of it is made.
func declare(entities map[string]string, doctype, text string) error {
	found := entityRe.FindAllStringSubmatch("<!"+doctype+">", -1)
	if len(found) == 0 {
		return nil
	}
	if len(entities) > 0 {
		return fmt.Errorf("there is more than one document type")
	}
	for _, m := range found {
		if strings.Contains(m[2]+m[3], "&") {
			return fmt.Errorf("the entity %s refers to another one, which is not supported", m[1])
		}
		entities[m[1]] = m[2] + m[3]
	}
	left := maxEntities
	for _, m := range useRe.FindAllStringSubmatch(text, -1) {
		if left -= len(entities[m[1]]); left < 0 {
			return fmt.Errorf("the entities add more than %d MB to the document", maxEntities>>20)
		}
	}
	return nil
}

// rawName is a name as it is written.
func rawName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// newElement makes an element, which takes namespaces, base and language from the one around it.
func newElement(in *element, t xml.StartElement) (*element, error) {
	e := &element{scope: in.scope, base: in.base, lang: in.lang, raw: rawName(t.Name)}
	for _, a := range t.Attr {
		if !declares(a) {
			continue
		}
		if len(a.Value) > maxName {
			return nil, fmt.Errorf("the namespace of %s is longer than %d letters", rawName(a.Name), maxName)
		}
		if e.scope == in.scope {
			e.scope = &scope{names: map[string]string{}, outer: in.scope}
		}
		e.scope.names[strings.TrimPrefix(a.Name.Local, "xmlns")] = a.Value
	}
	for _, a := range t.Attr {
		if err := e.take(a); err != nil {
			return nil, err
		}
	}
	ns, ok := e.scope.get(t.Name.Space)
	if !ok && t.Name.Space != "" {
		return nil, fmt.Errorf("the prefix %q is not declared", t.Name.Space)
	}
	e.space, e.local = ns, t.Name.Local
	return e, nil
}

// declares tells whether an attribute declares a namespace.
func declares(a xml.Attr) bool {
	return a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns"
}

// take keeps one attribute, or what it says about base and language.
func (e *element) take(a xml.Attr) error {
	switch {
	case declares(a):
		return nil
	case a.Name.Space == "xml" && a.Name.Local == "base":
		if e.base = resolveIRI(e.base, a.Value); len(e.base) > maxName {
			return fmt.Errorf("the base of %s is longer than %d letters", e.raw, maxName)
		}
	case a.Name.Space == "xml" && a.Name.Local == "lang":
		if a.Value != "" && !XSDLanguage.MatchString(a.Value) {
			return fmt.Errorf("%q is not a language, write for example en or en-GB", a.Value)
		}
		e.lang = strings.ToLower(a.Value)
	}
	ns, ok := e.scope.get(a.Name.Space)
	if a.Name.Space == "" {
		ns, ok = "", true
	}
	if !ok {
		return fmt.Errorf("the prefix %q is not declared", a.Name.Space)
	}
	e.attrs = append(e.attrs, attr{space: ns, local: a.Name.Local, raw: rawName(a.Name), value: a.Value})
	return nil
}

// elements lists the child elements.
func (e *element) elements() []*element {
	var out []*element
	for _, k := range e.kids {
		if c, ok := k.(*element); ok {
			out = append(out, c)
		}
	}
	return out
}

// text joins the text directly inside the element.
func (e *element) text() string {
	var b strings.Builder
	for _, k := range e.kids {
		if s, ok := k.(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

var (
	textEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#xD;")
	attrEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", `"`, "&quot;", "\t", "&#x9;", "\n", "&#xA;",
		"\r", "&#xD;")
)

// inner writes what is inside the element in exclusive canonical XML. Each element may repeat a namespace, so it stops
// once the text is longer than all names may be.
func (e *element) inner(b *strings.Builder, shown *scope) {
	for _, k := range e.kids {
		if b.Len() > maxNames {
			return
		}
		switch k := k.(type) {
		case string:
			b.WriteString(textEscapes.Replace(k))
		case *element:
			k.canonical(b, shown)
		}
	}
}

// canonical writes the element in exclusive canonical XML. shown are the namespaces already declared around it.
func (e *element) canonical(b *strings.Builder, shown *scope) {
	used := map[string]bool{prefixOf(e.raw): true}
	for _, a := range e.attrs {
		if p := prefixOf(a.raw); p != "" && p != "xml" {
			used[p] = true
		}
	}
	here := map[string]string{}
	b.WriteString("<" + e.raw)
	for _, p := range slices.Sorted(maps.Keys(used)) {
		ns, _ := e.scope.get(p)
		if known, _ := shown.get(p); known == ns {
			continue
		}
		here[p] = ns
		b.WriteString(strings.TrimSuffix(" xmlns:"+p, ":") + `="` + attrEscapes.Replace(ns) + `"`)
	}
	if len(here) > 0 {
		shown = &scope{names: here, outer: shown}
	}
	attrs := slices.Clone(e.attrs)
	slices.SortFunc(attrs, func(x, y attr) int {
		return strings.Compare(x.space+"\x00"+x.local, y.space+"\x00"+y.local)
	})
	for _, a := range attrs {
		b.WriteString(" " + a.raw + `="` + attrEscapes.Replace(a.value) + `"`)
	}
	b.WriteString(">")
	e.inner(b, shown)
	b.WriteString("</" + e.raw + ">")
}

// prefixOf is the prefix of a name as written.
func prefixOf(raw string) string {
	p, _, ok := strings.Cut(raw, ":")
	if !ok {
		return ""
	}
	return p
}

// Xsd reads the texts of the XML Schema datatypes that the rules and the shapes compare by value: numbers,
// booleans, dates and times.

// XSDIntegers gives the lowest and highest value of the whole-number datatypes. Empty means no limit.
var XSDIntegers = map[string][2]string{"integer": {}, "long": {"-9223372036854775808", "9223372036854775807"},
	"int": {"-2147483648", "2147483647"}, "short": {"-32768", "32767"}, "byte": {"-128", "127"},
	"nonNegativeInteger": {"0", ""}, "positiveInteger": {"1", ""}, "nonPositiveInteger": {"", "0"},
	"negativeInteger": {"", "-1"}, "unsignedLong": {"0", "18446744073709551615"}, "unsignedInt": {"0", "4294967295"},
	"unsignedShort": {"0", "65535"}, "unsignedByte": {"0", "255"}}

// The texts of the numbers.
var (
	XSDWhole   = regexp.MustCompile(`^[+-]?\d+$`)
	XSDDecimal = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)$`)
	XSDFloat   = regexp.MustCompile(`^([+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?|[+-]?INF|NaN)$`)
)

// XSDLanguage is the pattern of a language tag.
var XSDLanguage = regexp.MustCompile(`^[a-zA-Z]{1,8}(-[a-zA-Z0-9]{1,8})*$`)

// XSDZone is the pattern of the optional time zone at the end of a date.
const XSDZone = `(Z|[+-](?:(?:0\d|1[0-3]):[0-5]\d|14:00))?$`

// The patterns of the parts of a date and of a time.
const (
	dayPart   = `(-?(?:[1-9]\d{3,}|0\d{3}))-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])`
	clockPart = `((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d|24:00:00)(\.\d+)?`
)

// The texts of dates and times. Their groups are the year, the month, the day, the time, the fraction of the second and
// the zone, as far as the datatype has them.
var (
	momentForm = regexp.MustCompile(`^` + dayPart + `T` + clockPart + XSDZone)
	dayForm    = regexp.MustCompile(`^` + dayPart + `()()` + XSDZone)
	clockForm  = regexp.MustCompile(`^()()()((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d)(\.\d+)?` + XSDZone)
)

// timeForms are the texts of the datatypes that Time reads.
var timeForms = map[string]*regexp.Regexp{"dateTime": momentForm, "dateTimeStamp": momentForm, "date": dayForm,
	"time": clockForm}

// The calendar repeats itself after a cycle of 400 years.
const (
	cycleYears   = 400
	cycleSeconds = 146_097 * 86_400
)

// XSDTime reads a dateTime, dateTimeStamp, date or time as seconds on one scale, and tells whether it has a zone. Years
// may be negative and may have more than four digits.
func XSDTime(datatype, text string) (at *big.Rat, zoned, ok bool) {
	form := timeForms[datatype]
	if form == nil {
		return nil, false, false
	}
	m := form.FindStringSubmatch(text)
	if m == nil || strings.HasPrefix(m[4], "24") && strings.Trim(m[5], ".0") != "" {
		return nil, false, false
	}
	seconds, ok := daySeconds(m[1], m[2], m[3])
	if !ok {
		return nil, false, false
	}
	seconds.Add(seconds, big.NewInt(clockSeconds(m[4])-zoneSeconds(m[6])))
	at = new(big.Rat).SetInt(seconds)
	if m[5] != "" {
		fraction, _ := new(big.Rat).SetString("0" + m[5])
		at.Add(at, fraction)
	}
	return at, m[6] != "", true
}

// daySeconds is where a day starts, false when its month has no such day. Without a year it is the start of the scale.
func daySeconds(year, month, day string) (*big.Int, bool) {
	if year == "" {
		return new(big.Int), true
	}
	y, _ := new(big.Int).SetString(year, 10)
	inCycle := new(big.Int)
	cycles, _ := new(big.Int).DivMod(y, big.NewInt(cycleYears), inCycle)
	mo, _ := strconv.Atoi(month)
	d, _ := strconv.Atoi(day)
	t := time.Date(cycleYears+int(inCycle.Int64()), time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	cycles.Mul(cycles, big.NewInt(cycleSeconds))
	return cycles.Add(cycles, big.NewInt(t.Unix())), t.Day() == d
}

// clockSeconds is a time of day as seconds, 0 when it is empty.
func clockSeconds(clock string) int64 {
	var out int64
	for part := range strings.SplitSeq(clock, ":") {
		n, _ := strconv.ParseInt(part, 10, 64)
		out = out*60 + n
	}
	return out
}

// zoneSeconds is how far a zone is ahead of UTC.
func zoneSeconds(zone string) int64 {
	if zone == "" || zone == "Z" {
		return 0
	}
	ahead := clockSeconds(zone[1:] + ":00")
	if zone[0] == '-' {
		return -ahead
	}
	return ahead
}

// XSDValue writes the value of a text in a way that is the same for every text of the same value: "1" and "01", or the
// same moment in two zones. Whole numbers and decimals share their values, floats and doubles have their own. It is
// false for a datatype that is not compared by value and for a text that does not fit its datatype.
func XSDValue(datatype, text string) (string, bool) {
	_, whole := XSDIntegers[datatype]
	switch {
	case whole && XSDWhole.MatchString(text), datatype == "decimal" && XSDDecimal.MatchString(text):
		n, ok := new(big.Rat).SetString(text)
		if !ok {
			return "", false
		}
		return "number " + n.RatString(), true
	case datatype == "float" && XSDFloat.MatchString(text):
		return "float " + floatValue(text, 32), true
	case datatype == "double" && XSDFloat.MatchString(text):
		return "double " + floatValue(text, 64), true
	case datatype == "boolean":
		value, ok := map[string]string{"true": "true", "1": "true", "false": "false", "0": "false"}[text]
		return "boolean " + value, ok
	}
	at, zoned, ok := XSDTime(datatype, text)
	if !ok {
		return "", false
	}
	if datatype == "dateTimeStamp" {
		datatype = "dateTime"
	}
	return datatype + " " + at.RatString() + " " + strconv.FormatBool(zoned), true
}

// floatValue writes a float of 32 or 64 bits. A number that is too large is infinite, and both zeros are one.
func floatValue(text string, bits int) string {
	f, _ := strconv.ParseFloat(text, bits)
	if f == 0 {
		return "0"
	}
	return strconv.FormatFloat(f, 'g', -1, bits)
}
