// The plan of an import: which terms the registry already has, which it gets, and what is left to say in statements.

package reasoner

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/protobuf/proto"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/owl"
)

const dataTerm = reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY

// plan is an import being worked out. name maps the IRIs of each kind to final names. had are the names that were
// there before, by label, without the registry's relations, whose labels need not differ. taken are all labels in use,
// held the ids the registry has or gets, and owned those of them that a term of the document has by its IRI.
type plan struct {
	v          *view
	doc        *owl.Document
	names      *names
	sts        []*reasonerv1.Statement
	ops        []*registryv1.Op
	added      *registryv1.Ontology
	terms      []*reasonerv1.ImportedTerm
	skipped    []*reasonerv1.SkippedAxiom
	name       map[reasonerv1.TermKind]map[string]string
	had        map[string]string
	taken      map[string]bool
	held       map[string]bool
	owned      map[string]bool
	claimed    map[string]bool
	parent     map[string]string
	functional map[string]bool
}

// newPlan starts a plan with the document's statements.
func newPlan(v *view, doc *owl.Document) *plan {
	p := &plan{v: v, doc: doc, names: newNames(v.onto), added: &registryv1.Ontology{},
		name: map[reasonerv1.TermKind]map[string]string{}, had: map[string]string{}, taken: map[string]bool{},
		held: map[string]bool{}, owned: map[string]bool{}, claimed: map[string]bool{}, parent: map[string]string{},
		functional: map[string]bool{}, sts: slices.Clone(doc.Statements)}
	p.names.lookup = v.names.lookup
	for _, q := range v.onto.GetProperties() {
		p.held[q.GetId()] = true
	}
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		p.name[k] = map[string]string{}
		for _, id := range slices.Sorted(maps.Keys(v.names.labels[k])) {
			l := v.names.labels[k][id]
			p.names.add(k, id, l)
			key := labelKey(k, cmp.Or(l, id))
			p.taken[key] = true
			if k != relationTerm || !p.held[id] {
				p.had[key] = id
			}
		}
	}
	for _, c := range v.onto.GetClasses() {
		p.had[labelKey(classTerm, c.GetLabel())], p.held[c.GetId()] = c.GetId(), true
	}
	for _, t := range doc.Terms {
		for _, prefix := range []string{"cls", "prp"} {
			if id := p.newID(t, prefix); p.held[id] {
				p.owned[id] = true
			}
		}
	}
	for _, s := range doc.Skipped {
		p.skip(s.Text, s.Reason)
	}
	return p
}

// labelKey is what makes two labels of a kind the same: the registry's rule for classes and relations, the spelling
// for individuals.
func labelKey(k reasonerv1.TermKind, label string) string {
	key := spoken(label)
	if n := textutil.NormLabel(label); n != "" && k != nodeTerm {
		key = n
	}
	return k.String() + " " + key
}

// kindKey is the kind names are kept under: data properties are relations too.
func kindKey(k reasonerv1.TermKind) reasonerv1.TermKind {
	if k == dataTerm {
		return relationTerm
	}
	return k
}

// make works the plan out.
func (p *plan) make() {
	var classes, relations []*owl.Term
	for _, t := range p.doc.Terms {
		switch kindKey(t.Kind) {
		case classTerm:
			if id := p.class(t); id != "" {
				p.matched(t, id)
			} else {
				classes = append(classes, t)
				p.settle(t, p.newID(t, "cls"), p.free(t), reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED)
			}
		case relationTerm:
			relations = append(relations, t)
		default:
			p.individual(t)
		}
	}
	p.addClasses(classes)
	p.addRelations(relations)
	p.rename()
}

// newID is the id a term gets in the registry. It depends on the IRI only, so the same term keeps it when its document
// is imported again. One of our own IRIs keeps its id, unless that is a new one that the registry would refuse.
func (p *plan) newID(t *owl.Term, prefix string) string {
	if name, ok := strings.CutPrefix(t.IRI, rdf.ONT); ok && name != "" {
		id := p.names.element(name, classTerm, relationTerm)
		if !strings.ContainsFunc(id, rdf.NotInID) || p.names.known(classTerm, id) || p.names.known(relationTerm, id) {
			return id
		}
	}
	sum := sha256.Sum256([]byte(t.IRI))
	return prefix + "_" + hex.EncodeToString(sum[:8])
}

