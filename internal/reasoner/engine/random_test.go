// Random statements that are all true in one small made-up world. Such statements can never contradict each other, and
// nothing that is false in that world may be said to follow from them.

package engine

import (
	"fmt"
	"math/rand"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

const (
	worldClasses = 4
	worldRoles   = 3
	worldNodes   = 3
)

// world is an interpretation: who is in which class and what is linked to what.
type world struct {
	in    [worldClasses][worldNodes]bool
	links [worldRoles][worldNodes][worldNodes]bool
	rnd   *rand.Rand
	pre   string
}

// newWorld draws a world.
func newWorld(seed int64) *world {
	w := &world{rnd: rand.New(rand.NewSource(seed)), pre: fmt.Sprintf("k%d_", seed)}
	for n := range worldNodes {
		for c := range worldClasses {
			w.in[c][n] = w.rnd.Intn(3) == 0
		}
		for r := range worldRoles {
			for m := range worldNodes {
				w.links[r][n][m] = w.rnd.Intn(4) == 0
			}
		}
	}
	return w
}

// class, role and node name things. The prefix keeps worlds apart.
func (w *world) class(i int) string { return fmt.Sprintf("%sC%d", w.pre, i) }

// role names a relation.
func (w *world) role(i int) string { return fmt.Sprintf("%sr%d", w.pre, i) }

// node names an individual.
func (w *world) node(i int) string { return fmt.Sprintf("%sn%d", w.pre, i) }

// index reads the number at the end of a name.
func index(name string) int { return int(name[len(name)-1] - '0') }

// holds tells whether an individual of the world is in a class expression.
func (w *world) holds(e *reasonerv1.ClassExpr, n int) bool {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return w.in[index(v.Named)][n]
	case *reasonerv1.ClassExpr_And:
		return w.holds(v.And.GetItems()[0], n) && w.holds(v.And.GetItems()[1], n)
	case *reasonerv1.ClassExpr_Not:
		return !w.holds(v.Not, n)
	case *reasonerv1.ClassExpr_HasValue:
		return w.links[index(v.HasValue.GetProperty())][n][index(v.HasValue.GetIndividual())]
	case *reasonerv1.ClassExpr_Some:
		return w.count(v.Some.GetProperty(), v.Some.GetFiller(), n) > 0
	case *reasonerv1.ClassExpr_MaxCard:
		return w.count(v.MaxCard.GetProperty(), v.MaxCard.GetFiller(), n) <= int(v.MaxCard.GetN())
	case *reasonerv1.ClassExpr_All:
		no := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: v.All.GetFiller()}}
		return w.count(v.All.GetProperty(), no, n) == 0
	}
	return true
}

// count is how many links of a role lead from n into a class.
func (w *world) count(role string, filler *reasonerv1.ClassExpr, n int) int {
	total := 0
	for m := range worldNodes {
		if w.links[index(role)][n][m] && (filler == nil || w.holds(filler, m)) {
			total++
		}
	}
	return total
}

// every tells whether a condition holds for all triples of individuals.
func every(f func(a, b, c int) bool) bool {
	for a := range worldNodes {
		for b := range worldNodes {
			for c := range worldNodes {
				if !f(a, b, c) {
					return false
				}
			}
		}
	}
	return true
}

// truth tells whether a statement about classes or individuals is true in the world.
func (w *world) truth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return every(func(n, _, _ int) bool {
			return !w.holds(a.SubClassOf.GetSub(), n) || w.holds(a.SubClassOf.GetSup(), n)
		})
	case *reasonerv1.Statement_ClassAssertion:
		return w.holds(a.ClassAssertion.GetClass(), index(a.ClassAssertion.GetIndividual()))
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return w.links[index(p.GetProperty())][index(p.GetSubject())][index(p.GetIndividual())]
	case *reasonerv1.Statement_DifferentFrom:
		return true
	}
	return w.propertyTruth(st)
}

// propertyTruth tells whether a statement about properties is true in the world.
func (w *world) propertyTruth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		ch, sup := a.SubPropertyOf.GetChain(), &w.links[index(a.SubPropertyOf.GetSup())]
		p, q := &w.links[index(ch[0])], &w.links[index(ch[len(ch)-1])]
		return every(func(x, y, z int) bool {
			if len(ch) == 1 {
				return !p[x][y] || sup[x][y]
			}
			return !p[x][y] || !q[y][z] || sup[x][z]
		})
	case *reasonerv1.Statement_Characteristic:
		p := &w.links[index(a.Characteristic.GetProperty())]
		return w.hasCharacteristic(p, a.Characteristic.GetCharacteristic())
	case *reasonerv1.Statement_InverseOf:
		p, q := &w.links[index(a.InverseOf.GetProperty())], &w.links[index(a.InverseOf.GetInverse())]
		return every(func(x, y, _ int) bool { return p[x][y] == q[y][x] })
	case *reasonerv1.Statement_Domain:
		p := &w.links[index(a.Domain.GetProperty())]
		return every(func(x, y, _ int) bool { return !p[x][y] || w.holds(a.Domain.GetDomain(), x) })
	case *reasonerv1.Statement_Range:
		p := &w.links[index(a.Range.GetProperty())]
		return every(func(x, y, _ int) bool { return !p[x][y] || w.holds(a.Range.GetRange(), y) })
	}
	return false
}

