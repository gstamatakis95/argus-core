// A SHACL Core validator for exactly the shapes ToSHACL writes: node shapes with sh:targetClass or
// sh:targetSubjectsOf, sh:class and sh:not at the node, and property shapes with an IRI sh:path and sh:class,
// sh:datatype, sh:in and sh:maxCount. Results carry pySHACL's messages, so the shacl check reads as in Python.

package registry

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

// ShaclResult is one validation result.
type ShaclResult struct {
	Focus     rdf.Term
	Path      *rdf.Term
	Value     *rdf.Term
	Message   string
	Severity  string
	Component string
}

// ShaclReport is the outcome of validating a data graph.
type ShaclReport struct {
	Conforms bool
	Results  []ShaclResult
}

// validator holds the two graphs of one validation.
type validator struct {
	data, shapes *rdf.Graph
	out          []ShaclResult
}

// ValidateSHACL validates a data graph against a shapes graph, without inference. Results are sorted by focus
// node, path and message.
func ValidateSHACL(data, shapes *rdf.Graph) ShaclReport {
	v := &validator{data: data, shapes: shapes}
	for _, shape := range shapes.Subjects(rdfType, sh("NodeShape")) {
		for _, focus := range v.targets(shape) {
			v.nodeShape(shape, focus)
		}
	}
	sort.SliceStable(v.out, func(i, j int) bool { return resultKey(v.out[i]) < resultKey(v.out[j]) })
	return ShaclReport{Conforms: len(v.out) == 0, Results: v.out}
}

// resultKey orders results.
func resultKey(r ShaclResult) string {
	p := ""
	if r.Path != nil {
		p = r.Path.Value
	}
	return r.Focus.Value + "\x00" + p + "\x00" + r.Message
}

// targets lists the focus nodes of a node shape.
func (v *validator) targets(shape rdf.Term) []rdf.Term {
	seen := map[rdf.Term]bool{}
	var out []rdf.Term
	add := func(t rdf.Term) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, c := range v.shapes.Objects(shape, sh("targetClass")) {
		for _, n := range v.instances(c) {
			add(n)
		}
	}
	for _, p := range v.shapes.Objects(shape, sh("targetSubjectsOf")) {
		for _, t := range v.data.Triples() {
			if t.P == p {
				add(t.S)
			}
		}
	}
	return out
}

// instances lists the nodes typed with a class or one of its subclasses in the data graph.
func (v *validator) instances(c rdf.Term) []rdf.Term {
	var out []rdf.Term
	for _, t := range v.data.Triples() {
		if t.P == rdfType && v.subClassOf(t.O, c) {
			out = append(out, t.S)
		}
	}
	return out
}

// subClassOf tells whether a type is c or below it by rdfs:subClassOf in the data graph.
func (v *validator) subClassOf(typ, c rdf.Term) bool {
	seen := map[rdf.Term]bool{}
	stack := []rdf.Term{typ}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if t == c {
			return true
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		stack = append(stack, v.data.Objects(t, rdf.I(rdf.RDFS+"subClassOf"))...)
	}
	return false
}

// hasClass tells whether a node is an instance of a class.
func (v *validator) hasClass(n, c rdf.Term) bool {
	if n.Kind == rdf.Literal {
		return false
	}
	for _, t := range v.data.Objects(n, rdfType) {
		if v.subClassOf(t, c) {
			return true
		}
	}
	return false
}

// nodeShape checks one focus node against a node shape.
func (v *validator) nodeShape(shape, focus rdf.Term) {
	for _, c := range v.shapes.Objects(shape, sh("class")) {
		if !v.hasClass(focus, c) {
			v.fail(focus, nil, &focus, "Value does not have class "+v.str(v.shapes, c), "Class")
		}
	}
	for _, n := range v.shapes.Objects(shape, sh("not")) {
		if v.conforms(n, focus) {
			v.fail(focus, nil, &focus, "Node "+v.str(v.data, focus)+" must not conform to shape "+
				v.str(v.shapes, n), "Not")
		}
	}
	for _, ps := range v.shapes.Objects(shape, sh("property")) {
		v.propertyShape(ps, focus)
	}
}

// conforms tells whether a node conforms to a shape that has only sh:class constraints.
func (v *validator) conforms(shape, n rdf.Term) bool {
	inner := &validator{data: v.data, shapes: v.shapes}
	inner.nodeShape(shape, n)
	return len(inner.out) == 0
}

