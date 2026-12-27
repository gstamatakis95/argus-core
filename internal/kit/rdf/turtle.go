// Reading Turtle (RDF 1.1), which N-Triples is a part of. The W3C test suite runs against it.

package rdf

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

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
