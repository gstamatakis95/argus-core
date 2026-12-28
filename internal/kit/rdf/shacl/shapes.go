// Reading shapes from a graph. A shape is read with everything it refers to, and anything that is not SHACL Core or
// not well formed is an error.

package shacl

import (
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// terms used all over.
var (
	rdfType    = rdf.I(rdf.RDF + "type")
	rdfNil     = rdf.I(rdf.RDF + "nil")
	subClassOf = rdf.I(rdf.RDFS + "subClassOf")
)

// sh is a term of the SHACL vocabulary.
func sh(n string) rdf.Term {
	return rdf.I(rdf.SH + n)
}

// name shows a term in a message: the last part of an IRI, a literal in quotes.
func name(t rdf.Term) string {
	switch t.Kind {
	case rdf.Literal:
		return strconv.Quote(t.Value)
	case rdf.BNode:
		return "a blank node"
	}
	return "<" + t.Value + ">"
}

// Shape is a node shape, or a property shape when it has a path.
type Shape struct {
	ID          rdf.Term
	Path        *Path
	Severity    string
	Message     string
	Deactivated bool

	nodes, classes        []rdf.Term
	subjectsOf, objectsOf []rdf.Term
	constraints           []constraint
	properties            []*Shape
}

// Shapes are the shapes of a graph.
type Shapes struct {
	targeted []*Shape
}

// Len is how many shapes have a target.
func (s *Shapes) Len() int {
	return len(s.targeted)
}

// parser reads the shapes of a graph, each once.
type parser struct {
	g     *rdf.Graph
	done  map[rdf.Term]*Shape
	open  map[rdf.Term]bool
	depth int
}

// plain are the predicates of a shape that ask for nothing.
var plain = []string{"path", "name", "description", "order", "group", "defaultValue", "message", "severity",
	"deactivated", "property", "targetNode", "targetClass", "targetSubjectsOf", "targetObjectsOf"}

// Parse reads the shapes of a graph.
func Parse(g *rdf.Graph) (*Shapes, error) {
	if err := beyondCore(g); err != nil {
		return nil, err
	}
	p := &parser{g: g, done: map[rdf.Term]*Shape{}, open: map[rdf.Term]bool{}}
	out := &Shapes{}
	for _, id := range p.roots() {
		s, err := p.shape(id)
		if err != nil {
			return nil, err
		}
		if len(s.nodes)+len(s.classes)+len(s.subjectsOf)+len(s.objectsOf) > 0 {
			out.targeted = append(out.targeted, s)
		}
	}
	return out, nil
}

// beyondCore refuses a graph that defines its own constraints, targets or entailment.
func beyondCore(g *rdf.Graph) error {
	for _, c := range []string{"ConstraintComponent", "SPARQLTargetType", "JSTargetType", "Function"} {
		if s := g.Subjects(rdfType, sh(c)); len(s) > 0 {
			return problem("%s is a sh:%s, which is beyond SHACL Core", name(s[0]), c)
		}
	}
	for _, t := range g.Triples() {
		if t.P == sh("entailment") {
			return problem("sh:entailment is not supported, what the ontology says is always taken into account")
		}
	}
	return nil
}

// roots lists the nodes that say they are shapes or have a target.
func (p *parser) roots() []rdf.Term {
	var out []rdf.Term
	for _, t := range p.g.Triples() {
		typed := t.P == rdfType && (t.O == sh("NodeShape") || t.O == sh("PropertyShape"))
		target := strings.HasPrefix(t.P.Value, rdf.SH+"target")
		if typed || target {
			out = append(out, t.S)
		}
	}
	return unique(out)
}

// shape reads one shape and everything it refers to.
func (p *parser) shape(id rdf.Term) (*Shape, error) {
	if s, ok := p.done[id]; ok {
		return s, nil
	}
	if p.open[id] || p.depth > maxNesting {
		return nil, problem("%s refers to itself, which SHACL leaves undefined", name(id))
	}
	if id.Kind == rdf.Literal {
		return nil, problem("%s is not a shape", name(id))
	}
	p.open[id] = true
	p.depth++
	defer func() {
		delete(p.open, id)
		p.depth--
	}()
	s := &Shape{ID: id, Severity: violation}
	for _, read := range []func(*Shape) error{p.known, p.header, p.targets, p.constraints, p.properties} {
		if err := read(s); err != nil {
			return nil, err
		}
	}
	p.done[id] = s
	return s, nil
}

// known refuses predicates of the SHACL vocabulary that this validator does not know on a shape.
func (p *parser) known(s *Shape) error {
	for _, t := range p.g.About(s.ID) {
		n, ours := strings.CutPrefix(t.P.Value, rdf.SH)
		if !ours || slices.Contains(plain, n) || slices.Contains(helpers, n) {
			continue
		}
		if _, ok := components[n]; !ok {
			return problem("sh:%s of %s is not part of SHACL Core", n, name(s.ID))
		}
	}
	return nil
}

// one reads a parameter that may be given once.
func (p *parser) one(id rdf.Term, param string) (*rdf.Term, error) {
	got := p.g.Objects(id, sh(param))
	if len(got) > 1 {
		return nil, problem("%s has more than one sh:%s", name(id), param)
	}
	if len(got) == 0 {
		return nil, nil
	}
	return &got[0], nil
}

// flag reads a parameter that is true or false, false when it is not there.
func (p *parser) flag(id rdf.Term, param string) (bool, error) {
	t, err := p.one(id, param)
	if t == nil || err != nil {
		return false, err
	}
	b, ok := boolean(*t)
	if !ok {
		return false, problem("sh:%s of %s has to be true or false", param, name(id))
	}
	return b, nil
}

// header reads the path, severity, message and whether the shape is deactivated.
func (p *parser) header(s *Shape) error {
	path, err := p.one(s.ID, "path")
	if err != nil {
		return err
	}
	if path != nil {
		if s.Path, err = readPath(p.g, *path, 0); err != nil {
			return err
		}
	} else if p.g.Has(s.ID, rdfType, sh("PropertyShape")) {
		return problem("the property shape %s has no sh:path", name(s.ID))
	}
	severity, err := p.one(s.ID, "severity")
	if err != nil {
		return err
	}
	if severity != nil {
		if severity.Kind != rdf.IRI {
			return problem("the severity of %s is not an IRI", name(s.ID))
		}
		s.Severity = severity.Value
	}
	s.Message = p.message(s.ID)
	s.Deactivated, err = p.flag(s.ID, "deactivated")
	return err
}

// message picks the message of a shape: the one without a language or in English first.
func (p *parser) message(id rdf.Term) string {
	all := p.g.Objects(id, sh("message"))
	for _, m := range all {
		if m.Lang == "" || m.Lang == "en" || strings.HasPrefix(m.Lang, "en-") {
			return m.Value
		}
	}
	if len(all) > 0 {
		return all[0].Value
	}
	return ""
}

// targets reads what a shape is checked on. A shape that is also a class is checked on its instances.
func (p *parser) targets(s *Shape) error {
	s.nodes = p.g.Objects(s.ID, sh("targetNode"))
	s.classes = p.g.Objects(s.ID, sh("targetClass"))
	s.subjectsOf = p.g.Objects(s.ID, sh("targetSubjectsOf"))
	s.objectsOf = p.g.Objects(s.ID, sh("targetObjectsOf"))
	for _, t := range slices.Concat(s.classes, s.subjectsOf, s.objectsOf) {
		if t.Kind != rdf.IRI {
			return problem("a target of %s is not an IRI", name(s.ID))
		}
	}
	shape := p.g.Has(s.ID, rdfType, sh("NodeShape")) || p.g.Has(s.ID, rdfType, sh("PropertyShape"))
	class := p.g.Has(s.ID, rdfType, rdf.I(rdf.RDFS+"Class")) || p.g.Has(s.ID, rdfType, rdf.I(rdf.OWL+"Class"))
	if shape && class && s.ID.Kind == rdf.IRI {
		s.classes = append(s.classes, s.ID)
	}
	return nil
}

// constraints reads the constraints of a shape, in the order of their names.
func (p *parser) constraints(s *Shape) error {
	for _, n := range componentNames {
		c := components[n]
		params := p.g.Objects(s.ID, sh(n))
		if len(params) == 0 {
			continue
		}
		if len(params) > 1 && !c.many {
			return problem("%s has more than one sh:%s", name(s.ID), n)
		}
		if c.path && s.Path == nil {
			return problem("sh:%s of %s needs a sh:path", n, name(s.ID))
		}
		for _, param := range params {
			got, err := c.read(p, s, param)
			if err != nil {
				return err
			}
			if got != nil {
				s.constraints = append(s.constraints, constraint{name: c.component, check: got})
			}
		}
	}
	return nil
}

// properties reads the property shapes of a shape.
func (p *parser) properties(s *Shape) error {
	for _, id := range p.g.Objects(s.ID, sh("property")) {
		q, err := p.shape(id)
		if err != nil {
			return err
		}
		if q.Path == nil {
			return problem("the property shape %s has no sh:path", name(id))
		}
		s.properties = append(s.properties, q)
	}
	return nil
}
