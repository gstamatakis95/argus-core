// Class expressions to concepts. A named class is its own concept. Anything else gets a fresh concept defined by
// axioms in the direction the position needs, so the rules only ever see named concepts.

package engine

import (
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// concept returns the concept that stands for an expression in a position of the given polarity.
func (k *kb) concept(e *reasonerv1.ClassExpr, pol polarity) int32 {
	if e == nil {
		return topConcept
	}
	if n, ok := e.Expr.(*reasonerv1.ClassExpr_Named); ok {
		return k.concepts.id(n.Named)
	}
	x := k.freshConcept(e)
	if pol&positive != 0 {
		k.definePositive(x, e)
	}
	if pol&negative != 0 {
		k.defineNegative(x, e)
	}
	return x
}

// definePositive adds axioms that make x imply the expression (x ⊑ e).
func (k *kb) definePositive(x int32, e *reasonerv1.ClassExpr) {
	src := k.cur
	switch v := e.Expr.(type) {
	case *reasonerv1.ClassExpr_And:
		for _, item := range v.And.GetItems() {
			k.gcis = append(k.gcis, gci{lhs: []int32{x}, rhs: k.concept(item, positive), src: src})
		}
	case *reasonerv1.ClassExpr_Some:
		k.someRHS = append(k.someRHS, existential{concept: x, role: k.role(v.Some.GetProperty()),
			filler: k.concept(v.Some.GetFiller(), positive), src: src})
	case *reasonerv1.ClassExpr_All:
		k.allRHS = append(k.allRHS, existential{concept: x, role: k.role(v.All.GetProperty()),
			filler: k.concept(v.All.GetFiller(), positive), src: src})
	case *reasonerv1.ClassExpr_HasValue:
		r, n := k.role(v.HasValue.GetProperty()), k.node(v.HasValue.GetIndividual())
		k.someRHS = append(k.someRHS, existential{concept: x, role: r, filler: k.nominalOf(n), src: src})
		k.hasValueRHS = append(k.hasValueRHS, hasValue{concept: x, role: r, node: n, src: src})
	case *reasonerv1.ClassExpr_MaxCard:
		k.atMost(x, v.MaxCard)
	case *reasonerv1.ClassExpr_Not:
		k.gcis = append(k.gcis, gci{lhs: []int32{x, k.concept(v.Not, negative)}, rhs: bottomConcept, src: src})
	default:
		k.warn(src, "or is only supported on the left-hand side")
	}
}

// atMost makes x imply a limit on the values of a property. No value at all is written as "not some", which the rules
// for classes know too.
func (k *kb) atMost(x int32, m *reasonerv1.Cardinality) {
	switch m.GetN() {
	case 0:
		some := k.concept(SomeExpr(m.GetProperty(), m.GetFiller()), negative)
		k.gcis = append(k.gcis, gci{lhs: []int32{x, some}, rhs: bottomConcept, src: k.cur})
	case 1:
		k.maxCards = append(k.maxCards, maxCard{concept: x, role: k.role(m.GetProperty()),
			filler: k.concept(m.GetFiller(), negative), src: k.cur})
	default:
		k.warn(k.cur, "at most N is supported for 0 and 1 only")
	}
}

// defineNegative adds axioms that make the expression imply x (e ⊑ x).
func (k *kb) defineNegative(x int32, e *reasonerv1.ClassExpr) {
	src := k.cur
	switch v := e.Expr.(type) {
	case *reasonerv1.ClassExpr_And:
		lhs := make([]int32, 0, len(v.And.GetItems()))
		for _, item := range v.And.GetItems() {
			lhs = append(lhs, k.concept(item, negative))
		}
		k.gcis = append(k.gcis, gci{lhs: lhs, rhs: x, src: src})
	case *reasonerv1.ClassExpr_Or:
		for _, item := range v.Or.GetItems() {
			k.gcis = append(k.gcis, gci{lhs: []int32{k.concept(item, negative)}, rhs: x, src: src})
		}
	case *reasonerv1.ClassExpr_Some:
		k.someLHS = append(k.someLHS, existential{concept: x, role: k.role(v.Some.GetProperty()),
			filler: k.concept(v.Some.GetFiller(), negative), src: src})
	case *reasonerv1.ClassExpr_HasValue:
		n := k.node(v.HasValue.GetIndividual())
		k.someLHS = append(k.someLHS, existential{concept: x, role: k.role(v.HasValue.GetProperty()),
			filler: k.nominalOf(n), src: src})
	default:
		k.warn(src, "all, not and at most are only supported on the right-hand side")
	}
}
