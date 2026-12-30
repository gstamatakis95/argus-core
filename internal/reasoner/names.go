// Names: callers write ids, labels or aliases. The engine works on one spelling of each. A name that is neither in the
// ontology nor in the knowledge graph is a term of its own, spelled as it was first written.

package reasoner

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

const (
	classTerm    = reasonerv1.TermKind_TERM_KIND_CLASS
	relationTerm = reasonerv1.TermKind_TERM_KIND_OBJECT_PROPERTY
	nodeTerm     = reasonerv1.TermKind_TERM_KIND_INDIVIDUAL
	anyTerm      = reasonerv1.TermKind_TERM_KIND_UNSPECIFIED
)

// errName marks a name that is missing or means several things.
var errName = errors.New("name")

// names knows every term of one view: its kind, its label and what else it is called. lookup may name an individual
// that has no label yet, and is asked once for each.
type names struct {
	lookup func(id string) string
	labels map[reasonerv1.TermKind]map[string]string
	called map[reasonerv1.TermKind]map[string][]string
}

// newNames starts with the ontology's elements and the built-in relations.
func newNames(o *registryv1.Ontology) *names {
	n := &names{labels: map[reasonerv1.TermKind]map[string]string{},
		called: map[reasonerv1.TermKind]map[string][]string{}}
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		n.labels[k], n.called[k] = map[string]string{}, map[string][]string{}
	}
	n.add(relationTerm, engine.PartOf, "part of")
	n.add(relationTerm, engine.HasPart, "has part")
	for _, c := range o.GetClasses() {
		n.add(classTerm, c.GetId(), c.GetLabel(), c.GetAliases()...)
	}
	for _, p := range o.GetProperties() {
		n.add(relationTerm, p.GetId(), p.GetLabel(), p.GetAliases()...)
	}
	return n
}

// spoken is a name without the differences that do not matter: case, underscores and extra spaces.
func spoken(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(s), "_", " ")), " ")
}

// add makes a term known. A term that was known without a label gets one.
func (n *names) add(k reasonerv1.TermKind, id, label string, aliases ...string) {
	if old, ok := n.labels[k][id]; ok && (old != "" || label == "") {
		return
	}
	n.labels[k][id] = label
	for _, a := range append([]string{id, label}, aliases...) {
		if key := spoken(a); key != "" && !slices.Contains(n.called[k][key], id) {
			n.called[k][key] = append(n.called[k][key], id)
		}
	}
}

// known tells whether an id is a term of the kind.
func (n *names) known(k reasonerv1.TermKind, id string) bool {
	_, ok := n.labels[k][id]
	return ok
}

