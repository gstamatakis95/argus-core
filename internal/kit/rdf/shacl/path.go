// Property paths: reading them from a shapes graph, following them and writing them in SPARQL's notation.

package shacl

import (
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// maxNesting bounds paths inside paths and shapes inside shapes.
const maxNesting = 100

// Path is a property path. Op is empty for a single predicate, else one of ^ / | * + ?.
type Path struct {
	Op    string
	IRI   rdf.Term
	Parts []*Path
}

// pathOps are the predicates that make a path of one other path.
var pathOps = map[string]string{"inversePath": "^", "zeroOrMorePath": "*", "oneOrMorePath": "+", "zeroOrOnePath": "?"}

// readPath reads a path node.
func readPath(g *rdf.Graph, n rdf.Term, depth int) (*Path, error) {
	if depth > maxNesting {
		return nil, problem("a path is nested too deep or contains itself")
	}
	if n.Kind == rdf.IRI && n != rdfNil {
		return &Path{IRI: n}, nil
	}
	if _, ok := g.Value(n, rdf.I(rdf.RDF+"first")); ok {
		return readParts(g, n, "/", depth)
	}
	if alt, ok := g.Value(n, sh("alternativePath")); ok {
		return readParts(g, alt, "|", depth)
	}
	for name, op := range pathOps {
		if inner, ok := g.Value(n, sh(name)); ok {
			p, err := readPath(g, inner, depth+1)
			return &Path{Op: op, Parts: []*Path{p}}, err
		}
	}
	return nil, problem("%s is not a path", name(n))
}

// readParts reads the paths of a sequence or an alternative.
func readParts(g *rdf.Graph, head rdf.Term, op string, depth int) (*Path, error) {
	items, err := readList(g, head)
	if err != nil {
		return nil, err
	}
	if len(items) < 2 {
		return nil, problem("a sequence or alternative path needs two members")
	}
	out := &Path{Op: op}
	for _, i := range items {
		p, err := readPath(g, i, depth+1)
		if err != nil {
			return nil, err
		}
		out.Parts = append(out.Parts, p)
	}
	return out, nil
}

// readList reads an RDF list that has to be well formed.
func readList(g *rdf.Graph, head rdf.Term) ([]rdf.Term, error) {
	var out []rdf.Term
	seen := map[rdf.Term]bool{}
	for n := head; n != rdfNil; {
		first, rest := g.Objects(n, rdf.I(rdf.RDF+"first")), g.Objects(n, rdf.I(rdf.RDF+"rest"))
		if len(first) != 1 || len(rest) != 1 || seen[n] {
			return nil, problem("%s is not a list", name(head))
		}
		seen[n] = true
		out = append(out, first[0])
		n = rest[0]
	}
	return out, nil
}

// values lists the nodes a path leads to, each once.
func (p *Path) values(v *run, from rdf.Term) []rdf.Term {
	switch p.Op {
	case "":
		return v.data.Objects(from, p.IRI)
	case "^":
		return p.Parts[0].back(v, from)
	}
	return p.follow(from, func(q *Path, n rdf.Term) []rdf.Term { return q.values(v, n) }, false)
}

// back lists the nodes a path leads from to reach a node.
func (p *Path) back(v *run, to rdf.Term) []rdf.Term {
	switch p.Op {
	case "":
		return v.data.Subjects(p.IRI, to)
	case "^":
		return p.Parts[0].values(v, to)
	}
	return p.follow(to, func(q *Path, n rdf.Term) []rdf.Term { return q.back(v, n) }, true)
}

// follow walks a composed path with one step function, from the last part to the first when reversed.
func (p *Path) follow(from rdf.Term, step func(*Path, rdf.Term) []rdf.Term, reversed bool) []rdf.Term {
	at := []rdf.Term{from}
	switch p.Op {
	case "/":
		for i := range p.Parts {
			q := p.Parts[i]
			if reversed {
				q = p.Parts[len(p.Parts)-1-i]
			}
			var next []rdf.Term
			for _, n := range at {
				next = append(next, step(q, n)...)
			}
			at = unique(next)
		}
		return at
	case "|":
		var out []rdf.Term
		for _, q := range p.Parts {
			out = append(out, step(q, from)...)
		}
		return unique(out)
	case "?":
		return unique(append(at, step(p.Parts[0], from)...))
	case "+":
		at = step(p.Parts[0], from)
	}
	seen := map[rdf.Term]bool{}
	var out []rdf.Term
	for len(at) > 0 {
		n := at[0]
		at = at[1:]
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
			at = append(at, step(p.Parts[0], n)...)
		}
	}
	return out
}

// String writes the path in SPARQL's notation, with full IRIs.
func (p *Path) String() string {
	return p.Words(func(t rdf.Term) string { return "<" + t.Value + ">" })
}

// Words writes the path in SPARQL's notation, with a name for every predicate.
func (p *Path) Words(name func(rdf.Term) string) string {
	if p == nil {
		return ""
	}
	if p.Op == "" {
		return name(p.IRI)
	}
	parts := make([]string, len(p.Parts))
	for i, q := range p.Parts {
		parts[i] = q.Words(name)
		if len(q.Parts) > 0 {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	switch p.Op {
	case "^":
		return "^" + parts[0]
	case "/", "|":
		return strings.Join(parts, p.Op)
	}
	return parts[0] + p.Op
}
