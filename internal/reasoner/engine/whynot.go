// Why not: single statements that would make a missing conclusion follow. Candidates come from what already follows
// about the two ends. Each is tried, and the ones that bring a contradiction are dropped.

package engine

import (
	"context"
	"slices"

	"google.golang.org/protobuf/proto"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

const maxCandidates = 60

// Repair is a statement that would make the asked one follow, and how many other conclusions it brings.
type Repair struct {
	Add         *reasonerv1.Statement
	SideEffects int
}

// WhyNot lists up to limit repairs, the ones with the fewest side effects first.
func (b *Base) WhyNot(ctx context.Context, st *reasonerv1.Statement, limit int) ([]Repair, error) {
	s := &search{ctx: ctx}
	before, conflicts := b.Model.Facts(), len(b.Conflicts())
	asked := map[Fact]bool{}
	if f, ok := factOf(st); ok {
		asked[f] = true
	}
	tries, err := b.candidates(st)
	if err != nil {
		return nil, err
	}
	var out []Repair
	for i, c := range tries {
		if i >= maxCandidates || !s.spend() {
			break
		}
		next, err := NewBase(append(slices.Clone(b.Statements), c))
		if err != nil {
			continue
		}
		_, ok, err := next.follows(st)
		if err != nil {
			return nil, err
		}
		if !ok || len(next.Conflicts()) > conflicts {
			continue
		}
		gained := Missing(next.Model.Facts(), before)
		n := len(slices.DeleteFunc(gained, func(f Fact) bool { return asked[f] }))
		out = append(out, Repair{Add: c, SideEffects: n})
	}
	slices.SortStableFunc(out, func(x, y Repair) int { return x.SideEffects - y.SideEffects })
	return out[:min(limit, len(out))], nil
}

// factOf is the fact a statement says, when it says one.
func factOf(st *reasonerv1.Statement) (Fact, bool) {
	if c, r, d, ok := classLink(st); ok {
		return Fact{c, r, d, r != IsA}, true
	}
	if a := st.GetClassAssertion(); a.GetClass().GetNamed() != "" {
		return Fact{a.GetIndividual(), InstanceOf, a.GetClass().GetNamed(), false}, true
	}
	if a := st.GetPropertyAssertion(); a.GetIndividual() != "" {
		return Fact{a.GetSubject(), a.GetProperty(), a.GetIndividual(), false}, true
	}
	return Fact{}, false
}

// classLink reads a statement as "every c is a d" (relation IsA) or "every c has relation to some d".
func classLink(st *reasonerv1.Statement) (c, r, d string, ok bool) {
	if p := st.GetPartOf(); p != nil {
		return p.GetPart(), RelationOf(p), p.GetWhole(), true
	}
	s := st.GetSubClassOf()
	c = s.GetSub().GetNamed()
	if c == "" {
		return "", "", "", false
	}
	if d = s.GetSup().GetNamed(); d != "" {
		return c, IsA, d, true
	}
	some := s.GetSup().GetSome()
	d = some.GetFiller().GetNamed()
	return c, some.GetProperty(), d, d != ""
}

// candidates are the statements worth trying, each once, the asked one first.
func (b *Base) candidates(st *reasonerv1.Statement) ([]*reasonerv1.Statement, error) {
	var out []*reasonerv1.Statement
	seen := map[string]bool{}
	for _, c := range b.proposals(st) {
		said, err := proto.MarshalOptions{Deterministic: true}.Marshal(&reasonerv1.Statement{Axiom: c.GetAxiom()})
		if err != nil {
			return nil, err
		}
		if !seen[string(said)] {
			seen[string(said)] = true
			out = append(out, c)
		}
	}
	return out, nil
}

// proposals are the statements worth trying, the asked one first. One that several facts lead to is there for each.
func (b *Base) proposals(st *reasonerv1.Statement) []*reasonerv1.Statement {
	out := []*reasonerv1.Statement{st}
	facts := make([]Fact, 0)
	for f := range b.Model.Facts() {
		facts = append(facts, f)
	}
	Sort(facts)
	if c, r, d, ok := classLink(st); ok {
		if r == IsA {
			return append(out, b.kindCandidates(facts, c, d)...)
		}
		return append(out, linkCandidates(facts, c, r, d)...)
	}
	if a := st.GetClassAssertion(); a.GetClass().GetNamed() != "" {
		return append(out, typeCandidates(facts, a.GetIndividual(), a.GetClass().GetNamed())...)
	}
	if a := st.GetPropertyAssertion(); a.GetIndividual() != "" {
		return append(out, relationCandidates(facts, a.GetSubject(), a.GetProperty(), a.GetIndividual())...)
	}
	return out
}

// around lists a name and the ones that facts put above it (up) or below it.
func around(facts []Fact, name string, up bool) []string {
	out := []string{name}
	for _, f := range facts {
		if f.Relation != IsA {
			continue
		}
		if up && f.Subject == name {
			out = append(out, f.Object)
		}
		if !up && f.Object == name {
			out = append(out, f.Subject)
		}
	}
	return out
}

// kindCandidates join a class above c to a class below d.
func (b *Base) kindCandidates(facts []Fact, c, d string) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, x := range around(facts, c, true) {
		for _, y := range around(facts, d, false) {
			if x != y && (x != c || y != d) {
				out = append(out, SubClass(Named(x), Named(y)))
			}
		}
	}
	return out
}

