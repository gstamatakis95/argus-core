// Normalisation: statements become the small set of axiom shapes the rules run on. Complex class expressions are
// named by fresh internal concepts, defined in the direction the position needs (right-hand side: the fresh
// concept implies the expression, left-hand side: the expression implies it).

package engine

import (
	"fmt"
	"strconv"
	"strings"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/xsd"
)

type polarity int

const (
	positive polarity = 1
	negative polarity = 2
	both     polarity = 3
)

// load normalises every statement into the knowledge base. Statements it cannot use are noted in warnings.
func (k *kb) load(stmts []*reasonerv1.Statement) {
	k.statements = stmts
	for i, st := range stmts {
		k.cur = int32(i)
		k.loadOne(int32(i), st)
	}
}

// loadOne dispatches one statement to the loader for its kind.
func (k *kb) loadOne(src int32, st *reasonerv1.Statement) {
	switch a := st.Axiom.(type) {
	case *reasonerv1.Statement_Declare:
		k.declare(a.Declare)
	case *reasonerv1.Statement_SubClassOf:
		k.subClass(src, a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_EquivalentClasses:
		k.equivalent(src, a.EquivalentClasses.GetItems())
	case *reasonerv1.Statement_DisjointClasses:
		k.disjoint(src, a.DisjointClasses.GetItems())
	case *reasonerv1.Statement_SubPropertyOf:
		k.subProperty(src, a.SubPropertyOf)
	case *reasonerv1.Statement_InverseOf:
		k.inverses = append(k.inverses, rolePair{a: k.role(a.InverseOf.GetProperty()),
			b: k.role(a.InverseOf.GetInverse()), src: src})
	case *reasonerv1.Statement_Characteristic:
		k.characteristic(src, a.Characteristic)
	default:
		k.loadMore(src, st)
	}
}

// loadMore handles the statement kinds about domains, ranges, keys and individuals.
func (k *kb) loadMore(src int32, st *reasonerv1.Statement) {
	switch a := st.Axiom.(type) {
	case *reasonerv1.Statement_Domain:
		r := k.role(a.Domain.GetProperty())
		k.someLHS = append(k.someLHS, existential{role: r, filler: topConcept,
			concept: k.concept(a.Domain.GetDomain(), positive), src: src})
	case *reasonerv1.Statement_Range:
		k.rangeOf(src, a.Range)
	case *reasonerv1.Statement_HasKey:
		k.hasKey(src, a.HasKey)
	case *reasonerv1.Statement_PartOf:
		k.partOf(src, a.PartOf)
	case *reasonerv1.Statement_ClassAssertion:
		k.types = append(k.types, typing{node: k.node(a.ClassAssertion.GetIndividual()),
			concept: k.concept(a.ClassAssertion.GetClass(), positive), src: src})
	case *reasonerv1.Statement_PropertyAssertion:
		k.rels = append(k.rels, k.assertionTriple(src, a.PropertyAssertion))
	case *reasonerv1.Statement_NegativePropertyAssertion:
		n := a.NegativePropertyAssertion
		k.negRels = append(k.negRels, k.objectTriple(src, n.GetSubject(), n.GetProperty(), n.GetIndividual(),
			n.GetLiteral()))
	case *reasonerv1.Statement_SameAs:
		k.sames = append(k.sames, nodeList{nodes: k.nodesOf(a.SameAs.GetNames()), src: src})
	case *reasonerv1.Statement_DifferentFrom:
		k.differents = append(k.differents, nodeList{nodes: k.nodesOf(a.DifferentFrom.GetNames()), src: src})
	case *reasonerv1.Statement_DisjointProperties:
		k.disjointProperties(src, a.DisjointProperties.GetNames())
	}
}

// declare registers a term so that it exists in the closure even when nothing else mentions it.
func (k *kb) declare(t *reasonerv1.Term) {
	switch t.GetKind() {
	case reasonerv1.TermKind_TERM_KIND_CLASS:
		k.concepts.id(t.GetName())
	case reasonerv1.TermKind_TERM_KIND_OBJECT_PROPERTY, reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY:
		k.roleKind[k.role(t.GetName())] = t.GetKind()
	case reasonerv1.TermKind_TERM_KIND_INDIVIDUAL:
		k.node(t.GetName())
	}
}

// role returns the number of a property.
func (k *kb) role(iri string) int32 {
	return k.roles.id(iri)
}

// node returns the number of an individual.
func (k *kb) node(iri string) int32 {
	return k.nodes.id(iri)
}

// literalNode returns the node that stands for a literal value. Literals that write the same value share one node,
// which is called by the first of them.
func (k *kb) literalNode(l *reasonerv1.Literal) int32 {
	value := ValueKey(l)
	n, ok := k.nodes.lookup(value)
	if !ok {
		n = k.nodes.id(LiteralKey(l))
		k.nodes.ids[value] = n
		k.literal[n] = true
	}
	return n
}

// ValueKey is the same for literals of the same value, such as "1" and "01" as whole numbers.
func ValueKey(l *reasonerv1.Literal) string {
	if l.GetLang() != "" {
		return fmt.Sprintf("%q@%s", l.GetLexical(), strings.ToLower(l.GetLang()))
	}
	name := strings.TrimPrefix(l.GetDatatype(), "http://www.w3.org/2001/XMLSchema#")
	name = strings.TrimPrefix(name, "xsd:")
	if name == l.GetDatatype() {
		return LiteralKey(l)
	}
	if v, ok := xsd.Value(name, l.GetLexical()); ok {
		return "value " + v
	}
	return LiteralKey(&reasonerv1.Literal{Lexical: l.GetLexical(), Datatype: "xsd:" + name})
}

// LiteralKey is the text of a literal as it is written: "lexical"^^datatype or "lexical"@lang.
func LiteralKey(l *reasonerv1.Literal) string {
	if l.GetLang() != "" {
		return fmt.Sprintf("%q@%s", l.GetLexical(), l.GetLang())
	}
	dt := l.GetDatatype()
	if dt == "" {
		dt = "xsd:string"
	}
	return fmt.Sprintf("%q^^%s", l.GetLexical(), dt)
}

// nodesOf numbers a list of individuals.
func (k *kb) nodesOf(iris []string) []int32 {
	out := make([]int32, 0, len(iris))
	for _, s := range iris {
		out = append(out, k.node(s))
	}
	return out
}

// assertionTriple turns a property assertion into a triple over nodes.
func (k *kb) assertionTriple(src int32, p *reasonerv1.PropertyAssertion) triple {
	return k.objectTriple(src, p.GetSubject(), p.GetProperty(), p.GetIndividual(), p.GetLiteral())
}

// objectTriple builds a triple whose object is an individual or, when lit is set, a literal.
func (k *kb) objectTriple(src int32, s, p, o string, lit *reasonerv1.Literal) triple {
	t := triple{s: k.node(s), r: k.role(p), src: src}
	if lit != nil {
		t.o = k.literalNode(lit)
	} else {
		t.o = k.node(o)
	}
	return t
}

// subClass adds sub ⊑ sup.
func (k *kb) subClass(src int32, sub, sup *reasonerv1.ClassExpr) {
	if sub == nil || sup == nil {
		k.warn(src, "sub_class_of needs both sides")
		return
	}
	if or := sub.GetOr(); or != nil {
		for _, item := range or.GetItems() {
			k.subClass(src, item, sup)
		}
		return
	}
	if and := sup.GetAnd(); and != nil {
		for _, item := range and.GetItems() {
			k.subClass(src, sub, item)
		}
		return
	}
	k.gcis = append(k.gcis, gci{lhs: k.conjuncts(sub), rhs: k.concept(sup, positive), src: src})
}

// conjuncts returns the concepts of a left-hand side, flattening a top-level intersection.
func (k *kb) conjuncts(e *reasonerv1.ClassExpr) []int32 {
	if and := e.GetAnd(); and != nil {
		out := make([]int32, 0, len(and.GetItems()))
		for _, item := range and.GetItems() {
			out = append(out, k.concept(item, negative))
		}
		return out
	}
	return []int32{k.concept(e, negative)}
}

// equivalent adds both inclusions between consecutive members of an equivalence.
func (k *kb) equivalent(src int32, items []*reasonerv1.ClassExpr) {
	for i := 0; i+1 < len(items); i++ {
		k.subClass(src, items[i], items[i+1])
		k.subClass(src, items[i+1], items[i])
	}
}

// disjoint adds A ⊓ B ⊑ ⊥ for every pair of members.
func (k *kb) disjoint(src int32, items []*reasonerv1.ClassExpr) {
	cs := make([]int32, len(items))
	for i, item := range items {
		cs[i] = k.concept(item, negative)
	}
	for i := range cs {
		for j := i + 1; j < len(cs); j++ {
			k.gcis = append(k.gcis, gci{lhs: []int32{cs[i], cs[j]}, rhs: bottomConcept, src: src})
		}
	}
}

// subProperty adds a role inclusion, or a role chain split into binary links.
func (k *kb) subProperty(src int32, s *reasonerv1.SubPropertyOf) {
	chain := s.GetChain()
	sup := k.role(s.GetSup())
	switch len(chain) {
	case 0:
		k.warn(src, "sub_property_of needs a chain")
	case 1:
		k.inclusions = append(k.inclusions, roleInclusion{sub: k.role(chain[0]), sup: sup, src: src})
	default:
		left := k.role(chain[0])
		for i := 1; i < len(chain)-1; i++ {
			mid := k.roles.id(freshPrefix + "r" + strconv.Itoa(k.roles.size()))
			k.chains = append(k.chains, roleChain{first: left, second: k.role(chain[i]), sup: mid, src: src})
			left = mid
		}
		k.chains = append(k.chains, roleChain{first: left, second: k.role(chain[len(chain)-1]), sup: sup, src: src})
	}
}

// characteristic records a property characteristic, transitivity and symmetry become chain and inverse axioms.
func (k *kb) characteristic(src int32, c *reasonerv1.PropertyCharacteristic) {
	r := k.role(c.GetProperty())
	switch c.GetCharacteristic() {
	case reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:
		k.chains = append(k.chains, roleChain{first: r, second: r, sup: r, src: src})
	case reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:
		k.inverses = append(k.inverses, rolePair{a: r, b: r, src: src})
	default:
		k.charOf[c.GetCharacteristic()] = append(k.charOf[c.GetCharacteristic()], rolePair{a: r, b: r, src: src})
	}
}

// rangeOf records the class range of a property.
func (k *kb) rangeOf(src int32, r *reasonerv1.PropertyRange) {
	if r.GetRange() == nil {
		return
	}
	k.ranges = append(k.ranges, existential{role: k.role(r.GetProperty()),
		concept: k.concept(r.GetRange(), positive), src: src})
}

// hasKey records a key: individuals of the class with equal values for every key property are the same.
func (k *kb) hasKey(src int32, h *reasonerv1.HasKey) {
	if len(h.GetProperties()) == 0 {
		k.warn(src, "a key needs a property")
		return
	}
	roles := make([]int32, 0, len(h.GetProperties()))
	for _, p := range h.GetProperties() {
		roles = append(roles, k.role(p))
	}
	k.keys = append(k.keys, key{class: k.concepts.id(h.GetClass()), roles: roles, src: src})
}

// disjointProperties records every pair of properties that may not link the same two nodes.
func (k *kb) disjointProperties(src int32, ps []string) {
	for i := range ps {
		for j := i + 1; j < len(ps); j++ {
			k.disjointR = append(k.disjointR, rolePair{a: k.role(ps[i]), b: k.role(ps[j]), src: src})
		}
	}
}

// partOf adds part ⊑ ∃relation.whole, and relation ⊑ part_of when it names another property.
func (k *kb) partOf(src int32, p *reasonerv1.PartOf) {
	k.gcis = append(k.gcis, gci{lhs: []int32{k.concepts.id(p.GetPart())},
		rhs: k.concept(SomeExpr(RelationOf(p), Named(p.GetWhole())), positive), src: src})
	if r := RelationOf(p); r != PartOf {
		k.inclusions = append(k.inclusions, roleInclusion{sub: k.role(r), sup: k.role(PartOf), src: src})
	}
}

// warn notes a statement, or a part of one, that the reasoner cannot use.
func (k *kb) warn(src int32, msg string) {
	k.warnings = append(k.warnings, Unsupported{Index: int(src), Msg: msg})
}
