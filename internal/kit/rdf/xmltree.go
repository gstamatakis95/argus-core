// The XML under RDF/XML: elements with their namespaces, base and language, and the canonical text of XML literals.

package rdf

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/rdf/xsd"
)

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

const (
	// maxEntities is how much text the entities of a document may add to it.
	maxEntities = 16 << 20
	// maxName is the longest namespace or base, which is repeated in every name under it.
	maxName = 2000
)

// name is the expanded name of the element.
func (e *element) name() string {
	return e.space + e.local
}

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
		if a.Value != "" && !xsd.Language.MatchString(a.Value) {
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

// inner writes what is inside the element in exclusive canonical XML.
func (e *element) inner(b *strings.Builder, shown *scope) {
	for _, k := range e.kids {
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
