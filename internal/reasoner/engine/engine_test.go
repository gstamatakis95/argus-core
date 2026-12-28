// Tests of the reasoner by example: each case states a few things, asks one and checks the answer and what it rests on.

package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

const (
	yes     = reasonerv1.Truth_TRUTH_YES
	no      = reasonerv1.Truth_TRUTH_NO
	unknown = reasonerv1.Truth_TRUTH_UNKNOWN
)

// isa states that every sub is a sup.
func isa(sub, sup string) *reasonerv1.Statement {
	return SubClass(Named(sub), Named(sup))
}

// part states that every a is part of some b by a relation.
func part(a, b, relation string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PartOf{
		PartOf: &reasonerv1.PartOf{Part: a, Whole: b, Relation: relation}}}
}

// disjointClasses states that classes share no member.
func disjointClasses(names ...string) *reasonerv1.Statement {
	l := &reasonerv1.ClassList{}
	for _, n := range names {
		l.Items = append(l.Items, Named(n))
	}
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointClasses{DisjointClasses: l}}
}

// domain states what a property starts from.
func domain(r, c string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
		Domain: &reasonerv1.PropertyDomain{Property: r, Domain: Named(c)}}}
}

// valueRange states what a property leads to.
func valueRange(r, c string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
		Range: &reasonerv1.PropertyRange{Property: r, Range: Named(c)}}}
}

// different states that names are different individuals.
func different(names ...string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DifferentFrom{
		DifferentFrom: &reasonerv1.Names{Names: names}}}
}

// key states a key.
func key1(c, r string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_HasKey{
		HasKey: &reasonerv1.HasKey{Class: c, Properties: []string{r}}}}
}

// only is the class of the things that a property leads from to nothing but members of a class.
func only(r, c string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_All{
		All: &reasonerv1.Restriction{Property: r, Filler: Named(c)}}}
}

// none is the class of the things that have no value of a property.
func none(r string) *reasonerv1.ClassExpr {
	return &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_MaxCard{MaxCard: &reasonerv1.Cardinality{Property: r}}}
}

const (
	transitive = reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE
	functional = reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	symmetric  = reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC
	asymmetric = reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC
)