// find looks a name up among the terms of a kind, empty when there is none. The built-in relations win over an
// element with the same label.
func (n *names) find(k reasonerv1.TermKind, name string) (string, error) {
	if n.known(k, name) {
		return name, nil
	}
	ids := n.called[k][spoken(name)]
	if len(ids) > 1 && ids[0] != engine.PartOf && ids[0] != engine.HasPart {
		return "", fmt.Errorf("%w: %q means %s, use the id", errName, name, strings.Join(ids, " or "))
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// element is the id of the element with a name in our namespace. The exports encode ids there. An id that was read from
// a document as it stands may have a percent sign of its own.
func (n *names) element(name string, kinds ...reasonerv1.TermKind) string {
	id := rdf.ElementID(name)
	for _, x := range []string{id, name} {
		if slices.ContainsFunc(kinds, func(k reasonerv1.TermKind) bool { return n.known(k, x) }) {
			return x
		}
	}
	return id
}

// kindOf says whether a name that may be either is a class or an individual, anyTerm when it is neither yet.
func (n *names) kindOf(name string) (reasonerv1.TermKind, string, error) {
	for _, k := range []reasonerv1.TermKind{classTerm, nodeTerm} {
		id, err := n.find(k, name)
		if err != nil || id != "" {
			return k, id, err
		}
	}
	return anyTerm, name, nil
}

// label is what a reader knows a term by.
func (n *names) label(k engine.WordKind, id string) string {
	if l, known := n.labels[nodeTerm][id]; known && l == "" && k == engine.Individual && n.lookup != nil {
		n.labels[nodeTerm][id] = cmp.Or(n.lookup(id), id)
	}
	kinds := map[engine.WordKind]reasonerv1.TermKind{engine.Class: classTerm, engine.Property: relationTerm,
		engine.Individual: nodeTerm}
	if l := n.labels[kinds[k]][id]; l != "" {
		return l
	}
	return id
}

// say writes a sentence with labels. A relation called "part of" is said "is part of".
func (n *names) say(ws []engine.Word) string {
	var b strings.Builder
	for i, w := range ws {
		text := w.Text
		if i+1 < len(ws) && strings.HasSuffix(text, " a ") && vowel(n.label(ws[i+1].Kind, ws[i+1].Text)) {
			text = strings.TrimSuffix(text, "a ") + "an "
		}
		if w.Kind != engine.Plain {
			text = n.label(w.Kind, w.Text)
		}
		if w.Kind == engine.Property {
			text = verb(text)
		}
		b.WriteString(text)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// vowel tells whether a word starts with a vowel, so that "a" before it becomes "an".
func vowel(word string) bool {
	return word != "" && strings.ContainsRune("aeiouAEIOU", rune(word[0]))
}

// verb turns a relation's label into a verb when it is a noun or an adjective with a preposition.
func verb(label string) string {
	text := spoken(label)
	first, _, _ := strings.Cut(text, " ")
	if slices.Contains([]string{"is", "are", "was", "has", "have"}, first) {
		return text
	}
	for _, end := range []string{" of", " by", " in", " to", " at", " on", " from", " with", " for"} {
		if strings.HasSuffix(text, end) && !strings.HasSuffix(first, "s") {
			return "is " + text
		}
	}
	return text
}

// visit calls f for every name in a statement, with the kind of term it stands for (anyTerm for the two ends of a
// PartOf).
func visit(st *reasonerv1.Statement, f func(k reasonerv1.TermKind, name *string) error) error {
	v := &visitor{f: f}
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_Declare:
		k := a.Declare.GetKind()
		if k == reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY {
			k = relationTerm
		}
		v.name(k, &a.Declare.Name)
	case *reasonerv1.Statement_SubClassOf:
		v.exprs(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_EquivalentClasses:
		v.classList(a.EquivalentClasses, 2)
	case *reasonerv1.Statement_DisjointClasses:
		v.classList(a.DisjointClasses, 2)
	case *reasonerv1.Statement_PartOf:
		v.name(anyTerm, &a.PartOf.Part)
		v.name(anyTerm, &a.PartOf.Whole)
		if a.PartOf.GetRelation() == "" {
			a.PartOf.Relation = engine.PartOf
		}
		v.name(relationTerm, &a.PartOf.Relation)
	case nil:
		return errors.New("the statement is empty")
	default:
		v.relations(st)
		v.individuals(st)
	}
	return v.err
}

// visitor visits names until one is refused.
type visitor struct {
	f   func(k reasonerv1.TermKind, name *string) error
	err error
}

// name visits one name. It writes only what changes, since known statements are shared by the readers of a model.
func (v *visitor) name(k reasonerv1.TermKind, name *string) {
	if bare := strings.TrimSpace(*name); bare != *name {
		*name = bare
	}
	switch {
	case v.err != nil:
	case *name == "":
		v.err = fmt.Errorf("%w: one is missing", errName)
	case strings.HasPrefix(*name, "_:") || strings.HasPrefix(*name, "{"):
		v.err = fmt.Errorf("%w: %q starts with a reserved character", errName, *name)
	default:
		v.err = v.f(k, name)
	}
}

// list visits a list of names of at least two.
func (v *visitor) list(k reasonerv1.TermKind, l *reasonerv1.Names) {
	if len(l.GetNames()) < 2 {
		v.fail("two names are needed")
	}
	for i := range l.GetNames() {
		v.name(k, &l.Names[i])
	}
}

// fail keeps the first error.
func (v *visitor) fail(msg string) {
	if v.err == nil {
		v.err = errors.New(msg)
	}
}

// classList visits a list of classes of at least n.
func (v *visitor) classList(l *reasonerv1.ClassList, n int) {
	if len(l.GetItems()) < n {
		v.fail("more classes are needed")
	}
	v.exprs(l.GetItems()...)
}

// relations visits the names of the statements about relations.
func (v *visitor) relations(st *reasonerv1.Statement) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		if len(a.SubPropertyOf.GetChain()) == 0 {
			v.fail("sub_property_of needs a chain")
		}
		for i := range a.SubPropertyOf.GetChain() {
			v.name(relationTerm, &a.SubPropertyOf.Chain[i])
		}
		v.name(relationTerm, &a.SubPropertyOf.Sup)
	case *reasonerv1.Statement_InverseOf:
		v.name(relationTerm, &a.InverseOf.Property)
		v.name(relationTerm, &a.InverseOf.Inverse)
	case *reasonerv1.Statement_Characteristic:
		if a.Characteristic.GetCharacteristic() == 0 {
			v.fail("a characteristic is needed")
		}
		v.name(relationTerm, &a.Characteristic.Property)
	case *reasonerv1.Statement_Domain:
		v.name(relationTerm, &a.Domain.Property)
		v.exprs(a.Domain.GetDomain())
	case *reasonerv1.Statement_Range:
		v.name(relationTerm, &a.Range.Property)
		v.exprs(a.Range.GetRange())
	case *reasonerv1.Statement_HasKey:
		v.name(classTerm, &a.HasKey.Class)
		for i := range a.HasKey.GetProperties() {
			v.name(relationTerm, &a.HasKey.Properties[i])
		}
	case *reasonerv1.Statement_DisjointProperties:
		v.list(relationTerm, a.DisjointProperties)
	}
}

// individuals visits the names of the statements about individuals.
func (v *visitor) individuals(st *reasonerv1.Statement) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_ClassAssertion:
		v.name(nodeTerm, &a.ClassAssertion.Individual)
		v.exprs(a.ClassAssertion.GetClass())
	case *reasonerv1.Statement_PropertyAssertion:
		v.link(a.PropertyAssertion)
	case *reasonerv1.Statement_NegativePropertyAssertion:
		v.link(a.NegativePropertyAssertion)
	case *reasonerv1.Statement_SameAs:
		v.list(nodeTerm, a.SameAs)
	case *reasonerv1.Statement_DifferentFrom:
		v.list(nodeTerm, a.DifferentFrom)
	}
}

