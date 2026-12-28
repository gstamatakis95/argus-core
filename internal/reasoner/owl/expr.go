// Class expressions: restrictions, intersections, unions and complements.

package owl

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// Why an axiom is not read.
var (
	errInverse   = errors.New("the inverse of a property has to have a name of its own")
	errAnonymous = errors.New("things without a name are not supported")
	errDatatype  = errors.New("restrictions on the values of data are not supported, SHACL shapes can check them")
	errNote      = errors.New("it is about an annotation")
	errUnknown   = errors.New("this word of OWL is not known")
	errOneOf     = errors.New("classes that list their members are not supported")
	errExtreme   = errors.New("the properties that link everything or nothing are not supported")
	errDeep      = errors.New("the expression is nested too deep")
)

// maxNesting bounds expressions inside expressions.
const maxNesting = 50

// expr reads a class expression.
func (r *reader) expr(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	switch {
	case depth > maxNesting:
		return nil, errDeep
	case t.Kind == rdf.Literal || isDatatype(t):
		return nil, errDatatype
	case r.gone[t]:
		return nil, fmt.Errorf("%s is marked as deprecated", short(t))
	case t.Kind == rdf.IRI:
		return engine.Named(r.term(t, class)), nil
	}
	r.used[t] = true
	return r.complex(t, depth)
}

// complex reads the expression a node stands for: a restriction or a combination of classes.
func (r *reader) complex(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	if p, ok := r.g.Value(t, owl("onProperty")); ok {
		return r.restriction(t, p, depth)
	}
	return r.combined(t, depth)
}

// combined reads an intersection, a union or a complement.
func (r *reader) combined(t rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	for _, n := range []string{"intersectionOf", "unionOf"} {
		if len(r.g.Objects(t, owl(n))) == 0 {
			continue
		}
		items, err := r.listOf(t, owl(n))
		if err != nil {
			return nil, err
		}
		l := &reasonerv1.ClassList{}
		for _, i := range items {
			e, err := r.expr(i, depth+1)
			if err != nil {
				return nil, err
			}
			l.Items = append(l.Items, e)
		}
		if n == "unionOf" {
			return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Or{Or: l}}, nil
		}
		return and(l.Items...), nil
	}
	if c, ok := r.g.Value(t, owl("complementOf")); ok {
		e, err := r.expr(c, depth+1)
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: e}}, err
	}
	if len(r.g.Objects(t, owl("oneOf"))) > 0 {
		return nil, errOneOf
	}
	return nil, errors.New("the expression cannot be read")
}

// and is an intersection.
func and(items ...*reasonerv1.ClassExpr) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_And{And: &reasonerv1.ClassList{Items: items}}}
}

// listOf reads the one list a node has under a predicate.
func (r *reader) listOf(n, pred rdf.Term) ([]rdf.Term, error) {
	heads := r.g.Objects(n, pred)
	if len(heads) != 1 {
		return nil, errors.New("exactly one list is needed")
	}
	return r.list(heads[0])
}

// list reads a list, which may not be empty.
func (r *reader) list(head rdf.Term) ([]rdf.Term, error) {
	items := r.g.ReadList(head)
	if len(items) == 0 {
		return nil, errors.New("the list is empty")
	}
	if slices.ContainsFunc(items, func(t rdf.Term) bool { return r.gone[t] }) {
		return nil, errors.New("a member of the list is marked as deprecated")
	}
	return items, nil
}

// restriction reads a restriction on a property.
func (r *reader) restriction(t, p rdf.Term, depth int) (*reasonerv1.ClassExpr, error) {
	switch {
	case p.Kind != rdf.IRI:
		return nil, errInverse
	case extreme(p):
		return nil, errExtreme
	}
	if known := r.terms[p.Value]; known != nil && known.Kind == data {
		return nil, errDatatype
	}
	property := r.property(p)
	if v, ok := r.g.Value(t, owl("someValuesFrom")); ok {
		f, err := r.expr(v, depth+1)
		return engine.SomeExpr(property, f), err
	}
	if v, ok := r.g.Value(t, owl("allValuesFrom")); ok {
		f, err := r.expr(v, depth+1)
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
			All: &reasonerv1.Restriction{Property: property, Filler: f}}}, err
	}
	if v, ok := r.g.Value(t, owl("hasValue")); ok {
		if v.Kind != rdf.IRI {
			return nil, errDatatype
		}
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: property, Individual: r.term(v, individual)}}}, nil
	}
	return r.counted(t, property, depth)
}

// counted reads a restriction on how many values there are.
func (r *reader) counted(t rdf.Term, property string, depth int) (*reasonerv1.ClassExpr, error) {
	filler := engine.Named(Thing)
	if c, ok := r.g.Value(t, owl("onClass")); ok {
		var err error
		if filler, err = r.expr(c, depth+1); err != nil {
			return nil, err
		}
	}
	for _, n := range []string{"cardinality", "minCardinality", "maxCardinality"} {
		v, ok := r.g.Value(t, owl(n))
		if !ok {
			if v, ok = r.g.Value(t, owl(qualified[n])); !ok {
				continue
			}
		}
		count, err := strconv.Atoi(v.Value)
		if err != nil || count < 0 {
			return nil, fmt.Errorf("%q is not a count", v.Value)
		}
		return countExpr(n, count, property, filler)
	}
	return nil, errors.New("this kind of restriction is not supported")
}

// qualified gives the predicate that goes with owl:onClass.
var qualified = map[string]string{"cardinality": "qualifiedCardinality", "minCardinality": "minQualifiedCardinality",
	"maxCardinality": "maxQualifiedCardinality"}

// countExpr writes a count as an expression, which works for none, one and at most one.
func countExpr(kind string, n int, property string, filler *reasonerv1.ClassExpr) (*reasonerv1.ClassExpr, error) {
	some := engine.SomeExpr(property, filler)
	most := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
		MaxCard: &reasonerv1.Cardinality{Property: property, N: uint32(n), Filler: filler}}}
	switch {
	case n > 1:
		return nil, errors.New("counts above one are not supported, SHACL shapes can check them")
	case kind == "maxCardinality" || kind == "cardinality" && n == 0:
		return most, nil
	case kind == "minCardinality" && n == 0:
		return engine.Named(Thing), nil
	case kind == "minCardinality":
		return some, nil
	}
	return and(some, most), nil
}

// loose lists the expressions that belong to no axiom, so that nothing is left out in silence. Those inside an axiom
// that was skipped are listed with it.
func (r *reader) loose() {
	held := map[rdf.Term]bool{}
	for _, t := range r.g.Triples() {
		held[t.O] = true
	}
	for _, k := range []string{"Restriction", "Class"} {
		for _, n := range r.g.Subjects(rdfType, owl(k)) {
			says := len(r.g.Objects(n, rdf.I(rdf.RDFS+"subClassOf"))) + len(r.g.Objects(n, owl("equivalentClass")))
			if n.Kind == rdf.BNode && !r.used[n] && !held[n] && says == 0 {
				r.skip("an expression", "it belongs to no axiom")
			}
		}
	}
}
