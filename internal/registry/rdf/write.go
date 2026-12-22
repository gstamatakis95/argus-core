// Serialising graphs: Turtle (prefixed, subjects sorted, single-use blank nodes nested and lists as collections)
// and N-Triples, both deterministic, and an N-Triples reader for comparing graphs.

package rdf

import (
	"bufio"
	"fmt"
	"slices"
	"sort"
	"strings"
)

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

// NotInIRI tells whether a character may not stand in an IRI.
func NotInIRI(c rune) bool {
	return c <= ' ' || strings.ContainsRune("<>\"{}|^`\\", c)
}

// iriRef writes <...>. A character that an IRI cannot have is percent-encoded: Turtle has no other way to write it,
// since a \u escape of such a character is an error there too.
func iriRef(v string) string {
	if !strings.ContainsFunc(v, NotInIRI) {
		return "<" + v + ">"
	}
	var b strings.Builder
	for _, c := range v {
		if NotInIRI(c) {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteRune(c)
	}
	return "<" + b.String() + ">"
}

// quote writes a string literal with the escapes both formats need.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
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

// inlineable finds the blank nodes used exactly once as an object, which are written nested in their user.
func (g *Graph) inlineable() map[Term]bool {
	refs := map[Term]int{}
	for t := range g.triples {
		if t.O.Kind == BNode {
			refs[t.O]++
		}
	}
	out := map[Term]bool{}
	for b, n := range refs {
		if n == 1 {
			out[b] = true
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
	for _, t := range w.g.Triples() {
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

// ParseNTriples reads N-Triples (one triple per line, as rdflib writes them).
func ParseNTriples(text string) (*Graph, error) {
	g := NewGraph()
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := &ntParser{s: line}
		var ts [3]Term
		for i := range ts {
			t, err := p.term()
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			ts[i] = t
		}
		g.Add(ts[0], ts[1], ts[2])
	}
	return g, sc.Err()
}

type ntParser struct {
	s string
	i int
}

// term reads the next term of a line.
func (p *ntParser) term() (Term, error) {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
	if p.i >= len(p.s) {
		return Term{}, fmt.Errorf("unexpected end")
	}
	switch p.s[p.i] {
	case '<':
		end := strings.IndexByte(p.s[p.i:], '>')
		if end < 0 {
			return Term{}, fmt.Errorf("unclosed IRI")
		}
		t := I(p.s[p.i+1 : p.i+end])
		p.i += end + 1
		return t, nil
	case '_':
		end := strings.IndexByte(p.s[p.i:], ' ')
		t := B(p.s[p.i+2 : p.i+end])
		p.i += end
		return t, nil
	case '"':
		return p.literal()
	}
	return Term{}, fmt.Errorf("bad term at %d", p.i)
}

// literal reads a quoted literal with its datatype or language.
func (p *ntParser) literal() (Term, error) {
	var b strings.Builder
	p.i++
	for p.i < len(p.s) && p.s[p.i] != '"' {
		if p.s[p.i] == '\\' && p.i+1 < len(p.s) {
			n, adv := unescape(p.s[p.i:])
			b.WriteString(n)
			p.i += adv
			continue
		}
		b.WriteByte(p.s[p.i])
		p.i++
	}
	p.i++
	t := L(b.String())
	switch {
	case strings.HasPrefix(p.s[p.i:], "^^<"):
		end := strings.IndexByte(p.s[p.i:], '>')
		t.Datatype = p.s[p.i+3 : p.i+end]
		p.i += end + 1
	case strings.HasPrefix(p.s[p.i:], "@"):
		end := strings.IndexByte(p.s[p.i:], ' ')
		t.Lang = p.s[p.i+1 : p.i+end]
		p.i += end
	}
	return t, nil
}

// unescape reads one escape sequence and returns its text and length.
func unescape(s string) (string, int) {
	switch s[1] {
	case 'n':
		return "\n", 2
	case 'r':
		return "\r", 2
	case 't':
		return "\t", 2
	case 'u', 'U':
		size := 4
		if s[1] == 'U' {
			size = 8
		}
		var r rune
		_, _ = fmt.Sscanf(s[2:2+size], "%x", &r)
		return string(r), 2 + size
	}
	return s[1:2], 2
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