// class finds the class a document means by its id or its label. Two classes of a document are never one here.
func (p *plan) class(t *owl.Term) string {
	if id := p.newID(t, "cls"); p.names.known(classTerm, id) {
		return id
	}
	return p.byLabel(t)
}

// byLabel finds a name that was there before by the labels an import may have given the term, in the order in which
// it tries them. A name that another term of the document has is passed over.
func (p *plan) byLabel(t *owl.Term) string {
	for _, l := range labelsFor(t) {
		id := p.had[labelKey(kindKey(t.Kind), l)]
		if id != "" && !p.claimed[id] && !p.owned[id] {
			return id
		}
	}
	return ""
}

// labelsFor lists the labels to try for a term. The last one is of its IRI alone, so that a document gives the same
// names each time.
func labelsFor(t *owl.Term) []string {
	label, sum := titled(t), sha256.Sum256([]byte(t.IRI))
	return []string{label, fmt.Sprintf("%s (%s)", label, owl.Local(t.IRI)),
		fmt.Sprintf("%s (%s %s)", label, owl.Local(t.IRI), hex.EncodeToString(sum[:4]))}
}

// titled is what a term is called: its label, or the last part of its IRI in words, in lower case for a relation.
func titled(t *owl.Term) string {
	if l := strings.TrimSpace(t.Label); l != "" {
		return strings.Join(strings.Fields(l), " ")
	}
	var b strings.Builder
	last := rune(0)
	for _, c := range owl.Local(t.IRI) {
		if c == '_' || c == '-' {
			c = ' '
		}
		upper := unicode.IsUpper(c)
		if upper && unicode.IsLower(last) {
			b.WriteRune(' ')
			if kindKey(t.Kind) == relationTerm {
				c = unicode.ToLower(c)
			}
		}
		b.WriteRune(c)
		last = c
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// free makes a label nothing else of the kind has.
func (p *plan) free(t *owl.Term) string {
	labels := labelsFor(t)
	for _, l := range labels {
		if l != "" && !p.taken[labelKey(kindKey(t.Kind), l)] {
			return l
		}
	}
	return labels[len(labels)-1]
}

// matched fixes the name of a term that is already there.
func (p *plan) matched(t *owl.Term, id string) {
	p.settle(t, id, cmp.Or(p.names.labels[kindKey(t.Kind)][id], id), reasonerv1.ImportOutcome_IMPORT_OUTCOME_MATCHED)
}

// settle fixes the name of a term and reports it.
func (p *plan) settle(t *owl.Term, name, label string, what reasonerv1.ImportOutcome) {
	k := kindKey(t.Kind)
	p.names.add(k, name, label)
	p.taken[labelKey(k, label)] = true
	p.claimed[name] = true
	if what == reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED {
		p.held[name] = true
	}
	p.name[k][t.IRI] = name
	p.terms = append(p.terms, &reasonerv1.ImportedTerm{Iri: t.IRI, Name: name, Label: label, Kind: t.Kind,
		Outcome: what})
}

// termOnly gives a term that the registry does not hold a name of its own.
func (p *plan) termOnly(t *owl.Term) {
	label := p.free(t)
	p.settle(t, label, label, reasonerv1.ImportOutcome_IMPORT_OUTCOME_TERM_ONLY)
}

// individual finds an individual among the entities of the graph, by id or name, or gives it a name.
func (p *plan) individual(t *owl.Term) {
	id := strings.TrimPrefix(t.IRI, rdf.RES)
	if !p.names.known(nodeTerm, id) || p.claimed[id] {
		id = p.byLabel(t)
	}
	if id != "" {
		p.matched(t, id)
		return
	}
	p.termOnly(t)
}

// addClasses gives the registry the new classes, parents first. The first parent that makes no circle is the class's
// parent there.
func (p *plan) addClasses(classes []*owl.Term) {
	isNew := map[string]bool{}
	for _, t := range classes {
		isNew[t.IRI] = true
	}
	for _, st := range p.sts {
		sub, sup := st.GetSubClassOf().GetSub().GetNamed(), st.GetSubClassOf().GetSup().GetNamed()
		if isNew[sub] && p.parent[sub] == "" && p.held[p.name[classTerm][sup]] && !p.under(sup, sub) {
			p.parent[sub] = sup
		}
	}
	done := map[string]bool{}
	byIRI := map[string]*owl.Term{}
	for _, t := range classes {
		byIRI[t.IRI] = t
	}
	var add func(t *owl.Term)
	add = func(t *owl.Term) {
		if t == nil || done[t.IRI] {
			return
		}
		done[t.IRI] = true
		add(byIRI[p.parent[t.IRI]])
		p.addClass(t)
	}
	for _, t := range classes {
		add(t)
	}
	p.separate(isNew)
}

// under tells whether a class is another one or has it above it in the plan.
func (p *plan) under(iri, above string) bool {
	for ; iri != ""; iri = p.parent[iri] {
		if iri == above {
			return true
		}
	}
	return false
}

// addClass adds one class to the plan's ops and to the ontology as it will be.
func (p *plan) addClass(t *owl.Term) {
	id := p.name[classTerm][t.IRI]
	c := &registryv1.AddClass{Id: id, Label: p.names.labels[classTerm][id], Definition: t.Definition,
		Aliases: t.Aliases, Parent: p.name[classTerm][p.parent[t.IRI]]}
	p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_AddClass{AddClass: c}})
	p.added.Classes = append(p.added.Classes, &registryv1.ClassDef{Id: id, Label: c.GetLabel(), Parent: c.GetParent()})
}

