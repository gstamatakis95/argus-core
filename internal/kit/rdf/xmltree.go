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
	scope             map[string]string
	base, lang        string
}

// name is the expanded name of the element.
func (e *element) name() string {
	return e.space + e.local
}

// entityRe finds the internal entities a document type declares.
var entityRe = regexp.MustCompile(`<!ENTITY\s+([\w.-]+)\s+(?:"([^"]*)"|'([^']*)')\s*>`)

// parseXML reads a document into its root element.
func parseXML(text, base string) (*element, error) {
	d := xml.NewDecoder(strings.NewReader(text))
	d.Entity = map[string]string{}
	top := &element{scope: map[string]string{"xml": xmlNS}, base: base}
	open := []*element{top}
	for {
		t, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return rootOf(top, len(open))
		}
		if err == nil {
			open, err = build(d, open, t)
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
func build(d *xml.Decoder, open []*element, t xml.Token) ([]*element, error) {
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
	case xml.Directive:
		for _, m := range entityRe.FindAllStringSubmatch("<!"+string(t)+">", -1) {
			if strings.Contains(m[2]+m[3], "&") {
				return nil, fmt.Errorf("the entity %s refers to another one, which is not supported", m[1])
			}
			d.Entity[m[1]] = m[2] + m[3]
		}
	}
	return open, nil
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
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			if len(e.scope) == len(in.scope) {
				e.scope = maps.Clone(e.scope)
			}
			e.scope[strings.TrimPrefix(a.Name.Local, "xmlns")] = a.Value
		}
	}
	for _, a := range t.Attr {
		if err := e.take(a); err != nil {
			return nil, err
		}
	}
	ns, ok := e.scope[t.Name.Space]
	if !ok && t.Name.Space != "" {
		return nil, fmt.Errorf("the prefix %q is not declared", t.Name.Space)
	}
	e.space, e.local = ns, t.Name.Local
	return e, nil
}

// take keeps one attribute, or what it says about base and language.
func (e *element) take(a xml.Attr) error {
	switch {
	case a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns":
		return nil
	case a.Name.Space == "xml" && a.Name.Local == "base":
		e.base = ResolveIRI(e.base, a.Value)
	case a.Name.Space == "xml" && a.Name.Local == "lang":
		e.lang = strings.ToLower(a.Value)
	}
	ns, ok := e.scope[a.Name.Space]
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
func (e *element) inner(b *strings.Builder, shown map[string]string) {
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
func (e *element) canonical(b *strings.Builder, shown map[string]string) {
	used := map[string]bool{prefixOf(e.raw): true}
	for _, a := range e.attrs {
		if p := prefixOf(a.raw); p != "" && p != "xml" {
			used[p] = true
		}
	}
	shown = maps.Clone(shown)
	b.WriteString("<" + e.raw)
	for _, p := range slices.Sorted(maps.Keys(used)) {
		if shown[p] == e.scope[p] {
			continue
		}
		shown[p] = e.scope[p]
		b.WriteString(strings.TrimSuffix(" xmlns:"+p, ":") + `="` + attrEscapes.Replace(e.scope[p]) + `"`)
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