// propertyShape checks the values of one path of a focus node.
func (v *validator) propertyShape(ps, focus rdf.Term) {
	path, ok := v.shapes.Value(ps, sh("path"))
	if !ok {
		return
	}
	values := v.data.Objects(focus, path)
	for _, c := range v.shapes.Objects(ps, sh("class")) {
		for _, val := range values {
			if !v.hasClass(val, c) {
				v.fail(focus, &path, &val, "Value does not have class "+v.str(v.shapes, c), "Class")
			}
		}
	}
	for _, dt := range v.shapes.Objects(ps, sh("datatype")) {
		for _, val := range values {
			if !hasDatatype(val, dt.Value) {
				v.fail(focus, &path, &val, "Value is not Literal with datatype "+v.str(v.shapes, dt), "Datatype")
			}
		}
	}
	for _, head := range v.shapes.Objects(ps, sh("in")) {
		v.checkIn(focus, path, values, v.shapes.ReadList(head))
	}
	for _, mc := range v.shapes.Objects(ps, sh("maxCount")) {
		n, err := strconv.Atoi(mc.Value)
		if err == nil && len(values) > n {
			v.fail(focus, &path, nil, "More than "+mc.Value+" values on "+v.str(v.data, focus)+"->"+
				v.str(v.shapes, path), "MaxCount")
		}
	}
}

// checkIn checks that every value is one of a list.
func (v *validator) checkIn(focus, path rdf.Term, values, allowed []rdf.Term) {
	names := make([]string, len(allowed))
	for i, a := range allowed {
		names[i] = pyRepr(v.str(v.shapes, a))
	}
	for _, val := range values {
		found := false
		for _, a := range allowed {
			found = found || a == val
		}
		if !found {
			v.fail(focus, &path, &val, "Value "+v.str(v.data, val)+" not in list ["+strings.Join(names, ", ")+"]", "In")
		}
	}
}

// fail records a violation.
func (v *validator) fail(focus rdf.Term, path, value *rdf.Term, msg, component string) {
	v.out = append(v.out, ShaclResult{Focus: focus, Path: path, Value: value, Message: msg,
		Severity: rdf.SH + "Violation", Component: rdf.SH + component + "ConstraintComponent"})
}

var (
	integerRe = regexp.MustCompile(`^[+-]?[0-9]+$`)
	decimalRe = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)$`)
)

// hasDatatype tells whether a node is a well-formed literal of a datatype (a plain literal counts as xsd:string).
func hasDatatype(n rdf.Term, dt string) bool {
	if n.Kind != rdf.Literal {
		return false
	}
	if n.Datatype != dt {
		return n.Datatype == "" && n.Lang == "" && dt == rdf.XSD+"string"
	}
	switch strings.TrimPrefix(dt, rdf.XSD) {
	case "integer":
		return integerRe.MatchString(n.Value)
	case "decimal":
		return decimalRe.MatchString(n.Value)
	case "boolean":
		return n.Value == "true" || n.Value == "false" || n.Value == "1" || n.Value == "0"
	case "date":
		_, err := time.Parse("2006-01-02", n.Value)
		return err == nil
	}
	return true
}

// str renders a node as pySHACL's stringify_node does: prefixed IRIs, Literal(...) and [ ... ] for blank nodes.
func (v *validator) str(g *rdf.Graph, n rdf.Term) string {
	switch n.Kind {
	case rdf.IRI:
		if q, ok := g.QName(n.Value); ok {
			return q
		}
		return "<" + n.Value + ">"
	case rdf.BNode:
		return v.bnode(g, n, 0)
	}
	s := `Literal("` + n.Value + `"`
	if n.Lang != "" {
		s += ", lang=" + n.Lang
	}
	if n.Datatype != "" {
		s += ", datatype=" + v.str(g, rdf.I(n.Datatype))
	}
	return s + ")"
}

// bnode renders a blank node as [ p o ; ... ] or a list as ( ... ).
func (v *validator) bnode(g *rdf.Graph, n rdf.Term, depth int) string {
	if depth >= 12 {
		return "<http://recursion.too.deep>"
	}
	byPred := map[string][]string{}
	for _, t := range g.Triples() {
		if t.S != n {
			continue
		}
		if t.P == rdf.I(rdf.RDF+"first") {
			var items []string
			for _, it := range g.ReadList(n) {
				items = append(items, v.str(g, it))
			}
			return "( " + strings.Join(items, " ") + " )"
		}
		p := v.str(g, t.P)
		byPred[p] = append(byPred[p], v.str(g, t.O))
	}
	if len(byPred) == 0 {
		return "[ ]"
	}
	var parts []string
	for p, os := range byPred {
		sort.Strings(os)
		parts = append(parts, p+" "+strings.Join(os, ", "))
	}
	sort.Strings(parts)
	return "[ " + strings.Join(parts, " ; ") + " ]"
}
