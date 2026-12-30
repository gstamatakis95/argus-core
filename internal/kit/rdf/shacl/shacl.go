// Package shacl validates RDF data against SHACL Core shapes: every target, path and constraint of the W3C
// recommendation, with severities, messages and deactivated shapes. The W3C test suite runs against it. What goes
// beyond Core (SPARQL constraints, rules, custom components) and shapes that refer to themselves are refused with an
// error, never ignored, so a report always covers everything the shapes ask for.
package shacl

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// Severities of a result.
const (
	violation = rdf.SH + "Violation"
	warning   = rdf.SH + "Warning"
	info      = rdf.SH + "Info"
)

// errShapes marks shapes that are not valid SHACL Core.
var errShapes = errors.New("shapes")

// ErrTooMuch marks a validation that was stopped because it needs too many checks.
var ErrTooMuch = fault.TooLarge("the validation needs too many checks, use fewer targets or simpler shapes")

// maxChecks bounds the constraint checks of one validation.
const maxChecks = 5_000_000

// Result is one thing that does not conform.
type Result struct {
	Focus     rdf.Term
	Path      *Path
	Value     *rdf.Term
	Shape     rdf.Term
	Component string
	Severity  string
	Message   string
}

// Report is the outcome of a validation. Focused counts the pairs of a shape and a node it was checked on.
type Report struct {
	Results []Result
	Focused int
}

// Conforms tells whether nothing was found.
func (r *Report) Conforms() bool {
	return len(r.Results) == 0
}

// run is one validation.
type run struct {
	ctx    context.Context
	data   *rdf.Graph
	preds  map[rdf.Term][]rdf.Triple
	holds  map[check]bool
	checks int
}

// check is a shape on a node.
type check struct {
	shape *Shape
	node  rdf.Term
}

// Validate checks data against shapes. only, when set, limits which focus nodes are checked.
func Validate(ctx context.Context, data *rdf.Graph, shapes *Shapes, only func(rdf.Term) bool) (*Report, error) {
	v := &run{ctx: ctx, data: data, preds: map[rdf.Term][]rdf.Triple{},
		holds: map[check]bool{}}
	for _, t := range data.Triples() {
		v.preds[t.P] = append(v.preds[t.P], t)
	}
	rep := &Report{}
	for _, s := range shapes.targeted {
		for _, n := range v.targets(s) {
			if only != nil && !only(n) {
				continue
			}
			rep.Focused++
			rs, err := v.shape(s, n)
			if err != nil {
				return nil, err
			}
			rep.Results = append(rep.Results, rs...)
		}
	}
	slices.SortStableFunc(rep.Results, compareResults)
	return rep, nil
}

// compareResults orders results by focus node, path, component and value.
func compareResults(a, b Result) int {
	return cmp.Or(strings.Compare(a.Focus.Value, b.Focus.Value), strings.Compare(a.Path.String(), b.Path.String()),
		strings.Compare(a.Component, b.Component), strings.Compare(a.Message, b.Message))
}

// targets lists the focus nodes of a shape, each once.
func (v *run) targets(s *Shape) []rdf.Term {
	out := slices.Clone(s.nodes)
	for _, c := range s.classes {
		for sub := range v.below(c) {
			out = append(out, v.data.Subjects(rdfType, sub)...)
		}
	}
	for _, p := range s.subjectsOf {
		for _, t := range v.preds[p] {
			out = append(out, t.S)
		}
	}
	for _, p := range s.objectsOf {
		for _, t := range v.preds[p] {
			out = append(out, t.O)
		}
	}
	return unique(out)
}

// below is a class and everything under it by rdfs:subClassOf in the data.
func (v *run) below(c rdf.Term) map[rdf.Term]bool {
	seen := map[rdf.Term]bool{c: true}
	for todo := []rdf.Term{c}; len(todo) > 0; {
		next := todo[0]
		todo = todo[1:]
		for _, s := range v.data.Subjects(subClassOf, next) {
			if !seen[s] {
				seen[s] = true
				todo = append(todo, s)
			}
		}
	}
	return seen
}

// isInstance tells whether a node has a class, or one below it.
func (v *run) isInstance(n, c rdf.Term) bool {
	if n.Kind == rdf.Literal {
		return false
	}
	seen := map[rdf.Term]bool{}
	for todo := v.data.Objects(n, rdfType); len(todo) > 0; {
		t := todo[0]
		todo = todo[1:]
		if t == c {
			return true
		}
		if !seen[t] {
			seen[t] = true
			todo = append(todo, v.data.Objects(t, subClassOf)...)
		}
	}
	return false
}

// unique drops repeated terms, keeping the first.
func unique(in []rdf.Term) []rdf.Term {
	seen := make(map[rdf.Term]bool, len(in))
	out := in[:0:0]
	for _, t := range in {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// shape checks one focus node against a shape.
func (v *run) shape(s *Shape, focus rdf.Term) ([]Result, error) {
	if s.Deactivated {
		return nil, nil
	}
	values := []rdf.Term{focus}
	if s.Path != nil {
		values = s.Path.values(v, focus)
	}
	var out []Result
	for _, c := range s.constraints {
		v.checks += 1 + len(values)
		if v.checks > maxChecks {
			return nil, ErrTooMuch
		}
		if err := v.ctx.Err(); err != nil {
			return nil, err
		}
		found, err := c.check(v, focus, values)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			out = append(out, s.result(focus, c, f))
		}
	}
	for _, p := range s.properties {
		for _, n := range values {
			rs, err := v.shape(p, n)
			if err != nil {
				return nil, err
			}
			out = append(out, rs...)
		}
	}
	return out, nil
}

// result writes a finding as a result of the shape.
func (s *Shape) result(focus rdf.Term, c constraint, f finding) Result {
	r := Result{Focus: focus, Path: s.Path, Value: f.value, Shape: s.ID, Severity: s.Severity, Message: s.Message,
		Component: rdf.SH + c.name + "ConstraintComponent"}
	if f.path != nil {
		r.Path = f.path
	}
	if r.Message == "" {
		r.Message = f.message
	}
	return r
}

// conforms tells whether a node conforms to a shape, remembering the answer.
func (v *run) conforms(s *Shape, n rdf.Term) (bool, error) {
	key := check{s, n}
	if ok, known := v.holds[key]; known {
		return ok, nil
	}
	rs, err := v.shape(s, n)
	if err != nil {
		return false, err
	}
	v.holds[key] = len(rs) == 0
	return len(rs) == 0, nil
}

// problem is an error in the shapes.
func problem(format string, args ...any) error {
	return fmt.Errorf("%w: %w", errShapes, fmt.Errorf(format, args...))
}