// separate tells the registry which pairs of new classes have nothing in common, except a class and one above it.
func (p *plan) separate(isNew map[string]bool) {
	defs := map[string]*registryv1.ClassDef{}
	for _, c := range p.added.GetClasses() {
		defs[c.GetId()] = c
	}
	for _, st := range p.sts {
		items := st.GetDisjointClasses().GetItems()
		if len(items) != 2 {
			continue
		}
		a, b := items[0].GetNamed(), items[1].GetNamed()
		if !isNew[a] || !isNew[b] || p.under(a, b) || p.under(b, a) {
			continue
		}
		x, y := p.name[classTerm][a], p.name[classTerm][b]
		p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_SetDisjoint{
			SetDisjoint: &registryv1.SetDisjoint{A: x, B: y, Value: true}}})
		defs[x].DisjointWith = append(defs[x].DisjointWith, y)
		defs[y].DisjointWith = append(defs[y].DisjointWith, x)
	}
}

// rename puts the final names into the statements. A name that is of no term of the document is built in.
func (p *plan) rename() {
	for i, st := range p.sts {
		p.sts[i] = proto.CloneOf(st)
		_ = visit(p.sts[i], func(k reasonerv1.TermKind, name *string) error {
			if n, ok := p.name[kindKey(k)][*name]; ok {
				*name = n
			}
			return nil
		})
	}
	mentioned := map[string]bool{}
	for _, st := range p.sts {
		_ = visit(st, func(k reasonerv1.TermKind, name *string) error {
			mentioned[fmt.Sprint(kindKey(k), *name)] = true
			return nil
		})
	}
	for _, t := range p.terms {
		if t.GetOutcome() == reasonerv1.ImportOutcome_IMPORT_OUTCOME_TERM_ONLY &&
			!mentioned[fmt.Sprint(kindKey(t.GetKind()), t.GetName())] {
			p.sts = append(p.sts, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Declare{
				Declare: &reasonerv1.Term{Name: t.GetName(), Kind: t.GetKind()}}})
		}
	}
}

// named is the id of an expression that is just a class the registry has, empty for any other.
func (p *plan) named(e *reasonerv1.ClassExpr) string {
	if id := p.name[classTerm][e.GetNamed()]; p.held[id] {
		return id
	}
	return ""
}
