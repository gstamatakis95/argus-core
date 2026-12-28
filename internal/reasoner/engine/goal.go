// Goals: what must be derived for a statement to follow. A statement that is not one atom already is asked with fresh
// names: to ask whether every C is a D, a fresh class below C must end up below D. To ask whether a property is
// transitive, three fresh individuals linked in a row must end up linked end to end.

package engine

import (
	"errors"
	"fmt"
	"slices"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

const probePrefix = "_:q"

// errCannotAsk marks a statement that can be stated but not asked.
var errCannotAsk = errors.New("this kind of statement cannot be asked")

// goal is one thing to derive once the assumptions are added.
type goal struct {
	assume []*reasonerv1.Statement
	find   func(m *Model) *hit
	clash  bool
	names  map[string]*reasonerv1.ClassExpr
}

const (
	probeSub = probePrefix + "sub"
	probeSup = probePrefix + "sup"
	probeA   = probePrefix + "a"
	probeB   = probePrefix + "b"
	probeC   = probePrefix + "c"
)

// goalsOf turns a statement into the goals that must all hold for it to follow.
func goalsOf(st *reasonerv1.Statement) ([]goal, error) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return subGoals(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_PartOf:
		return subGoals(Named(a.PartOf.GetPart()), SomeExpr(RelationOf(a.PartOf), Named(a.PartOf.GetWhole())))
	case *reasonerv1.Statement_EquivalentClasses:
		return equivalentGoals(a.EquivalentClasses.GetItems())
	case *reasonerv1.Statement_DisjointClasses:
		return disjointGoals(a.DisjointClasses.GetItems()), nil
	case *reasonerv1.Statement_ClassAssertion:
		return typeGoals(a.ClassAssertion.GetIndividual(), a.ClassAssertion.GetClass())
	case *reasonerv1.Statement_PropertyAssertion:
		return []goal{linkGoal(a.PropertyAssertion)}, nil
	case *reasonerv1.Statement_NegativePropertyAssertion:
		return []goal{{clash: true, assume: []*reasonerv1.Statement{{Axiom: &reasonerv1.Statement_PropertyAssertion{
			PropertyAssertion: a.NegativePropertyAssertion}}}}}, nil
	case *reasonerv1.Statement_SameAs:
		return sameGoals(a.SameAs.GetNames()), nil
	case *reasonerv1.Statement_DifferentFrom:
		return differentGoals(a.DifferentFrom.GetNames()), nil
	}
	return propertyGoals(st)
}

// propertyGoals are the goals of the statements about properties.
func propertyGoals(st *reasonerv1.Statement) ([]goal, error) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		return chainGoals(a.SubPropertyOf.GetChain(), a.SubPropertyOf.GetSup()), nil
	case *reasonerv1.Statement_InverseOf:
		p, q := a.InverseOf.GetProperty(), a.InverseOf.GetInverse()
		return []goal{
			{assume: list(Linked(probeA, p, probeB)), find: findLink(probeB, q, probeA)},
			{assume: list(Linked(probeA, q, probeB)), find: findLink(probeB, p, probeA)}}, nil
	case *reasonerv1.Statement_Characteristic:
		return characteristicGoals(a.Characteristic.GetProperty(), a.Characteristic.GetCharacteristic())
	case *reasonerv1.Statement_Domain:
		return typeGoals(probeA, a.Domain.GetDomain(), Linked(probeA, a.Domain.GetProperty(), probeB))
	case *reasonerv1.Statement_Range:
		return typeGoals(probeB, a.Range.GetRange(), Linked(probeA, a.Range.GetProperty(), probeB))
	case *reasonerv1.Statement_HasKey:
		return keyGoals(a.HasKey), nil
	case *reasonerv1.Statement_DisjointProperties:
		return disjointPropertyGoals(a.DisjointProperties.GetNames()), nil
	}
	return nil, errCannotAsk
}

// list makes a list of statements.
func list(sts ...*reasonerv1.Statement) []*reasonerv1.Statement {
	return sts
}

