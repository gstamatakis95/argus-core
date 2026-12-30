// Building a model: statements in, everything that follows out. A model is immutable once built, so one can serve many
// questions at the same time.

package engine

import (
	"fmt"
	"slices"
	"strings"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// PartOf and HasPart are the part-whole relations every model knows.
const (
	PartOf  = "part_of"
	HasPart = "has_part"
)

const noStatement int32 = -1

// maxDerived bounds what one model may hold, because a long chain of a relation that can be followed step by step gives
// a link for every pair.
const maxDerived = 2_000_000

// maxSteps bounds the work on one model: as much as 64 rounds over the largest one. Each round that finds individuals
// to be the same is followed by another.
const maxSteps = 64 * maxDerived

// ErrTooMuch is returned for statements from which too much follows.
var ErrTooMuch = fault.TooLarge("too much follows from the statements to hold in one model")

// Unsupported is a statement the rules cannot use.
type Unsupported struct {
	Index int
	Msg   string
}

// Error is the message with the statement's position.
func (u Unsupported) Error() string {
	return fmt.Sprintf("statement %d: %s", u.Index, u.Msg)
}

// Model is what follows from a list of statements.
type Model struct {
	k  *kb
	el *elState
	rl *rlState
}

// Build derives everything that follows from the statements. It refuses a statement the rules cannot use.
func Build(stmts []*reasonerv1.Statement) (*Model, error) {
	return build(stmts, maxSteps)
}

// build is Build with a limit on the work.
func build(stmts []*reasonerv1.Statement, steps int) (*Model, error) {
	k := newKB()
	k.load(stmts)
	if len(k.warnings) > 0 {
		return nil, k.warnings[0]
	}
	m := &Model{k: k, el: classify(k)}
	m.rl = saturate(k, m.el, steps)
	if k.overflow {
		return nil, ErrTooMuch
	}
	return m, nil
}

// Refused lists the statements the rules cannot use, each once.
func Refused(stmts []*reasonerv1.Statement) []Unsupported {
	k := newKB()
	k.load(stmts)
	var out []Unsupported
	for _, w := range k.warnings {
		if len(out) == 0 || out[len(out)-1].Index != w.Index {
			out = append(out, w)
		}
	}
	return out
}

// Axioms are the statements every model starts with: part_of can be followed step by step, and has_part is its
// opposite.
func Axioms() []*reasonerv1.Statement {
	return []*reasonerv1.Statement{
		{Id: "builtin:part_of", Axiom: &reasonerv1.Statement_Characteristic{
			Characteristic: &reasonerv1.PropertyCharacteristic{Property: PartOf,
				Characteristic: reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE}}},
		{Id: "builtin:has_part", Axiom: &reasonerv1.Statement_InverseOf{
			InverseOf: &reasonerv1.InverseOf{Property: PartOf, Inverse: HasPart}}},
	}
}

// Named is the expression of a class.
func Named(name string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Named{Named: name}}
}

// SomeExpr is the expression "some value of the property is a filler".
func SomeExpr(property string, filler *reasonerv1.ClassExpr) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Some{
		Some: &reasonerv1.Restriction{Property: property, Filler: filler}}}
}

// andExpr is the expression of an intersection.
func andExpr(items ...*reasonerv1.ClassExpr) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_And{And: &reasonerv1.ClassList{Items: items}}}
}

// SubClass is the statement sub ⊑ sup.
func SubClass(sub, sup *reasonerv1.ClassExpr) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_SubClassOf{
		SubClassOf: &reasonerv1.SubClassOf{Sub: sub, Sup: sup}}}
}

// Typed is the statement that an individual is in a class.
func Typed(individual string, class *reasonerv1.ClassExpr) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_ClassAssertion{
		ClassAssertion: &reasonerv1.ClassAssertion{Individual: individual, Class: class}}}
}

// Linked is the statement that a property links two individuals.
func Linked(subject, property, object string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{
		PropertyAssertion: &reasonerv1.PropertyAssertion{Subject: subject, Property: property,
			Object: &reasonerv1.PropertyAssertion_Individual{Individual: object}}}}
}

