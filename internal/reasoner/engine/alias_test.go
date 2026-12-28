// Random statements about individuals that go by several names. Whatever is said to follow, or to contradict, must do
// so from the statements its proof rests on, the ones that make two names one included.

package engine

import (
	"context"
	"fmt"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// alias is one of three names of an individual of the world. All of them end in its number.
func (w *world) alias(i int) string {
	return fmt.Sprintf("%s%c%d", w.pre, 'a'+w.rnd.Intn(3), i)
}

// aliasedStatement draws a statement in which individuals go by any of their names, true or not.
func (w *world) aliasedStatement() *reasonerv1.Statement {
	r, i, j := w.role(w.rnd.Intn(worldRoles)), w.rnd.Intn(worldNodes), w.rnd.Intn(worldNodes)
	a, b := w.alias(i), w.alias(j)
	switch w.rnd.Intn(12) {
	case 0, 1, 2:
		return Linked(a, r, b)
	case 3, 4:
		return sameStatement(a, w.alias(i))
	case 5:
		return negated(a, r, b)
	case 6:
		return Typed(a, value(r, b))
	case 7:
		return Typed(a, w.anyClass(true))
	case 8:
		return SubClass(Named(w.class(w.rnd.Intn(worldClasses))), value(r, b))
	case 9:
		return key1(w.class(w.rnd.Intn(worldClasses)), r)
	case 10:
		return Has(r, []reasonerv1.Characteristic{functional, reasonerv1.
			Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL}[w.rnd.Intn(2)])
	}
	return w.anyStatement()
}

// aliasTruth tells whether a statement is true in the world, the ones about names and keys included.
func (w *world) aliasTruth(st *reasonerv1.Statement) bool {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SameAs:
		return index(a.SameAs.GetNames()[0]) == index(a.SameAs.GetNames()[1])
	case *reasonerv1.Statement_NegativePropertyAssertion:
		n := a.NegativePropertyAssertion
		return !w.links[index(n.GetProperty())][index(n.GetSubject())][index(n.GetIndividual())]
	case *reasonerv1.Statement_HasKey:
		c, p := index(a.HasKey.GetClass()), &w.links[index(a.HasKey.GetProperties()[0])]
		return every(func(x, y, v int) bool {
			return x == y || !w.in[c][x] || !w.in[c][y] || !p[x][v] || !p[y][v]
		})
	}
	return w.truth(st)
}

// negated states that a property does not link two individuals.
func negated(a, r, b string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_NegativePropertyAssertion{
		NegativePropertyAssertion: Linked(a, r, b).GetPropertyAssertion()}}
}

// value is the class of the things that a property links to an individual.
func value(r, b string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
		HasValue: &reasonerv1.HasValue{Property: r, Individual: b}}}
}

// TestProofsOfAliasesStandAlone asks random questions over true statements about individuals with several names. No
// answer may be false in the world, and the statements that a proof or an explanation names must give the answer alone.
func TestProofsOfAliasesStandAlone(t *testing.T) {
	answers := map[reasonerv1.Truth]int{}
	for seed := range int64(1500) {
		w := newWorld(seed)
		var sts []*reasonerv1.Statement
		for len(sts) < 12 {
			if st := w.aliasedStatement(); w.aliasTruth(st) {
				sts = append(sts, st)
			}
		}
		b, err := NewBase(sts)
		if err != nil {
			t.Fatal(err)
		}
		if !b.Model.Consistent() {
			t.Fatalf("seed %d: true statements contradict: %v", seed, sts)
		}
		for range 10 {
			answers[checkAliased(t, w, b, w.aliasedStatement())]++
		}
	}
	if answers[yes] < 1000 || answers[no] < 100 {
		t.Fatalf("too few answers to mean anything: %v", answers)
	}
}

// checkAliased asks one question and checks the answer, the first proof before it is shortened, and the explanations.
func checkAliased(t *testing.T, w *world, b *Base, st *reasonerv1.Statement) reasonerv1.Truth {
	t.Helper()
	v, err := b.ask(st, false)
	if err != nil {
		t.Fatalf("%v: %v", st, err)
	}
	if v.Truth == yes && !w.aliasTruth(st) || v.Truth == no && w.aliasTruth(st) && !w.vacuous(st) {
		t.Fatalf("%v is said to be %v from %v", st, v.Truth, b.Statements)
	}
	if v.Truth == unknown {
		return v.Truth
	}
	if b.again(st, v.Truth, v.Proof.Leaves()) == nil {
		t.Fatalf("the proof of %v (%v) does not stand alone: %v of %v", st, v.Truth, v.Proof.Leaves(), b.Statements)
	}
	if v.Truth == yes {
		checkExplained(t, b, st)
	}
	return v.Truth
}

// checkExplained checks that every explanation of a statement is enough for it and has nothing to spare.
func checkExplained(t *testing.T, b *Base, st *reasonerv1.Statement) {
	t.Helper()
	sets, _, err := b.Explain(context.Background(), st, 2)
	if err != nil || len(sets) == 0 {
		t.Fatalf("no explanation of %v: %v", st, err)
	}
	for _, set := range sets {
		if b.again(st, yes, set) == nil {
			t.Fatalf("%v does not follow from %v of %v", st, set, b.Statements)
		}
		for i := range set {
			if b.again(st, yes, append(append([]int{}, set[:i]...), set[i+1:]...)) != nil {
				t.Fatalf("%v follows from less than %v of %v", st, set, b.Statements)
			}
		}
	}
}

// TestConflictsOfAliasesStandAlone draws statements that need not be true and checks that every contradiction is one
// from the statements its proof names.
func TestConflictsOfAliasesStandAlone(t *testing.T) {
	found := 0
	for seed := range int64(1500) {
		w := newWorld(seed)
		sts := []*reasonerv1.Statement{different(w.alias(0), w.alias(1), w.alias(2))}
		for len(sts) < 25 {
			sts = append(sts, w.aliasedStatement())
		}
		b, err := NewBase(sts)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range b.Conflicts() {
			found++
			part, err := NewBase(pick(sts, c.Proof.Leaves()))
			if err != nil {
				t.Fatal(err)
			}
			if len(part.Conflicts()) == 0 {
				t.Fatalf("%q does not follow from %v of %v", sentence(c.Proof.Conclusion), c.Proof.Leaves(), sts)
			}
		}
	}
	if found < 500 {
		t.Fatalf("only %d contradictions", found)
	}
}