// subGoals are the goals of sub ⊑ sup, taking a union on the left and an intersection on the right apart.
func subGoals(sub, sup *reasonerv1.ClassExpr) ([]goal, error) {
	if sub == nil || sup == nil {
		return nil, errors.New("both classes are needed")
	}
	if or := sub.GetOr(); or != nil {
		return each(or.GetItems(), func(e *reasonerv1.ClassExpr) ([]goal, error) { return subGoals(e, sup) })
	}
	if and := sup.GetAnd(); and != nil {
		return each(and.GetItems(), func(e *reasonerv1.ClassExpr) ([]goal, error) { return subGoals(sub, e) })
	}
	if not := sup.GetNot(); not != nil {
		return []goal{disjointGoal(sub, not)}, nil
	}
	if sup.GetAll() != nil || sup.GetMaxCard() != nil {
		return typeGoals(probeA, sup, Typed(probeA, sub))
	}
	g := goal{names: map[string]*reasonerv1.ClassExpr{}}
	c, d := sub.GetNamed(), sup.GetNamed()
	if c != "" && (c == d || d == topIRI) {
		g.assume = append(g.assume, SubClass(sub, sup))
	}
	if c == "" {
		c = probeSub
		g.names[c] = sub
		g.assume = append(g.assume, SubClass(Named(c), sub))
	}
	if d == "" {
		d = probeSup
		g.names[d] = sup
		g.assume = append(g.assume, SubClass(sup, Named(d)))
	}
	g.find = func(m *Model) *hit { return m.sub(c, d) }
	return []goal{g}, nil
}

// each joins the goals of every item.
func each(items []*reasonerv1.ClassExpr, f func(*reasonerv1.ClassExpr) ([]goal, error)) ([]goal, error) {
	if len(items) == 0 {
		return nil, errors.New("an empty list of classes")
	}
	var out []goal
	for _, e := range items {
		gs, err := f(e)
		if err != nil {
			return nil, err
		}
		out = append(out, gs...)
	}
	return out, nil
}

// equivalentGoals ask each class below the next one, in a circle.
func equivalentGoals(items []*reasonerv1.ClassExpr) ([]goal, error) {
	if len(items) < 2 {
		return nil, errors.New("two classes are needed")
	}
	var out []goal
	for i, e := range items {
		gs, err := subGoals(e, items[(i+1)%len(items)])
		if err != nil {
			return nil, err
		}
		out = append(out, gs...)
	}
	return out, nil
}

// disjointGoal asks that nothing can be in both classes.
func disjointGoal(a, b *reasonerv1.ClassExpr) goal {
	return goal{assume: list(SubClass(Named(probeSub), a), SubClass(Named(probeSub), b)),
		names: map[string]*reasonerv1.ClassExpr{probeSub: andExpr(a, b)},
		find:  func(m *Model) *hit { return m.sub(probeSub, bottomIRI) }}
}

// disjointGoals ask every pair.
func disjointGoals(items []*reasonerv1.ClassExpr) []goal {
	var out []goal
	for i := range items {
		for _, b := range items[i+1:] {
			out = append(out, disjointGoal(items[i], b))
		}
	}
	return out
}

// typeGoals are the goals of "n is in the class", under extra assumptions.
func typeGoals(n string, class *reasonerv1.ClassExpr, extra ...*reasonerv1.Statement) ([]goal, error) {
	if class == nil {
		return nil, errors.New("a class is needed")
	}
	if and := class.GetAnd(); and != nil {
		return each(and.GetItems(), func(e *reasonerv1.ClassExpr) ([]goal, error) { return typeGoals(n, e, extra...) })
	}
	if not := class.GetNot(); not != nil {
		return []goal{{clash: true, assume: append(list(Typed(n, not)), extra...)}}, nil
	}
	if class.GetAll() != nil || class.GetMaxCard() != nil {
		return valueGoals(n, class, extra)
	}
	g := goal{assume: extra, names: map[string]*reasonerv1.ClassExpr{}}
	d := class.GetNamed()
	switch d {
	case "":
		d = probeSup
		g.names[d] = class
		g.assume = append(append([]*reasonerv1.Statement{}, extra...), SubClass(class, Named(d)))
	case topIRI:
		g.assume = append(slices.Clone(extra), Typed(n, class))
	}
	g.find = func(m *Model) *hit { return m.typed(n, d) }
	return []goal{g}, nil
}

// valueGoals ask about every value of a property: a fresh one must be in the class, or, for "at most", one value too
// many must be a contradiction or turn out to be the same.
func valueGoals(n string, class *reasonerv1.ClassExpr, extra []*reasonerv1.Statement) ([]goal, error) {
	fresh := func(i int) string { return chainNode(10*len(extra) + i) }
	if all := class.GetAll(); all != nil {
		value := fresh(0)
		extra = append(slices.Clone(extra), Linked(n, all.GetProperty(), value))
		return typeGoals(value, all.GetFiller(), extra...)
	}
	most := class.GetMaxCard()
	if most.GetN() > 1 {
		return nil, errCannotAsk
	}
	g := goal{assume: slices.Clone(extra), clash: most.GetN() == 0,
		find: func(m *Model) *hit { return m.same(fresh(0), fresh(1)) }}
	for i := range int(most.GetN()) + 1 {
		g.assume = append(g.assume, Linked(n, most.GetProperty(), fresh(i)))
		if most.GetFiller() != nil {
			g.assume = append(g.assume, Typed(fresh(i), most.GetFiller()))
		}
	}
	return []goal{g}, nil
}

