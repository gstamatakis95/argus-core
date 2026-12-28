// Tests of what makes two things one: names that are the same, literals of the same value, long rows of merges, and the
// proofs that rest on them.

package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// valued states that a property links an individual to a literal, written as text^datatype.
func valued(a, r, literal string) *reasonerv1.Statement {
	text, datatype, _ := strings.Cut(literal, "^")
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{
		PropertyAssertion: &reasonerv1.PropertyAssertion{Subject: a, Property: r,
			Object: &reasonerv1.PropertyAssertion_Literal{
				Literal: &reasonerv1.Literal{Lexical: text, Datatype: datatype}}}}}
}

// bare builds a base of nothing but the statements.
func bare(t *testing.T, sts ...*reasonerv1.Statement) *Base {
	t.Helper()
	b, err := NewBase(sts)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestProofsNameTheSameAs checks that a proof lists the statements that make two names one, also in the rules that work
// on the one name that is kept.
func TestProofsNameTheSameAs(t *testing.T) {
	for _, c := range []struct {
		name  string
		given []*reasonerv1.Statement
		ask   *reasonerv1.Statement
		want  []int
	}{
		{"a value every member has", list(sameStatement("v", "w"), SubClass(Named("C"), value("r", "w")),
			Typed("a", Named("C"))), Linked("a", "r", "v"), []int{0, 1, 2}},
		{"asked for a value", list(sameStatement("v", "w"), Linked("a", "r", "v")), Typed("a", value("r", "w")),
			[]int{0, 1}},
		{"a range of the relation above", list(KindOf("r", "s"), valueRange("s", "D"),
			SubClass(Named("A"), SomeExpr("r", Named("B"))), SubClass(SomeExpr("r", Named("D")), Named("E"))),
			isa("A", "E"), []int{0, 1, 2, 3}},
	} {
		b := bare(t, c.given...)
		v, err := b.Ask(c.ask)
		if err != nil || v.Truth != yes || !reflect.DeepEqual(v.Proof.Leaves(), c.want) {
			t.Errorf("%s: %+v %v, want %v", c.name, v, err, c.want)
			continue
		}
		sets, complete, err := b.Explain(context.Background(), c.ask, 5)
		if err != nil || !complete || !reflect.DeepEqual(sets, [][]int{c.want}) {
			t.Errorf("%s is explained by %v %v %v", c.name, sets, complete, err)
		}
	}
	b := bare(t, Linked("a", "r", "b"), negated("a", "r", "c"), sameStatement("b", "c"))
	if got := b.Conflicts()[0].Proof.Leaves(); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("the contradiction rests on %v", got)
	}
}

// TestDifferentNamesBoth checks the words and the proof of two individuals that are stated to be different and are one.
func TestDifferentNamesBoth(t *testing.T) {
	for _, c := range []struct {
		given []*reasonerv1.Statement
		words string
		rests []int
	}{
		{list(different("a", "b"), sameStatement("a", "b")), "a is the same as b", []int{0, 1}},
		{list(different("b", "c"), sameStatement("a", "b"), sameStatement("a", "c")), "b is the same as c",
			[]int{0, 1, 2}},
		{list(sameStatement("a", "b"), sameStatement("a", "c"), different("b", "c")), "b is the same as c",
			[]int{0, 1, 2}},
	} {
		cs := bare(t, c.given...).Conflicts()
		if len(cs) != 1 || !strings.HasPrefix(sentence(cs[0].Proof.Conclusion), c.words+": ") ||
			!reflect.DeepEqual(cs[0].Proof.Leaves(), c.rests) {
			t.Errorf("%v: %+v", c.given, cs)
			continue
		}
		if ps := cs[0].Proof.Premises; len(ps) != 1 || len(ps[0].Leaves()) == 0 {
			t.Errorf("%s has premises that nothing states: %+v", c.words, ps)
		}
	}
	if cs := bare(t, different("a", "a")).Conflicts(); len(cs) != 1 || len(cs[0].Proof.Premises) != 0 {
		t.Errorf("a thing that differs from itself: %+v", cs)
	}
}

// rows are two rows of links by a functional property from one start, so that each merge brings the next one.
func rows(n int) []*reasonerv1.Statement {
	sts := []*reasonerv1.Statement{Has("next", functional), Linked("x0", "next", "y1")}
	for i := range n {
		sts = append(sts, Linked(fmt.Sprint("x", i), "next", fmt.Sprint("x", i+1)))
		if i > 0 {
			sts = append(sts, Linked(fmt.Sprint("y", i), "next", fmt.Sprint("y", i+1)))
		}
	}
	return append(sts, Typed(fmt.Sprint("y", n), Named("End")))
}