// base builds a base over the built-in axioms and the statements, positions start after the axioms.
func base(t *testing.T, sts ...*reasonerv1.Statement) *Base {
	t.Helper()
	b, err := NewBase(append(Axioms(), sts...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAsk checks answers and the statements each proof rests on (counted from 0, the built-in ones below 0).
func TestAsk(t *testing.T) {
	car := []*reasonerv1.Statement{
		part("Piston", "Engine", "component_of"), part("Engine", "Car", "component_of"), isa("Car", "Vehicle"),
		disjointClasses("Vehicle", "Person"), isa("V8", "Engine"),
		Typed("e1", Named("V8")), Linked("p9", "component_of", "e1"), Linked("e1", "component_of", "c1"),
		valueRange("owned_by", "Person"), Linked("c1", "owned_by", "ann"), Typed("c1", Named("Car")),
	}
	for _, c := range []struct {
		name  string
		given []*reasonerv1.Statement
		ask   *reasonerv1.Statement
		want  reasonerv1.Truth
		rests []int
	}{
		{"stated part", car, part("Engine", "Car", ""), yes, []int{1}},
		{"part of a part", car, part("Piston", "Vehicle", ""), yes, []int{-2, 0, 1, 2}},
		{"component of is not said to be followed on", car, part("Piston", "Car", "component_of"), unknown, nil},
		{"a kind of engine", car, part("V8", "Car", ""), yes, []int{1, 4}},
		{"the other way round is open", car, part("Car", "Engine", ""), unknown, nil},
		{"instances", car, Linked("p9", PartOf, "c1"), yes, []int{-2, 0, 6, 7}},
		{"the opposite relation", car, Linked("c1", HasPart, "e1"), yes, []int{-1, 0, 7}},
		{"disjoint kinds", car, isa("Car", "Person"), no, []int{2, 3}},
		{"by range", car, Typed("ann", Named("Person")), yes, []int{8, 9}},
		{"a person is no car", car, Typed("ann", Named("Car")), no, []int{2, 3, 8, 9}},
		{"an engine is in some vehicle", car, Typed("e1", SomeExpr(PartOf, Named("Vehicle"))), yes,
			[]int{1, 2, 4, 5}},
		{"transitive", car, Has(PartOf, transitive), yes, []int{-2}},
		{"not transitive as far as known", car, Has("component_of", transitive), unknown, nil},
		{"a kind of relation", car, KindOf("component_of", PartOf), yes, []int{0}},
		{"unknown names", car, isa("Boat", "Vehicle"), unknown, nil},
		{"functional makes one", list(Has("vin", functional), Linked("a", "vin", "x"), Linked("a", "vin", "y")),
			sameStatement("x", "y"), yes, []int{0, 1, 2}},
		{"facts carry over", list(sameStatement("a", "b"), Typed("a", Named("C"))), Typed("b", Named("C")), yes,
			[]int{0, 1}},
		{"a key", list(key1("P", "tax"), Typed("a", Named("P")), Typed("b", Named("P")), Linked("a", "tax", "t"),
			Linked("b", "tax", "t")), sameStatement("a", "b"), yes, []int{0, 1, 2, 3, 4}},
		{"both", list(isa("A", "B"), isa("A", "C")), SubClass(Named("A"), andExpr(Named("B"), Named("C"))), yes,
			[]int{0, 1}},
		{"domain of a class link", list(SubClass(Named("A"), SomeExpr("r", Named("B"))), domain("r", "D")),
			isa("A", "D"), yes, []int{0, 1}},
		{"a range says what everything leads to", list(valueRange("r", "A")), SubClass(Named(topIRI), only("r", "A")),
			yes, []int{0}},
		{"some and none", list(SubClass(Named("A"), SomeExpr("r", Named("B"))), SubClass(Named("A"), none("r"))),
			isa("A", bottomIRI), yes, []int{0, 1}},
		{"a link where none is allowed", list(Typed("a", none("r"))), Linked("a", "r", "b"), no, []int{0}},
		{"everything is itself", nil, sameStatement("x", "x"), yes, nil},
		{"asymmetric refuses the way back", list(Has("r", asymmetric), Linked("a", "r", "b")),
			Linked("b", "r", "a"), no, []int{0, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := base(t, c.given...)
			v, err := b.Ask(c.ask)
			if err != nil || v.Truth != c.want {
				t.Fatalf("%v %v, want %v", v.Truth, err, c.want)
			}
			if c.rests == nil {
				return
			}
			var got []int
			for _, i := range v.Proof.Leaves() {
				got = append(got, i-len(Axioms()))
			}
			if !reflect.DeepEqual(got, c.rests) {
				t.Fatalf("rests on %v, want %v", got, c.rests)
			}
		})
	}
}

// TestProofReads checks a proof's words.
func TestProofReads(t *testing.T) {
	b := base(t, part("Piston", "Engine", ""), part("Engine", "Car", ""))
	v, err := b.Ask(part("Piston", "Car", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := sentence(v.Proof.Conclusion); got != "every Piston part_of some Car" || v.Proof.Rule != "el-cr11" {
		t.Fatalf("%q by %s", got, v.Proof.Rule)
	}
	if len(v.Proof.Premises) != 2 || v.Proof.Premises[0].Rule != "stated" {
		t.Fatalf("premises %+v", v.Proof.Premises)
	}
}

// TestExplain finds both independent reasons, each minimal.
func TestExplain(t *testing.T) {
	b := base(t, isa("A", "B"), isa("B", "D"), isa("A", "C"), isa("C", "D"), isa("D", "E"))
	sets, complete, err := b.Explain(context.Background(), isa("A", "D"), 5)
	if err != nil || !complete || !reflect.DeepEqual(sets, [][]int{{2, 3}, {4, 5}}) {
		t.Fatalf("%v %v %v", sets, complete, err)
	}
	sets, complete, _ = b.Explain(context.Background(), isa("A", "D"), 1)
	if len(sets) != 1 || complete {
		t.Fatalf("one of two: %v %v", sets, complete)
	}
}

// TestWhyNot checks that the repairs work and that a contradiction is never offered.
func TestWhyNot(t *testing.T) {
	b := base(t, part("Piston", "Engine", "inside"), isa("Engine", "Machine"), disjointClasses("Engine", "Car"),
		SubClass(Named("Wheel"), SomeExpr("fitted_to", Named("Car"))))
	for _, c := range []struct {
		ask, want *reasonerv1.Statement
	}{
		{part("Wheel", "Car", ""), KindOf("fitted_to", PartOf)},
		{part("Piston", "Car", ""), SubClass(Named("Engine"), SomeExpr(PartOf, Named("Car")))},
		{isa("Piston", "Machine"), isa("Piston", "Engine")},
	} {
		rs, err := b.WhyNot(context.Background(), c.ask, 10)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rs {
			found = found || r.Add.String() == c.want.String()
			next := base(t, append(append([]*reasonerv1.Statement{}, b.Statements[2:]...), r.Add)...)
			if v, _ := next.Ask(c.ask); v.Truth != yes || len(next.Conflicts()) > 0 {
				t.Fatalf("%v does not repair %v", r.Add, c.ask)
			}
		}
		if !found {
			t.Fatalf("no %v in %v", c.want, rs)
		}
	}
}

// TestConflicts reports a class that can have no member and an individual at fault, once each.
func TestConflicts(t *testing.T) {
	b := base(t, disjointClasses("A", "B"), isa("C", "A"), isa("C", "B"), Typed("x", Named("A")),
		Typed("x", Named("B")))
	got := map[string][]int{}
	for _, c := range b.Conflicts() {
		got[c.Subject] = c.Proof.Leaves()
	}
	if !reflect.DeepEqual(got, map[string][]int{"C": {2, 3, 4}, "x": {2, 5, 6}}) {
		t.Fatalf("%v", got)
	}
}

// TestNothing reports statements that leave no room for anything.
func TestNothing(t *testing.T) {
	b := base(t, isa(topIRI, "A"), isa("A", bottomIRI))
	if b.Model.Consistent() {
		t.Fatal("a world without anything was accepted")
	}
	cs := b.Conflicts()
	if last := cs[len(cs)-1]; last.Subject != topIRI || !reflect.DeepEqual(last.Proof.Leaves(), []int{2, 3}) {
		t.Fatalf("%v", cs)
	}
}

// TestUnsupported refuses what the rules cannot read instead of leaving it out.
func TestUnsupported(t *testing.T) {
	or := &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_Or{
		Or: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{Named("B"), Named("C")}}}}
	if _, err := NewBase(list(SubClass(Named("A"), or))); err == nil {
		t.Fatal("a union on the right was accepted")
	}
	if v, err := base(t, isa("A", "B")).Ask(SubClass(Named("A"), or)); err != nil || v.Truth != yes {
		t.Fatalf("a union on the right can still be asked: %v %v", v.Truth, err)
	}
	if v, err := base(t, isa("B", "D"), isa("C", "D")).Ask(SubClass(or, Named("D"))); err != nil || v.Truth != yes {
		t.Fatalf("a union on the left: %v %v", v.Truth, err)
	}
	if v, err := base(t, Has("r", symmetric), Linked("a", "r", "b")).Ask(Linked("b", "r", "a")); err != nil ||
		v.Truth != yes {
		t.Fatalf("symmetric: %v %v", v.Truth, err)
	}
}

// TestTooMuch checks that a model that would outgrow the memory is refused.
func TestTooMuch(t *testing.T) {
	sts := Axioms()
	for i := range 4000 {
		sts = append(sts, Linked(fmt.Sprint("n", i), PartOf, fmt.Sprint("n", i+1)))
	}
	if _, err := Build(sts); !errors.Is(err, ErrTooMuch) {
		t.Fatal(err)
	}
}