// linkGoal is the goal of a link between two individuals or to a value.
func linkGoal(p *reasonerv1.PropertyAssertion) goal {
	o := p.GetIndividual()
	if l := p.GetLiteral(); l != nil {
		o = ValueKey(l)
	}
	return goal{find: findLink(p.GetSubject(), p.GetProperty(), o)}
}

// findLink looks a link up.
func findLink(a, r, b string) func(*Model) *hit {
	return func(m *Model) *hit { return m.linked(a, r, b) }
}

// sameGoals ask that each name is the first one. Saying that a name is a thing makes it known, so that it is itself.
func sameGoals(names []string) []goal {
	var out []goal
	for i := 1; i < len(names); i++ {
		out = append(out, goal{assume: list(Typed(names[i], Named(topIRI))),
			find: func(m *Model) *hit { return m.same(names[0], names[i]) }})
	}
	return out
}

// differentGoals ask that taking any two as the same is a contradiction.
func differentGoals(names []string) []goal {
	var out []goal
	for i := range names {
		for _, b := range names[i+1:] {
			out = append(out, goal{clash: true, assume: list(sameStatement(names[i], b))})
		}
	}
	return out
}

// sameStatement states that two names are the same individual.
func sameStatement(a, b string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_SameAs{
		SameAs: &reasonerv1.Names{Names: []string{a, b}}}}
}

// chainGoals ask that a row of links along the chain gives sup end to end.
func chainGoals(chain []string, sup string) []goal {
	var g goal
	for i, r := range chain {
		g.assume = append(g.assume, Linked(chainNode(i), r, chainNode(i+1)))
	}
	g.find = findLink(chainNode(0), sup, chainNode(len(chain)))
	return []goal{g}
}

// chainNode names the i-th fresh individual of a chain.
func chainNode(i int) string {
	return fmt.Sprintf("%sn%d", probePrefix, i)
}

// characteristicGoals ask for a characteristic of a property.
func characteristicGoals(r string, c reasonerv1.Characteristic) ([]goal, error) {
	ab, ac := Linked(probeA, r, probeB), Linked(probeA, r, probeC)
	same := func(m *Model) *hit { return m.same(probeB, probeC) }
	switch c {
	case reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:
		return chainGoals([]string{r, r}, r), nil
	case reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:
		return []goal{{assume: list(ab), find: findLink(probeB, r, probeA)}}, nil
	case reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC:
		return []goal{{assume: list(ab, Linked(probeB, r, probeA)), clash: true}}, nil
	case reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE:
		return []goal{{assume: list(Linked(probeA, r, probeA)), clash: true}}, nil
	case reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL:
		return []goal{{assume: list(ab, ac), find: same}}, nil
	case reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL:
		return []goal{{assume: list(Linked(probeB, r, probeA), Linked(probeC, r, probeA)), find: same}}, nil
	}
	return nil, errCannotAsk
}

// keyGoals ask that two members with the same key values are the same individual.
func keyGoals(h *reasonerv1.HasKey) []goal {
	class := Named(h.GetClass())
	g := goal{assume: list(Typed(probeA, class), Typed(probeB, class)),
		find: func(m *Model) *hit { return m.same(probeA, probeB) }}
	for i, p := range h.GetProperties() {
		v := chainNode(i)
		g.assume = append(g.assume, Linked(probeA, p, v), Linked(probeB, p, v))
	}
	return []goal{g}
}

// disjointPropertyGoals ask that no pair of the properties links the same two individuals.
func disjointPropertyGoals(names []string) []goal {
	var out []goal
	for i := range names {
		for _, q := range names[i+1:] {
			out = append(out, goal{clash: true,
				assume: list(Linked(probeA, names[i], probeB), Linked(probeA, q, probeB))})
		}
	}
	return out
}

// refutations are goals of which any one shows that the statement cannot hold: a class that would have to be in both
// sides is empty, or taking the statement as true is a contradiction.
func refutations(st *reasonerv1.Statement) []goal {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return []goal{disjointGoal(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())}
	case *reasonerv1.Statement_PartOf:
		return []goal{disjointGoal(Named(a.PartOf.GetPart()),
			SomeExpr(RelationOf(a.PartOf), Named(a.PartOf.GetWhole())))}
	}
	return []goal{{assume: list(st), clash: true}}
}