// hasCharacteristic checks a characteristic of a relation in the world.
func (w *world) hasCharacteristic(p *[worldNodes][worldNodes]bool, c reasonerv1.Characteristic) bool {
	return every(func(x, y, z int) bool {
		switch c {
		case reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:
			return !p[x][y] || !p[y][z] || p[x][z]
		case reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:
			return p[x][y] == p[y][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC:
			return !p[x][y] || !p[y][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE:
			return !p[x][x]
		case reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL:
			return !p[x][y] || !p[x][z] || y == z
		}
		return !p[y][x] || !p[z][x] || y == z
	})
}

// anyClass draws a class expression for the left (or, with right, the right) side of a statement.
func (w *world) anyClass(right bool) *reasonerv1.ClassExpr {
	c, r := Named(w.class(w.rnd.Intn(worldClasses))), w.role(w.rnd.Intn(worldRoles))
	other := Named(w.class(w.rnd.Intn(worldClasses)))
	forms := 5
	if right {
		forms = 8
	}
	switch w.rnd.Intn(forms) {
	case 2:
		return andExpr(c, other)
	case 3:
		return SomeExpr(r, c)
	case 4:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: r, Individual: w.node(w.rnd.Intn(worldNodes))}}}
	case 5:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
			All: &reasonerv1.Restriction{Property: r, Filler: c}}}
	case 6:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Not{Not: c}}
	case 7:
		return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
			MaxCard: &reasonerv1.Cardinality{Property: r, N: uint32(w.rnd.Intn(2)), Filler: c}}}
	}
	return c
}

// anyStatement draws a statement, true or not.
func (w *world) anyStatement() *reasonerv1.Statement {
	r, q := w.role(w.rnd.Intn(worldRoles)), w.role(w.rnd.Intn(worldRoles))
	c := Named(w.class(w.rnd.Intn(worldClasses)))
	a, b := w.node(w.rnd.Intn(worldNodes)), w.node(w.rnd.Intn(worldNodes))
	switch w.rnd.Intn(12) {
	case 0:
		return KindOf(r, q)
	case 1:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_SubPropertyOf{SubPropertyOf: &reasonerv1.
			SubPropertyOf{Chain: []string{r, q}, Sup: w.role(w.rnd.Intn(worldRoles))}}}
	case 2:
		return Has(r, reasonerv1.Characteristic(1+w.rnd.Intn(6)))
	case 3:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
			InverseOf: &reasonerv1.InverseOf{Property: r, Inverse: q}}}
	case 4:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
			Domain: &reasonerv1.PropertyDomain{Property: r, Domain: c}}}
	case 5:
		return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
			Range: &reasonerv1.PropertyRange{Property: r, Range: c}}}
	case 6:
		return Typed(a, w.anyClass(true))
	case 7:
		return Linked(a, r, b)
	}
	return SubClass(w.anyClass(false), w.anyClass(true))
}

// statements draws up to n statements that are true in the world, with its individuals stated to be different.
func (w *world) statements(n int) []*reasonerv1.Statement {
	out := []*reasonerv1.Statement{different(w.node(0), w.node(1), w.node(2))}
	for range 20 * n {
		if st := w.anyStatement(); len(out) < n && w.truth(st) {
			out = append(out, st)
		}
	}
	return out
}

// TestNothingFalseFollows asks random questions over random true statements: the statements never contradict each
// other, and every answer passes checkVerdict.
func TestNothingFalseFollows(t *testing.T) {
	answers := map[reasonerv1.Truth]int{}
	for seed := range int64(1500) {
		w := newWorld(seed)
		b, err := NewBase(w.statements(9))
		if err != nil {
			t.Fatal(err)
		}
		if !b.Model.Consistent() {
			t.Fatalf("seed %d: true statements contradict: %v", seed, b.Statements)
		}
		for range 12 {
			answers[checkVerdict(t, w, b, w.anyStatement())]++
		}
	}
	if answers[yes] < 1000 || answers[no] < 200 {
		t.Fatalf("too few answers to mean anything: %v", answers)
	}
}

// checkVerdict asks one question: what follows must be true in the world the statements came from, and what is refuted
// must be false there. It takes the proof at its word too: the statements it rests on must give the same answer alone.
func checkVerdict(t *testing.T, w *world, b *Base, st *reasonerv1.Statement) reasonerv1.Truth {
	t.Helper()
	v, err := b.Ask(st)
	if err != nil {
		t.Fatalf("%v: %v", st, err)
	}
	if v.Truth == yes && !w.truth(st) || v.Truth == no && w.truth(st) && !w.vacuous(st) {
		t.Fatalf("%v is said to be %v from %v", st, v.Truth, b.Statements)
	}
	if v.Truth == unknown {
		return v.Truth
	}
	part, err := NewBase(pick(b.Statements, v.Proof.Leaves()))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := part.Ask(st); err != nil || again.Truth != v.Truth {
		t.Fatalf("the proof of %v does not stand alone: %v %v", st, again.Truth, err)
	}
	return v.Truth
}

// vacuous tells whether a class statement is true in the world only because its left side has no member there: such a
// statement may be refuted, since "no" says that a member of the left side could not be in the right.
func (w *world) vacuous(st *reasonerv1.Statement) bool {
	s := st.GetSubClassOf()
	return s != nil && every(func(n, _, _ int) bool { return !w.holds(s.GetSub(), n) })
}