// linkCandidates complete "every c has r to some d" from the links c has: the relation used is a kind of r, what c is
// linked to is a d, or it has r to some d itself and r can be followed step by step.
func linkCandidates(facts []Fact, c, r, d string) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	below := around(facts, d, false)
	for _, x := range around(facts, c, true)[1:] {
		out = append(out, SubClass(Named(x), SomeExpr(r, Named(d))))
	}
	for _, f := range facts {
		if !f.Every || f.Subject != c {
			continue
		}
		if f.Relation != r && slices.Contains(below, f.Object) {
			out = append(out, KindOf(f.Relation, r))
		}
		if f.Relation == r {
			out = append(out, SubClass(Named(f.Object), Named(d)), SubClass(Named(f.Object), SomeExpr(r, Named(d))))
			if hasFact(facts, Fact{f.Object, r, d, true}) {
				out = append(out, Has(r, reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE))
			}
		}
	}
	return out
}

// hasFact looks a fact up in a sorted list.
func hasFact(facts []Fact, f Fact) bool {
	return slices.Contains(facts, f)
}

// typeCandidates join a class of the individual to a class at or below d.
func typeCandidates(facts []Fact, n, d string) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	below := around(facts, d, false)
	for _, y := range below[1:] {
		out = append(out, Typed(n, Named(y)))
	}
	for _, f := range facts {
		if f.Subject != n || f.Relation != InstanceOf {
			continue
		}
		for _, y := range below {
			if f.Object != y {
				out = append(out, SubClass(Named(f.Object), Named(y)))
			}
		}
	}
	return out
}

// relationCandidates complete r(a, b): another relation between them is a kind of r or its opposite, or r leads there
// in two steps.
func relationCandidates(facts []Fact, a, r, b string) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, f := range facts {
		if f.Every || f.Relation == IsA || f.Relation == InstanceOf || f.Relation == SameAs {
			continue
		}
		switch {
		case f.Subject == a && f.Object == b && f.Relation != r:
			out = append(out, KindOf(f.Relation, r))
		case f.Subject == b && f.Object == a:
			out = append(out, wayBack(f.Relation, r))
		case f.Subject == a && f.Relation == r:
			out = append(out, nextStep(facts, f.Object, r, b))
		}
	}
	return out
}

// wayBack states that a relation is the opposite of r, or, when it is r itself, that r goes both ways.
func wayBack(relation, r string) *reasonerv1.Statement {
	if relation == r {
		return Has(r, reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC)
	}
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
		InverseOf: &reasonerv1.InverseOf{Property: relation, Inverse: r}}}
}

// nextStep leads on from a thing in between to b: the link that is missing, or that r can be followed step by step
// when the link is there.
func nextStep(facts []Fact, between, r, b string) *reasonerv1.Statement {
	if hasFact(facts, Fact{between, r, b, false}) {
		return Has(r, reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE)
	}
	return Linked(between, r, b)
}

// with adds a position to a sorted list.
func with(xs []int, i int) []int {
	out := append(slices.Clone(xs), i)
	slices.Sort(out)
	return out
}

// keyOf is a list of positions as a map key.
func keyOf(xs []int) string {
	b := make([]byte, 0, len(xs)*4)
	for _, x := range xs {
		b = append(b, byte(x), byte(x>>8), byte(x>>16), ',')
	}
	return string(b)
}
