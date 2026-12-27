// Reading RDF/XML (RDF 1.1), the format most OWL files are published in. The W3C test suite runs against it.

package rdf

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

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