// KindOf is the statement that one property is a kind of another.
func KindOf(sub, sup string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_SubPropertyOf{
		SubPropertyOf: &reasonerv1.SubPropertyOf{Chain: []string{sub}, Sup: sup}}}
}

// Has is the statement that a property has a characteristic.
func Has(property string, c reasonerv1.Characteristic) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Characteristic{
		Characteristic: &reasonerv1.PropertyCharacteristic{Property: property, Characteristic: c}}}
}

// RelationOf is the relation a PartOf names, part_of when it names none.
func RelationOf(p *reasonerv1.PartOf) string {
	if p.GetRelation() == "" {
		return PartOf
	}
	return p.GetRelation()
}

// hit is a conclusion found in a model and the atoms that give it: itself, or what was derived for the individuals its
// names were found to be the same as.
type hit struct {
	says atom
	from []atom
}

// itself is a conclusion that was derived as it is.
func itself(a atom) *hit {
	return &hit{says: a, from: []atom{a}}
}

// sub looks c ⊑ d up by name. A class that can have no member is below every class, and a class that no statement names
// is below what everything is below.
func (m *Model) sub(c, d string) *hit {
	x, okc := m.k.concepts.lookup(c)
	y, okd := m.k.concepts.lookup(d)
	if !okc {
		x = topConcept
	}
	switch {
	case okd && m.el.has(x, y):
		return itself(subAtom(x, y))
	case m.el.has(x, bottomConcept):
		return itself(subAtom(x, bottomConcept))
	}
	return nil
}

// typed looks n : c up by name. An individual that no statement names is in the classes that everything is in.
func (m *Model) typed(n, c string) *hit {
	x, okn := m.k.nodes.lookup(n)
	y, okc := m.k.concepts.lookup(c)
	if !okn && okc && m.el.has(topConcept, y) {
		return itself(subAtom(topConcept, y))
	}
	if !okn || !okc || !m.rl.types[m.rl.canon[x]][y] {
		return nil
	}
	return m.via(typeAtom(x, y), typeAtom(m.rl.canon[x], y), x)
}

// linked looks r(a, b) up by name.
func (m *Model) linked(a, r, b string) *hit {
	x, oka := m.k.nodes.lookup(a)
	y, okb := m.k.nodes.lookup(b)
	p, okr := m.k.roles.lookup(r)
	if !oka || !okb || !okr {
		return nil
	}
	l := relAtom(p, m.rl.canon[x], m.rl.canon[y])
	if !m.rl.rels[l] {
		return nil
	}
	return m.via(relAtom(p, x, y), l, x, y)
}

// via says a derived atom about other names of the same individuals.
func (m *Model) via(says, derived atom, nodes ...int32) *hit {
	h := &hit{says: says, from: []atom{derived}}
	for _, n := range nodes {
		if s := sameAtom(n, m.rl.canon[n]); m.rl.canon[n] != n && !slices.Contains(h.from, s) {
			h.from = append(h.from, s)
		}
	}
	return h
}

// same looks a = b up by name.
func (m *Model) same(a, b string) *hit {
	x, oka := m.k.nodes.lookup(a)
	y, okb := m.k.nodes.lookup(b)
	if !oka || !okb || m.rl.canon[x] != m.rl.canon[y] {
		return nil
	}
	if x == y || m.rl.canon[x] == y || m.rl.canon[y] == x {
		return itself(sameAtom(x, y))
	}
	return m.via(sameAtom(x, y), sameAtom(x, m.rl.canon[x]), y)
}

// Consistent tells whether the statements about individuals are free of contradictions.
func (m *Model) Consistent() bool {
	return len(m.rl.clashes) == 0
}

// hidden tells whether a name was made by the engine.
func hidden(name string) bool {
	return strings.HasPrefix(name, freshPrefix) || strings.HasPrefix(name, probePrefix) ||
		strings.HasPrefix(name, "{") || name == topIRI || name == bottomIRI
}