// link visits the names of a link.
func (v *visitor) link(p *reasonerv1.PropertyAssertion) {
	v.name(nodeTerm, &p.Subject)
	v.name(relationTerm, &p.Property)
	switch o := p.GetObject().(type) {
	case *reasonerv1.PropertyAssertion_Individual:
		v.name(nodeTerm, &o.Individual)
	case nil:
		v.fail("a link needs an object")
	}
}

// exprs visits the names of class expressions, all of which must be there.
func (v *visitor) exprs(es ...*reasonerv1.ClassExpr) {
	for _, e := range es {
		v.expr(e)
	}
}

// expr visits the names of a class expression.
func (v *visitor) expr(e *reasonerv1.ClassExpr) {
	switch x := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		v.name(classTerm, &x.Named)
	case *reasonerv1.ClassExpr_Some:
		v.restriction(&x.Some.Property, x.Some.GetFiller())
	case *reasonerv1.ClassExpr_All:
		v.restriction(&x.All.Property, x.All.GetFiller())
	case *reasonerv1.ClassExpr_MaxCard:
		v.restriction(&x.MaxCard.Property, x.MaxCard.GetFiller())
	case *reasonerv1.ClassExpr_And:
		v.classList(x.And, 1)
	case *reasonerv1.ClassExpr_Or:
		v.classList(x.Or, 1)
	case *reasonerv1.ClassExpr_HasValue:
		v.name(relationTerm, &x.HasValue.Property)
		v.name(nodeTerm, &x.HasValue.Individual)
	case *reasonerv1.ClassExpr_Not:
		v.expr(x.Not)
	default:
		v.fail("a class is missing")
	}
}

// restriction visits a property and the class it leads to, which may be left out.
func (v *visitor) restriction(property *string, filler *reasonerv1.ClassExpr) {
	v.name(relationTerm, property)
	if filler != nil {
		v.expr(filler)
	}
}