// TestManyMerges checks that a long row of merges loses nothing, and that too much work is an error.
func TestManyMerges(t *testing.T) {
	b := bare(t, rows(150)...)
	for _, st := range []*reasonerv1.Statement{Linked("y64", "next", "y65"), Linked("x149", "next", "y150"),
		sameStatement("x150", "y150"), Typed("x150", Named("End"))} {
		if _, ok, err := b.follows(st); err != nil || !ok {
			t.Errorf("%v does not follow: %v", st, err)
		}
	}
	if _, err := build(rows(150), 10_000); !errors.Is(err, ErrTooMuch) {
		t.Errorf("a model that was cut short is returned: %v", err)
	}
}

// TestLiteralValues checks that literals are compared by value and never become an individual.
func TestLiteralValues(t *testing.T) {
	one := Has("p", functional)
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"1^xsd:integer", "01^xsd:integer", true}, {"1^xsd:integer", "1^xsd:int", true},
		{"1^http://www.w3.org/2001/XMLSchema#integer", "1.0^xsd:decimal", true},
		{"true^xsd:boolean", "1^xsd:boolean", true},
		{"2020-01-01T00:00:00Z^xsd:dateTime", "2020-01-01T01:00:00+01:00^xsd:dateTime", true},
		{"a", "a^xsd:string", true}, {"1", "01", false}, {"1^xsd:integer", "2^xsd:integer", false},
		{"1^xsd:integer", "1", false},
	} {
		b := bare(t, one, valued("a", "p", c.a), valued("a", "p", c.b))
		if b.Model.Consistent() != c.same {
			t.Errorf("%s and %s: consistent %v, want %v", c.a, c.b, !c.same, c.same)
		}
		v, err := bare(t, valued("a", "p", c.a)).Ask(valued("a", "p", c.b))
		if err != nil || (v.Truth == yes) != c.same {
			t.Errorf("%s asked as %s: %v %v", c.a, c.b, v.Truth, err)
		}
	}
	b := bare(t, one, valued("a", "p", "x"), Linked("a", "p", "b"), Typed("b", Named("C")), Linked("b", "q", "c"))
	cs := b.Conflicts()
	if len(cs) == 0 || cs[0].Proof.Rule != "literal_individual" ||
		!reflect.DeepEqual(cs[0].Proof.Leaves(), []int{0, 1, 2}) {
		t.Errorf("a value and an individual are one: %+v", cs)
	}
	facts := b.Model.Facts()
	if !facts[Fact{"b", InstanceOf, "C", false}] || !facts[Fact{"b", "q", "c", false}] {
		t.Errorf("the individual lost its facts: %v", facts)
	}
}

// TestUnknownValueMayBeALiteral asks about every value of a property that has a literal: that value is in no class.
func TestUnknownValueMayBeALiteral(t *testing.T) {
	b := bare(t, Has("p", functional), valued("a", "p", "x"), Typed("other", Named("C")))
	if v, err := b.Ask(Typed("a", only("p", "C"))); err != nil || v.Truth != unknown {
		t.Errorf("every value is said to be a C: %v %v", v.Truth, err)
	}
	most := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{
		MaxCard: &reasonerv1.Cardinality{Property: "p", N: 1}}}
	if v, err := b.Ask(Typed("a", most)); err != nil || v.Truth != yes {
		t.Errorf("one value at most: %v %v", v.Truth, err)
	}
}

// TestNewNamesAreThings asks about names that no statement has.
func TestNewNamesAreThings(t *testing.T) {
	b := base(t, isa(topIRI, "A"))
	for _, st := range list(isa("Z", topIRI), Typed("z", Named(topIRI)), isa("Z", "A"), Typed("z", Named("A"))) {
		if v, err := b.Ask(st); err != nil || v.Truth != yes {
			t.Errorf("%v: %v %v", st, v.Truth, err)
		}
	}
	for _, st := range list(isa("Z", "B"), Typed("z", Named("B"))) {
		if v, err := b.Ask(st); err != nil || v.Truth != unknown {
			t.Errorf("%v: %v %v", st, v.Truth, err)
		}
	}
}

// TestWhyNotOnce checks that a repair that several things in between lead to is offered once.
func TestWhyNotOnce(t *testing.T) {
	b := bare(t, Linked("a", "r", "x"), Linked("x", "r", "b"), Linked("a", "r", "y"), Linked("y", "r", "b"))
	rs, err := b.WhyNot(context.Background(), Linked("a", "r", "b"), 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rs {
		if seen[r.Add.String()] {
			t.Errorf("%v is offered twice", r.Add)
		}
		seen[r.Add.String()] = true
	}
	if !seen[Has("r", transitive).String()] {
		t.Errorf("no transitivity in %v", rs)
	}
}
