// Engine is the reasoner: OWL 2 EL classification of the class hierarchy (with existential
// restrictions, role hierarchies and role chains, so part-whole questions between classes have answers) and
// OWL 2 RL forward chaining over individuals. Every derived atom keeps the rule and premises that produced it,
// so any answer can be turned into a proof whose leaves are asserted statements.
//
// This file holds the symbol tables and the normalised axioms the rules run on.

package reasoner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

const (
	topConcept    int32 = 0
	bottomConcept int32 = 1
	topIRI              = "owl:Thing"
	bottomIRI           = "owl:Nothing"
	freshPrefix         = "_:x"
)

type symbols struct {
	names []string
	ids   map[string]int32
}

// newSymbols is an empty table.
func newSymbols() *symbols {
	return &symbols{ids: map[string]int32{}}
}

// id returns the number of a name, adding it when it is new.
func (s *symbols) id(name string) int32 {
	if v, ok := s.ids[name]; ok {
		return v
	}
	v := int32(len(s.names))
	s.names = append(s.names, name)
	s.ids[name] = v
	return v
}

// lookup returns the number of a name without adding it.
func (s *symbols) lookup(name string) (int32, bool) {
	v, ok := s.ids[name]
	return v, ok
}

// name returns the name of a number.
func (s *symbols) name(v int32) string {
	return s.names[v]
}

// size is how many names the table holds.
func (s *symbols) size() int {
	return len(s.names)
}

type gci struct {
	lhs []int32
	rhs int32
	src int32
}

type existential struct {
	concept int32
	role    int32
	filler  int32
	src     int32
}

type roleInclusion struct {
	sub int32
	sup int32
	src int32
}

type roleChain struct {
	first  int32
	second int32
	sup    int32
	src    int32
}

type rolePair struct {
	a   int32
	b   int32
	src int32
}

type hasValue struct {
	concept int32
	role    int32
	node    int32
	src     int32
}

type maxCard struct {
	concept int32
	role    int32
	filler  int32
	src     int32
}

type key struct {
	class int32
	roles []int32
	src   int32
}

type triple struct {
	s   int32
	r   int32
	o   int32
	src int32
}

type typing struct {
	node    int32
	concept int32
	src     int32
}

type nodeList struct {
	nodes []int32
	src   int32
}

type kb struct {
	concepts    *symbols
	roles       *symbols
	nodes       *symbols
	literal     map[int32]bool
	freshExpr   map[int32]*reasonerv1.ClassExpr
	nominal     map[int32]int32
	nominalOfN  map[int32]int32
	statements  []*reasonerv1.Statement
	warnings    []Unsupported
	gcis        []gci
	someRHS     []existential
	someLHS     []existential
	allRHS      []existential
	inclusions  []roleInclusion
	chains      []roleChain
	inverses    []rolePair
	ranges      []existential
	charOf      map[reasonerv1.Characteristic][]rolePair
	disjointR   []rolePair
	hasValueRHS []hasValue
	maxCards    []maxCard
	keys        []key
	types       []typing
	rels        []triple
	negRels     []triple
	sames       []nodeList
	differents  []nodeList
	roleKind    map[int32]reasonerv1.TermKind
	cur         int32
	overflow    bool
	rangeOrigin []rangeOrigin
}

type rangeOrigin struct {
	node   int32
	filler int32
	role   int32
}

// newKB is a knowledge base of the two classes every one has: everything and nothing.
func newKB() *kb {
	k := &kb{
		concepts:   newSymbols(),
		roles:      newSymbols(),
		nodes:      newSymbols(),
		literal:    map[int32]bool{},
		freshExpr:  map[int32]*reasonerv1.ClassExpr{},
		nominal:    map[int32]int32{},
		nominalOfN: map[int32]int32{},
		charOf:     map[reasonerv1.Characteristic][]rolePair{},
		roleKind:   map[int32]reasonerv1.TermKind{},
	}
	k.concepts.id(topIRI)
	k.concepts.id(bottomIRI)
	return k
}

// isFresh tells whether a concept was made by normalisation rather than named by a statement.
func (k *kb) isFresh(c int32) bool {
	_, ok := k.freshExpr[c]
	return ok
}

// freshConcept makes a new internal concept that stands for a class expression.
func (k *kb) freshConcept(e *reasonerv1.ClassExpr) int32 {
	c := k.concepts.id(freshPrefix + strconv.Itoa(k.concepts.size()))
	k.freshExpr[c] = e
	return c
}

// nominalOf returns the concept {a} for an individual, making it on first use.
func (k *kb) nominalOf(node int32) int32 {
	if c, ok := k.nominalOfN[node]; ok {
		return c
	}
	c := k.concepts.id("{" + k.nodes.name(node) + "}")
	k.nominal[c] = node
	k.nominalOfN[node] = c
	k.types = append(k.types, typing{node: node, concept: c, src: noStatement})
	return c
}

// Asking: a base of statements and the questions over it. Base keeps the model of its statements. A question that
// needs assumptions gets a model of its own.

// Base is a list of statements and what follows from them.
type Base struct {
	Statements []*reasonerv1.Statement
	Model      *Model
}

// NewBase builds the model of the statements.
func NewBase(stmts []*reasonerv1.Statement) (*Base, error) {
	m, err := BuildModel(stmts)
	if err != nil {
		return nil, err
	}
	return &Base{Statements: stmts, Model: m}, nil
}

// Verdict is the answer to a question: whether the statement follows, or whether it cannot hold, with the proof.
type Verdict struct {
	Truth reasonerv1.Truth
	Proof *Proof
}

// found is a goal that holds: the model it holds in and what to prove there.
type found struct {
	m     *Model
	g     goal
	hit   *hit
	clash *engineClash
	base  int
}

// Ask says whether a statement follows, cannot hold, or neither. The proof rests on no statement it can do without.
func (b *Base) Ask(st *reasonerv1.Statement) (Verdict, error) {
	return b.ask(st, true)
}

// ask answers a question. With shrink, it answers again from fewer and fewer statements while the answer stays.
func (b *Base) ask(st *reasonerv1.Statement, shrink bool) (Verdict, error) {
	proofs, ok, err := b.follows(st)
	if err != nil {
		return Verdict{}, err
	}
	v := Verdict{Truth: reasonerv1.Truth_TRUTH_YES}
	if ok {
		v.Proof = joined(proofs)
	} else {
		if v.Proof, ok, err = b.refuted(st); err != nil {
			return Verdict{}, err
		}
		v.Truth = reasonerv1.Truth_TRUTH_NO
	}
	if !ok {
		return Verdict{Truth: reasonerv1.Truth_TRUTH_UNKNOWN}, nil
	}
	if shrink {
		v.Proof = b.shrink(st, v)
	}
	return v, nil
}

// shrink drops the statements a verdict can do without, one at a time, and returns the last proof with the same
// answer.
func (b *Base) shrink(st *reasonerv1.Statement, v Verdict) *Proof {
	best, set := v.Proof, v.Proof.Leaves()
	for i := 0; i < len(set); {
		keep := append(append([]int{}, set[:i]...), set[i+1:]...)
		p := b.again(st, v.Truth, keep)
		if p == nil {
			i++
			continue
		}
		best, set = p, p.Leaves()
		i = 0
	}
	return best
}

// again asks from some of the statements, nil when the answer is another one.
func (b *Base) again(st *reasonerv1.Statement, want reasonerv1.Truth, keep []int) *Proof {
	part, err := NewBase(pick(b.Statements, keep))
	if err != nil {
		return nil
	}
	v, err := part.ask(st, false)
	if err != nil || v.Truth != want {
		return nil
	}
	return v.Proof.moved(keep, map[*Proof]*Proof{})
}

// pick lists the statements at some positions.
func pick(sts []*reasonerv1.Statement, at []int) []*reasonerv1.Statement {
	out := make([]*reasonerv1.Statement, len(at))
	for i, j := range at {
		out[i] = sts[j]
	}
	return out
}

// follows proves every goal of a statement, false when one of them does not hold.
func (b *Base) follows(st *reasonerv1.Statement) ([]*Proof, bool, error) {
	goals, err := goalsOf(st)
	if err != nil {
		return nil, false, err
	}
	var out []*Proof
	for _, g := range goals {
		f, err := b.holds(g)
		if err != nil || f == nil {
			return nil, false, err
		}
		out = append(out, f.prove())
	}
	return out, len(out) > 0, nil
}

// refuted proves that a statement cannot hold. A side the rules cannot read as an assumption refutes nothing.
func (b *Base) refuted(st *reasonerv1.Statement) (*Proof, bool, error) {
	for _, g := range refutations(st) {
		f, err := b.holds(g)
		if _, ok := errors.AsType[Unsupported](err); ok {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if f != nil {
			return f.prove(), true, nil
		}
	}
	return nil, false, nil
}

// holds derives a goal, or returns nil. A goal also holds when its assumptions alone contradict the statements: then
// nothing can be a counterexample.
func (b *Base) holds(g goal) (*found, error) {
	m := b.Model
	if len(g.assume) > 0 {
		all := append(append(make([]*reasonerv1.Statement, 0, len(b.Statements)+len(g.assume)), b.Statements...),
			g.assume...)
		var err error
		if m, err = BuildModel(all); err != nil {
			return nil, err
		}
	}
	f := &found{m: m, g: g, base: len(b.Statements)}
	if !g.clash {
		if f.hit = g.find(m); f.hit != nil {
			return f, nil
		}
	}
	if len(g.assume) > 0 && b.Model.Consistent() && !m.Consistent() {
		f.clash = &m.rl.clashes[0]
		return f, nil
	}
	return nil, nil
}

// prove writes the proof of a goal that holds.
func (f *found) prove() *Proof {
	p := &prover{m: f.m, names: f.g.names, base: f.base, memo: map[atom]*Proof{}}
	if f.clash != nil {
		return p.contradiction(*f.clash)
	}
	return p.proveHit(f.hit)
}

// joined makes one proof of several.
func joined(ps []*Proof) *Proof {
	if len(ps) == 1 {
		return ps[0]
	}
	return &Proof{Rule: "all", Conclusion: []Word{{Text: "all of these hold"}}, Premises: ps}
}

const maxBuilds = 400

// search is one run of a search that builds many models, up to a limit.
type search struct {
	ctx    context.Context
	builds int
}

// spend counts one model, false when the limit is reached or the caller is gone.
func (s *search) spend() bool {
	s.builds++
	return s.builds <= maxBuilds && s.ctx.Err() == nil
}

// Explain finds up to limit minimal sets of statements that the statement follows from, as positions in
// b.Statements. It walks a hitting-set tree: each set found is taken apart by leaving out one of its statements at a
// time and looking again. complete is false when a limit stopped it.
func (b *Base) Explain(ctx context.Context, st *reasonerv1.Statement, limit int) (sets [][]int, complete bool,
	err error) {
	s := &search{ctx: ctx}
	seen, queue := map[string]bool{}, [][]int{nil}
	tried := map[string]bool{"": true}
	for len(queue) > 0 {
		without := queue[0]
		queue = queue[1:]
		set, ok, err := b.minimal(s, st, without)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		if k := keyOf(set); !seen[k] {
			if len(sets) == limit {
				return sets, false, nil
			}
			seen[k] = true
			sets = append(sets, set)
		}
		for _, i := range set {
			next := with(without, i)
			if k := keyOf(next); !tried[k] {
				tried[k] = true
				queue = append(queue, next)
			}
		}
	}
	return sets, s.builds <= maxBuilds && ctx.Err() == nil, nil
}

// minimal finds one minimal set that avoids the given statements, false when the statement does not follow then.
func (b *Base) minimal(s *search, st *reasonerv1.Statement, without []int) ([]int, bool, error) {
	drop := map[int]bool{}
	for _, i := range without {
		drop[i] = true
	}
	var keep []int
	for i := range b.Statements {
		if !drop[i] {
			keep = append(keep, i)
		}
	}
	set, ok, err := b.usedBy(s, st, keep)
	if err != nil || !ok {
		return nil, false, err
	}
	for i := 0; i < len(set); {
		rest := append(append([]int{}, set[:i]...), set[i+1:]...)
		_, ok, err := b.usedBy(s, st, rest)
		if err != nil {
			return nil, false, err
		}
		if ok {
			set = rest
		} else {
			i++
		}
	}
	return set, true, nil
}

// usedBy proves the statement from some of the statements and returns the ones the proof rests on.
func (b *Base) usedBy(s *search, st *reasonerv1.Statement, keep []int) ([]int, bool, error) {
	if !s.spend() {
		return nil, false, nil
	}
	part, err := NewBase(pick(b.Statements, keep))
	if err != nil {
		return nil, false, err
	}
	proofs, ok, err := part.follows(st)
	if err != nil || !ok {
		return nil, false, err
	}
	var out []int
	for _, i := range joined(proofs).Leaves() {
		out = append(out, keep[i])
	}
	return out, true, nil
}

// Building a model: statements in, everything that follows out. A model is immutable once built, so one can serve many
// questions at the same time.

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

// errTooMuch is returned for statements from which too much follows.
var errTooMuch = fault.TooLarge("too much follows from the statements to hold in one model")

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

// BuildModel derives everything that follows from the statements. It refuses a statement the rules cannot use.
func BuildModel(stmts []*reasonerv1.Statement) (*Model, error) {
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
		return nil, errTooMuch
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

// Atoms and derivations: every fact the reasoner holds is an atom, and the first way it was derived is kept so
// that proofs can be rebuilt. First derivations only use atoms derived before them, so proofs never loop.

type atomKind uint8

const (
	atomSub atomKind = iota + 1
	atomLink
	atomType
	atomRel
	atomSame
)

type atom struct {
	kind atomKind
	a    int32
	b    int32
	c    int32
}

type derivation struct {
	rule     string
	premises []atom
	src      []int32
}

// subAtom is c ⊑ d.
func subAtom(c, d int32) atom {
	return atom{kind: atomSub, a: c, b: d}
}

// linkAtom is c ⊑ ∃r.d.
func linkAtom(r, c, d int32) atom {
	return atom{kind: atomLink, a: r, b: c, c: d}
}

// typeAtom is n : c.
func typeAtom(n, c int32) atom {
	return atom{kind: atomType, a: n, b: c}
}

// relAtom is r(s, o).
func relAtom(r, s, o int32) atom {
	return atom{kind: atomRel, a: r, b: s, c: o}
}

// sameAtom is a = b, with the smaller number first.
func sameAtom(a, b int32) atom {
	if b < a {
		a, b = b, a
	}
	return atom{kind: atomSame, a: a, b: b}
}

// by builds a derivation from a rule, its premises and the statements it used directly.
func by(rule string, src int32, premises ...atom) derivation {
	d := derivation{rule: rule, premises: premises}
	if src >= 0 {
		d.src = []int32{src}
	}
	return d
}

// OWL 2 EL classification by completion rules (Baader, Brandt, Lutz 2005, the rule set ELK implements). For every
// concept C it computes S(C), the named and internal concepts that subsume C, and the links C ⊑ ∃r.D. Ranges are
// handled by giving each (filler, role) pair its own successor node that also carries the role's ranges.

type edge struct {
	role int32
	node int32
}

// inherited is a range of a role, by its position, with the statements that put the role below the one it is stated of.
type inherited struct {
	at  int
	via []int32
}

type elState struct {
	k          *kb
	subs       []map[int32]bool
	subList    [][]int32
	links      map[atom]bool
	succ       [][]edge
	pred       [][]edge
	derivs     map[atom]derivation
	queue      []atom
	gciBy      map[int32][]int
	someRHSBy  map[int32][]int
	someLHSBy  map[[2]int32][]int
	inclUp     map[int32][]int
	chainFirst map[int32][]int
	chainSec   map[int32][]int
	rangesUp   map[int32][]inherited
	rangeNode  map[[2]int32]int32
}

// classify runs the completion rules to a fixpoint.
func classify(k *kb) *elState {
	s := &elState{k: k, links: map[atom]bool{}, derivs: map[atom]derivation{}, rangeNode: map[[2]int32]int32{}}
	s.index()
	for c := int32(0); int(c) < k.concepts.size(); c++ {
		s.initConcept(c)
	}
	s.run()
	return s
}

// index builds the lookup tables the rules use.
func (s *elState) index() {
	k := s.k
	s.gciBy, s.someRHSBy, s.someLHSBy = map[int32][]int{}, map[int32][]int{}, map[[2]int32][]int{}
	s.inclUp, s.chainFirst, s.chainSec = map[int32][]int{}, map[int32][]int{}, map[int32][]int{}
	for i, g := range k.gcis {
		for _, c := range uniq(g.lhs) {
			s.gciBy[c] = append(s.gciBy[c], i)
		}
	}
	for i, e := range k.someRHS {
		s.someRHSBy[e.concept] = append(s.someRHSBy[e.concept], i)
	}
	for i, e := range k.someLHS {
		key := [2]int32{e.role, e.filler}
		s.someLHSBy[key] = append(s.someLHSBy[key], i)
	}
	for i, r := range k.inclusions {
		s.inclUp[r.sub] = append(s.inclUp[r.sub], i)
	}
	for i, c := range k.chains {
		s.chainFirst[c.first] = append(s.chainFirst[c.first], i)
		s.chainSec[c.second] = append(s.chainSec[c.second], i)
	}
	s.rangesUp = s.inheritedRanges()
}

// inheritedRanges lists, for every role, the ranges declared on it and on every role above it.
func (s *elState) inheritedRanges() map[int32][]inherited {
	direct := map[int32][]int{}
	for i, r := range s.k.ranges {
		direct[r.role] = append(direct[r.role], i)
	}
	out := map[int32][]inherited{}
	for r := int32(0); int(r) < s.k.roles.size(); r++ {
		s.collectRanges(r, direct, out)
	}
	return out
}

// collectRanges walks up the role hierarchy from r, gathering ranges into out[root].
func (s *elState) collectRanges(root int32, direct map[int32][]int, out map[int32][]inherited) {
	via := map[int32][]int32{root: nil}
	queue := []int32{root}
	for len(queue) > 0 {
		r := queue[0]
		queue = queue[1:]
		for _, i := range direct[r] {
			out[root] = append(out[root], inherited{at: i, via: via[r]})
		}
		for _, i := range s.inclUp[r] {
			inc := s.k.inclusions[i]
			if _, ok := via[inc.sup]; !ok {
				via[inc.sup] = append(slices.Clone(via[r]), inc.src)
				queue = append(queue, inc.sup)
			}
		}
	}
}

// grow makes room for concepts added after classification started.
func (s *elState) grow() {
	for len(s.subs) < s.k.concepts.size() {
		s.subs = append(s.subs, map[int32]bool{})
		s.subList = append(s.subList, nil)
		s.succ = append(s.succ, nil)
		s.pred = append(s.pred, nil)
	}
}

// initConcept seeds S(c) with c and ⊤.
func (s *elState) initConcept(c int32) {
	s.grow()
	s.addSub(c, c, derivation{rule: "el-init"})
	s.addSub(c, topConcept, derivation{rule: "el-top"})
}

// has tells whether d ∈ S(c).
func (s *elState) has(c, d int32) bool {
	return int(c) < len(s.subs) && s.subs[c][d]
}

// addSub records d ∈ S(c) the first time it is derived.
func (s *elState) addSub(c, d int32, how derivation) {
	if s.subs[c][d] {
		return
	}
	s.subs[c][d] = true
	s.subList[c] = append(s.subList[c], d)
	a := subAtom(c, d)
	s.derivs[a] = how
	s.queue = append(s.queue, a)
}

// addLink records c ⊑ ∃r.d the first time it is derived.
func (s *elState) addLink(r, c, d int32, how derivation) {
	a := linkAtom(r, c, d)
	if s.links[a] {
		return
	}
	s.links[a] = true
	s.succ[c] = append(s.succ[c], edge{role: r, node: d})
	s.pred[d] = append(s.pred[d], edge{role: r, node: c})
	s.derivs[a] = how
	s.queue = append(s.queue, a)
}

// run processes the queue until nothing new is derived, or too much is.
func (s *elState) run() {
	for len(s.queue) > 0 {
		if s.k.overflow = s.k.overflow || len(s.derivs) > maxDerived; s.k.overflow {
			return
		}
		a := s.queue[0]
		s.queue = s.queue[1:]
		if a.kind == atomSub {
			s.onSub(a.a, a.b)
		} else {
			s.onLink(a.a, a.b, a.c)
		}
	}
}

// onSub applies the rules whose premise is a new d ∈ S(c).
func (s *elState) onSub(c, d int32) {
	s.applyConjunctions(c, d)
	for _, i := range s.someRHSBy[d] {
		e := s.k.someRHS[i]
		s.addLink(e.role, c, s.successor(e.filler, e.role), by("el-cr3", e.src, subAtom(c, d)))
	}
	for _, p := range s.pred[c] {
		s.backward(p.role, p.node, c, d)
	}
}

// applyConjunctions is rules CR1 and CR2: C ⊑ D1 ... Dn and D1 ⊓ ... ⊓ Dn ⊑ E give C ⊑ E.
func (s *elState) applyConjunctions(c, d int32) {
	for _, i := range s.gciBy[d] {
		g := s.k.gcis[i]
		if !s.hasAll(c, g.lhs) {
			continue
		}
		premises := make([]atom, 0, len(g.lhs))
		for _, l := range g.lhs {
			premises = append(premises, subAtom(c, l))
		}
		rule := "el-cr1"
		if len(g.lhs) > 1 {
			rule = "el-cr2"
		}
		s.addSub(c, g.rhs, by(rule, g.src, premises...))
	}
}

// hasAll tells whether every concept of a conjunction subsumes c.
func (s *elState) hasAll(c int32, cs []int32) bool {
	for _, x := range cs {
		if !s.subs[c][x] {
			return false
		}
	}
	return true
}

// backward is rules CR4 and CR5 seen from the filler: b ⊑ ∃r.c and d ∈ S(c).
func (s *elState) backward(r, b, c, d int32) {
	link := linkAtom(r, b, c)
	for _, i := range s.someLHSBy[[2]int32{r, d}] {
		e := s.k.someLHS[i]
		s.addSub(b, e.concept, by("el-cr4", e.src, link, subAtom(c, d)))
	}
	if d == bottomConcept {
		s.addSub(b, bottomConcept, by("el-cr5", -1, link, subAtom(c, d)))
	}
}

// onLink applies the rules whose premise is a new c ⊑ ∃r.d.
func (s *elState) onLink(r, c, d int32) {
	for _, x := range s.subList[d] {
		s.backward(r, c, d, x)
	}
	link := linkAtom(r, c, d)
	for _, i := range s.inclUp[r] {
		inc := s.k.inclusions[i]
		s.addLink(inc.sup, c, d, by("el-cr10", inc.src, link))
	}
	for _, i := range s.chainFirst[r] {
		ch := s.k.chains[i]
		for _, e := range s.succ[d] {
			if e.role == ch.second {
				s.addLink(ch.sup, c, e.node, by("el-cr11", ch.src, link, linkAtom(e.role, d, e.node)))
			}
		}
	}
	for _, i := range s.chainSec[r] {
		ch := s.k.chains[i]
		for _, e := range s.pred[c] {
			if e.role == ch.first {
				s.addLink(ch.sup, e.node, d, by("el-cr11", ch.src, linkAtom(e.role, e.node, c), link))
			}
		}
	}
}

// successor is the node a link C ⊑ ∃r.F points at: F itself, or F ⊓ the ranges of r when r has any.
func (s *elState) successor(filler, r int32) int32 {
	rs := s.rangesUp[r]
	if len(rs) == 0 {
		return filler
	}
	key := [2]int32{filler, r}
	if n, ok := s.rangeNode[key]; ok {
		return n
	}
	n := s.k.freshConcept(nil)
	s.rangeNode[key] = n
	s.k.rangeOrigin = append(s.k.rangeOrigin, rangeOrigin{node: n, filler: filler, role: r})
	s.initConcept(n)
	s.addSub(n, filler, derivation{rule: "el-filler"})
	for _, r := range rs {
		rg := s.k.ranges[r.at]
		s.addSub(n, rg.concept, derivation{rule: "prp-rng", src: append(slices.Clone(r.via), rg.src)})
	}
	return n
}

// unsatisfiable lists the named classes that can have no instance.
func (s *elState) unsatisfiable() []int32 {
	var out []int32
	for c := int32(2); int(c) < len(s.subs); c++ {
		if s.subs[c][bottomConcept] && !s.k.isFresh(c) {
			out = append(out, c)
		}
	}
	return out
}

// uniq drops repeated values, keeping the first of each.
func uniq(xs []int32) []int32 {
	seen := map[int32]bool{}
	out := xs[:0:0]
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// Class expressions to concepts. A named class is its own concept. Anything else gets a fresh concept defined by
// axioms in the direction the position needs, so the rules only ever see named concepts.

// concept returns the concept that stands for an expression in a position of the given polarity.
func (k *kb) concept(e *reasonerv1.ClassExpr, pol polarity) int32 {
	if e == nil {
		return topConcept
	}
	if n, ok := e.Expr.(*reasonerv1.ClassExpr_Named); ok {
		return k.concepts.id(n.Named)
	}
	x := k.freshConcept(e)
	if pol&positive != 0 {
		k.definePositive(x, e)
	}
	if pol&negative != 0 {
		k.defineNegative(x, e)
	}
	return x
}

// definePositive adds axioms that make x imply the expression (x ⊑ e).
func (k *kb) definePositive(x int32, e *reasonerv1.ClassExpr) {
	src := k.cur
	switch v := e.Expr.(type) {
	case *reasonerv1.ClassExpr_And:
		for _, item := range v.And.GetItems() {
			k.gcis = append(k.gcis, gci{lhs: []int32{x}, rhs: k.concept(item, positive), src: src})
		}
	case *reasonerv1.ClassExpr_Some:
		k.someRHS = append(k.someRHS, existential{concept: x, role: k.role(v.Some.GetProperty()),
			filler: k.concept(v.Some.GetFiller(), positive), src: src})
	case *reasonerv1.ClassExpr_All:
		k.allRHS = append(k.allRHS, existential{concept: x, role: k.role(v.All.GetProperty()),
			filler: k.concept(v.All.GetFiller(), positive), src: src})
	case *reasonerv1.ClassExpr_HasValue:
		r, n := k.role(v.HasValue.GetProperty()), k.node(v.HasValue.GetIndividual())
		k.someRHS = append(k.someRHS, existential{concept: x, role: r, filler: k.nominalOf(n), src: src})
		k.hasValueRHS = append(k.hasValueRHS, hasValue{concept: x, role: r, node: n, src: src})
	case *reasonerv1.ClassExpr_MaxCard:
		k.atMost(x, v.MaxCard)
	case *reasonerv1.ClassExpr_Not:
		k.gcis = append(k.gcis, gci{lhs: []int32{x, k.concept(v.Not, negative)}, rhs: bottomConcept, src: src})
	default:
		k.warn(src, "or is only supported on the left-hand side")
	}
}

// atMost makes x imply a limit on the values of a property. No value at all is written as "not some", which the rules
// for classes know too.
func (k *kb) atMost(x int32, m *reasonerv1.Cardinality) {
	switch m.GetN() {
	case 0:
		some := k.concept(SomeExpr(m.GetProperty(), m.GetFiller()), negative)
		k.gcis = append(k.gcis, gci{lhs: []int32{x, some}, rhs: bottomConcept, src: k.cur})
	case 1:
		k.maxCards = append(k.maxCards, maxCard{concept: x, role: k.role(m.GetProperty()),
			filler: k.concept(m.GetFiller(), negative), src: k.cur})
	default:
		k.warn(k.cur, "at most N is supported for 0 and 1 only")
	}
}

// defineNegative adds axioms that make the expression imply x (e ⊑ x).
func (k *kb) defineNegative(x int32, e *reasonerv1.ClassExpr) {
	src := k.cur
	switch v := e.Expr.(type) {
	case *reasonerv1.ClassExpr_And:
		lhs := make([]int32, 0, len(v.And.GetItems()))
		for _, item := range v.And.GetItems() {
			lhs = append(lhs, k.concept(item, negative))
		}
		k.gcis = append(k.gcis, gci{lhs: lhs, rhs: x, src: src})
	case *reasonerv1.ClassExpr_Or:
		for _, item := range v.Or.GetItems() {
			k.gcis = append(k.gcis, gci{lhs: []int32{k.concept(item, negative)}, rhs: x, src: src})
		}
	case *reasonerv1.ClassExpr_Some:
		k.someLHS = append(k.someLHS, existential{concept: x, role: k.role(v.Some.GetProperty()),
			filler: k.concept(v.Some.GetFiller(), negative), src: src})
	case *reasonerv1.ClassExpr_HasValue:
		n := k.node(v.HasValue.GetIndividual())
		k.someLHS = append(k.someLHS, existential{concept: x, role: k.role(v.HasValue.GetProperty()),
			filler: k.nominalOf(n), src: src})
	default:
		k.warn(src, "all, not and at most are only supported on the right-hand side")
	}
}

// Everything a model says about named terms, as plain facts: for listing what follows about a term, and for what a
// change adds and takes away.

// The relations of facts that are not properties.
const (
	IsA        = "is_a"
	InstanceOf = "instance_of"
	SameAs     = "same_as"
)

// Fact is one relation between two named terms that follows. Every tells that it holds for every member of the
// subject with some member of the object, rather than between two individuals.
type Fact struct {
	Subject  string
	Relation string
	Object   string
	Every    bool
}

// Facts lists what follows between named terms, except that everything is itself and a thing.
func (m *Model) Facts() map[Fact]bool {
	out := map[Fact]bool{}
	for c := range m.el.subs {
		if name := m.k.concepts.name(int32(c)); !hidden(name) {
			m.classFacts(int32(c), name, out)
		}
	}
	for n := range m.rl.canon {
		if name := m.k.nodes.name(int32(n)); !hidden(name) && !m.k.literal[int32(n)] {
			m.nodeFacts(int32(n), name, out)
		}
	}
	return out
}

// classFacts adds the classes above c and what every c is linked to. A class that can have no member is below
// everything, so nothing is listed for it.
func (m *Model) classFacts(c int32, name string, out map[Fact]bool) {
	if m.el.has(c, bottomConcept) {
		return
	}
	for _, d := range m.el.subList[c] {
		if up := m.k.concepts.name(d); d != c && !hidden(up) {
			out[Fact{name, IsA, up, false}] = true
		}
	}
	for _, e := range m.el.succ[c] {
		r := m.k.roles.name(e.role)
		if hidden(r) {
			continue
		}
		for _, d := range m.el.subList[e.node] {
			if to := m.k.concepts.name(d); !hidden(to) {
				out[Fact{name, r, to, true}] = true
			}
		}
	}
}

// nodeFacts adds the classes, links and other names of an individual.
func (m *Model) nodeFacts(n int32, name string, out map[Fact]bool) {
	c := m.rl.canon[n]
	if c != n && !hidden(m.k.nodes.name(c)) {
		out[Fact{name, SameAs, m.k.nodes.name(c), false}] = true
	}
	for _, d := range m.rl.typeList[c] {
		if to := m.k.concepts.name(d); !hidden(to) {
			out[Fact{name, InstanceOf, to, false}] = true
		}
	}
	for _, e := range m.rl.out[c] {
		if r := m.k.roles.name(e.role); !hidden(r) && !hidden(m.k.nodes.name(e.node)) {
			out[Fact{name, r, m.k.nodes.name(e.node), false}] = true
		}
	}
}

// Missing lists the facts of a that b does not have, sorted.
func Missing(a, b map[Fact]bool) []Fact {
	var out []Fact
	for f := range a {
		if !b[f] {
			out = append(out, f)
		}
	}
	Sort(out)
	return out
}

// Sort orders facts by subject, relation and object.
func Sort(fs []Fact) {
	slices.SortFunc(fs, func(a, b Fact) int {
		return cmp.Or(cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Relation, b.Relation),
			cmp.Compare(a.Object, b.Object))
	})
}

// Conflict is a contradiction: the class that can have no member, or the individual at fault, and its proof.
type Conflict struct {
	Subject string
	Proof   *Proof
}

// Conflicts lists the contradictions of a base.
func (b *Base) Conflicts() []Conflict {
	p := &prover{m: b.Model, base: len(b.Statements), memo: map[atom]*Proof{}}
	var out []Conflict
	seen := map[string]bool{}
	add := func(subject string, proof *Proof) {
		if key := subject + "\x00" + sentence(proof.Conclusion); !seen[key] {
			seen[key] = true
			out = append(out, Conflict{Subject: subject, Proof: proof})
		}
	}
	for _, c := range b.Model.el.unsatisfiable() {
		if name := b.Model.k.concepts.name(c); !hidden(name) {
			add(name, p.prove(subAtom(c, bottomConcept)))
		}
	}
	for _, c := range b.Model.rl.clashes {
		add(b.Model.clashAt(c), p.contradiction(c))
	}
	return out
}

// clashAt names the individual a clash is about.
func (m *Model) clashAt(c engineClash) string {
	if len(c.premises) == 0 {
		return ""
	}
	switch a := c.premises[0]; a.kind {
	case atomSub:
		return m.k.concepts.name(a.a)
	case atomRel:
		return m.k.nodes.name(a.b)
	case atomType, atomSame:
		return m.k.nodes.name(a.a)
	}
	return ""
}

// Goals: what must be derived for a statement to follow. A statement that is not one atom already is asked with fresh
// names: to ask whether every C is a D, a fresh class below C must end up below D. To ask whether a property is
// transitive, three fresh individuals linked in a row must end up linked end to end.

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

// Normalisation: statements become the small set of axiom shapes the rules run on. Complex class expressions are
// named by fresh internal concepts, defined in the direction the position needs (right-hand side: the fresh
// concept implies the expression, left-hand side: the expression implies it).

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
	if v, ok := rdf.XSDValue(name, l.GetLexical()); ok {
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

// Proofs: the derivations the rules kept, read back as a tree from a conclusion to the statements it rests on. Steps
// that only restate the one before are left out.

// WordKind says what a word of a sentence names.
type WordKind int

// The kinds of words: plain text, or the name of a class, a property or an individual that a reader may know by a
// label.
const (
	Plain WordKind = iota
	Class
	Property
	Individual
)

// Word is a piece of a sentence.
type Word struct {
	Kind WordKind
	Text string
}

// Proof is a conclusion, the rule that gives it and the proofs of what the rule needs. Statements are positions in
// the base. An assumption of the question is not one of them.
type Proof struct {
	Conclusion []Word
	Rule       string
	Statements []int
	Premises   []*Proof
}

// Leaves lists the statements a proof rests on, in order.
func (p *Proof) Leaves() []int {
	set, seen := map[int]bool{}, map[*Proof]bool{}
	p.collect(set, seen)
	out := make([]int, 0, len(set))
	for i := range set {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// moved is the proof with its positions looked up in a list, sharing what the proof shares.
func (p *Proof) moved(at []int, done map[*Proof]*Proof) *Proof {
	if q, ok := done[p]; ok {
		return q
	}
	q := &Proof{Conclusion: p.Conclusion, Rule: p.Rule}
	done[p] = q
	for _, i := range p.Statements {
		q.Statements = append(q.Statements, at[i])
	}
	for _, r := range p.Premises {
		q.Premises = append(q.Premises, r.moved(at, done))
	}
	return q
}

// collect adds the statements of a proof and its premises, visiting a shared premise once.
func (p *Proof) collect(set map[int]bool, seen map[*Proof]bool) {
	if seen[p] {
		return
	}
	seen[p] = true
	for _, i := range p.Statements {
		set[i] = true
	}
	for _, q := range p.Premises {
		q.collect(set, seen)
	}
}

// prover reads the derivations of one model.
type prover struct {
	m     *Model
	names map[string]*reasonerv1.ClassExpr
	base  int
	memo  map[atom]*Proof
}

// trivial are the rules that say nothing worth reading.
var trivial = map[string]bool{"el-init": true, "el-top": true, "el-filler": true, "rdfs-top": true, "nominal": true}

// prove writes the proof of an atom.
func (p *prover) prove(a atom) *Proof {
	if q, ok := p.memo[a]; ok {
		return q
	}
	d := p.m.rl.derivs[a]
	q := &Proof{Conclusion: p.words(a), Rule: d.rule}
	p.memo[a] = q
	p.fill(q, d.src, d.premises)
	p.shorten(q)
	return q
}

// proveHit writes the proof of a conclusion found in the model.
func (p *prover) proveHit(h *hit) *Proof {
	if len(h.from) == 1 {
		return p.prove(h.from[0])
	}
	q := &Proof{Conclusion: p.words(h.says), Rule: "eq-rep"}
	p.fill(q, nil, h.from)
	return q
}

// fill adds the statements and the premises of a step.
func (p *prover) fill(q *Proof, src []int32, premises []atom) {
	for _, s := range src {
		if int(s) < p.base {
			q.Statements = append(q.Statements, int(s))
		}
	}
	for _, x := range premises {
		if trivial[p.m.rl.derivs[x].rule] {
			continue
		}
		if r := p.prove(x); !slices.Contains(q.Premises, r) {
			q.Premises = append(q.Premises, r)
		}
	}
}

// shorten names a step that only repeats statements "stated", and takes over the only premise of a step that says the
// same as it does.
func (p *prover) shorten(q *Proof) {
	if len(q.Premises) == 0 {
		q.Rule = "stated"
		return
	}
	if len(q.Premises) != 1 || sentence(q.Conclusion) != sentence(q.Premises[0].Conclusion) {
		return
	}
	r := q.Premises[0]
	own := q.Statements
	q.Rule, q.Premises = r.Rule, r.Premises
	q.Statements = append(own, r.Statements...)
	slices.Sort(q.Statements)
	q.Statements = slices.Compact(q.Statements)
}

// contradiction writes the proof of a clash.
func (p *prover) contradiction(c engineClash) *Proof {
	q := &Proof{Conclusion: append(p.clashSubject(c), Word{Text: ": " + c.detail}), Rule: c.kind}
	p.fill(q, c.src, c.premises)
	return q
}

// clashSubject names what a clash is about: the conclusion of its first premise.
func (p *prover) clashSubject(c engineClash) []Word {
	if len(c.premises) == 0 {
		return []Word{{Text: "contradiction"}}
	}
	return p.words(c.premises[0])
}

// words says an atom in words.
func (p *prover) words(a atom) []Word {
	k := p.m.k
	switch a.kind {
	case atomSub:
		return p.subWords(a.a, a.b)
	case atomLink:
		return slices.Concat(plain("every "), p.concept(a.b), link(k.roles.name(a.a)), plain("some "), p.concept(a.c))
	case atomType:
		if n, ok := k.nominal[a.b]; ok {
			return p.words(sameAtom(a.a, n))
		}
		if a.b == bottomConcept {
			return slices.Concat(p.node(a.a), plain(" cannot exist"))
		}
		if e := p.exprOf(a.b); e != nil && e.GetNamed() == "" {
			return slices.Concat(p.node(a.a), exprWords(e, false))
		}
		return slices.Concat(p.node(a.a), plain(" is a "), p.concept(a.b))
	case atomRel:
		return slices.Concat(p.node(a.b), link(k.roles.name(a.a)), p.node(a.c))
	}
	return slices.Concat(p.node(a.a), plain(" is the same as "), p.node(a.b))
}

// subWords says c ⊑ d.
func (p *prover) subWords(c, d int32) []Word {
	if d == bottomConcept {
		return slices.Concat(plain("there can be no "), p.concept(c))
	}
	if e := p.exprOf(d); e != nil && e.GetNamed() == "" {
		return slices.Concat(plain("every "), p.concept(c), exprWords(e, false))
	}
	return slices.Concat(plain("every "), p.concept(c), plain(" is a "), p.concept(d))
}

// exprOf is the expression a made-up concept stands for, nil for a class.
func (p *prover) exprOf(c int32) *reasonerv1.ClassExpr {
	if e := p.names[p.m.k.concepts.name(c)]; e != nil {
		return e
	}
	return p.m.k.freshExpr[c]
}

// concept names a class or says the expression it stands for.
func (p *prover) concept(c int32) []Word {
	if e := p.exprOf(c); e != nil {
		return exprWords(e, true)
	}
	for _, o := range p.m.k.rangeOrigin {
		if o.node == c {
			return p.concept(o.filler)
		}
	}
	if n, ok := p.m.k.nominal[c]; ok {
		return p.node(n)
	}
	if c == topConcept {
		return plain("thing")
	}
	return []Word{{Kind: Class, Text: p.m.k.concepts.name(c)}}
}

// node names an individual, or one of the unnamed ones of a question.
func (p *prover) node(n int32) []Word {
	name := p.m.k.nodes.name(n)
	if rest, ok := strings.CutPrefix(name, probePrefix); ok {
		return plain("something (" + rest + ")")
	}
	if p.m.k.literal[n] {
		text, _, _ := strings.Cut(name, "^^")
		return plain(text)
	}
	return []Word{{Kind: Individual, Text: name}}
}

// plain is one word of plain text.
func plain(s string) []Word {
	return []Word{{Text: s}}
}

// link is a property used as the verb of a sentence.
func link(r string) []Word {
	if strings.HasPrefix(r, freshPrefix) {
		return plain(" leads to ")
	}
	return []Word{{Text: " "}, {Kind: Property, Text: r}, {Text: " "}}
}

// exprWords says a class expression, as a noun ("thing that ...") or as what follows a subject.
func exprWords(e *reasonerv1.ClassExpr, noun bool) []Word {
	if n := e.GetNamed(); n != "" {
		if noun {
			return []Word{{Kind: Class, Text: n}}
		}
		return []Word{{Text: " is a "}, {Kind: Class, Text: n}}
	}
	said := exprVerb(e)
	if noun {
		return append(plain("thing that"), said...)
	}
	return said
}

// exprVerb says an expression as what follows a subject.
func exprVerb(e *reasonerv1.ClassExpr) []Word {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Some:
		return slices.Concat(link(v.Some.GetProperty()), plain("some "), filler(v.Some.GetFiller()))
	case *reasonerv1.ClassExpr_All:
		return slices.Concat(link(v.All.GetProperty()), plain("only "), filler(v.All.GetFiller()))
	case *reasonerv1.ClassExpr_And:
		return joinExprs(v.And.GetItems(), " and")
	case *reasonerv1.ClassExpr_Or:
		return joinExprs(v.Or.GetItems(), " or")
	case *reasonerv1.ClassExpr_HasValue:
		return append(link(v.HasValue.GetProperty()), Word{Kind: Individual, Text: v.HasValue.GetIndividual()})
	case *reasonerv1.ClassExpr_MaxCard:
		return slices.Concat(link(v.MaxCard.GetProperty()),
			plain("at most "+strconv.Itoa(int(v.MaxCard.GetN()))+" "), filler(v.MaxCard.GetFiller()))
	case *reasonerv1.ClassExpr_Not:
		return slices.Concat(plain(" is not a "), filler(v.Not))
	}
	return plain(" is a thing")
}

// filler says the class a restriction is about.
func filler(e *reasonerv1.ClassExpr) []Word {
	if e == nil {
		return plain("thing")
	}
	return exprWords(e, true)
}

// joinExprs says several expressions joined by a word.
func joinExprs(items []*reasonerv1.ClassExpr, by string) []Word {
	var out []Word
	for i, e := range items {
		if i > 0 {
			out = append(out, Word{Text: by})
		}
		out = append(out, exprWords(e, false)...)
	}
	return out
}

// sentence joins words as they are.
func sentence(ws []Word) string {
	var b strings.Builder
	for _, w := range ws {
		b.WriteString(w.Text)
	}
	return b.String()
}

// OWL 2 RL forward chaining over individuals (the rule names are the ones in the OWL 2 Profiles document,
// section 4.3). Types are closed under the EL classification, so cax-sco needs no separate pass. Equality is kept
// by merging individuals: when sameAs is derived, the run restarts on canonical individuals, which reaches the
// same fixpoint as the eq-rep rules.

type engineClash struct {
	kind     string
	detail   string
	premises []atom
	src      []int32
}

type rlState struct {
	k          *kb
	el         *elState
	canon      []int32
	types      map[int32]map[int32]bool
	typeList   map[int32][]int32
	rels       map[atom]bool
	out        map[int32][]edge
	in         map[int32][]edge
	derivs     map[atom]derivation
	queue      []atom
	merges     []atom
	clashes    []engineClash
	ix         rlIndex
	negSet     map[atom]triple
	steps      int
	mergeEdges map[int32][]int32
}

type rlIndex struct {
	someLHSByF  map[int32][]int
	someLHSByR  map[int32][]int
	allByC      map[int32][]int
	allByR      map[int32][]int
	hvByC       map[int32][]int
	maxByC      map[int32][]int
	keysByC     map[int32][]int
	invBy       map[int32][]int
	charRoles   map[string]map[int32]int32
	disjointBy  map[int32][]int
	rangesDirec map[int32][]int
}

// saturate runs the RL rules to a fixpoint, restarting after each round that merged individuals. Every such round
// leaves fewer individuals, so it ends. When that takes more than the given steps, the model is marked as too much.
func saturate(k *kb, el *elState, steps int) *rlState {
	s := &rlState{k: k, el: el, derivs: el.derivs, steps: steps, mergeEdges: map[int32][]int32{}}
	s.canon = make([]int32, k.nodes.size())
	for i := range s.canon {
		s.canon[i] = int32(i)
	}
	s.buildIndex()
	for again := true; again; again = !k.overflow && s.applyMerges() {
		s.reset()
		s.seed()
		s.run()
	}
	s.checkDifferent()
	if el.has(topConcept, bottomConcept) {
		s.clash("nothing", "the statements leave no room for anything", noStatement, subAtom(topConcept, bottomConcept))
	}
	return s
}

// buildIndex prepares the lookups for the rules over individuals.
func (s *rlState) buildIndex() {
	k := s.k
	ix := rlIndex{someLHSByF: map[int32][]int{}, someLHSByR: map[int32][]int{}, allByC: map[int32][]int{},
		allByR: map[int32][]int{}, hvByC: map[int32][]int{}, maxByC: map[int32][]int{}, keysByC: map[int32][]int{},
		invBy: map[int32][]int{}, disjointBy: map[int32][]int{}, rangesDirec: map[int32][]int{}}
	for i, e := range k.someLHS {
		ix.someLHSByF[e.filler] = append(ix.someLHSByF[e.filler], i)
		ix.someLHSByR[e.role] = append(ix.someLHSByR[e.role], i)
	}
	for i, e := range k.allRHS {
		ix.allByC[e.concept] = append(ix.allByC[e.concept], i)
		ix.allByR[e.role] = append(ix.allByR[e.role], i)
	}
	for i, h := range k.hasValueRHS {
		ix.hvByC[h.concept] = append(ix.hvByC[h.concept], i)
	}
	for i, m := range k.maxCards {
		ix.maxByC[m.concept] = append(ix.maxByC[m.concept], i)
	}
	for i, kk := range k.keys {
		ix.keysByC[kk.class] = append(ix.keysByC[kk.class], i)
	}
	for i, p := range k.inverses {
		ix.invBy[p.a] = append(ix.invBy[p.a], i)
		ix.invBy[p.b] = append(ix.invBy[p.b], i)
	}
	for i, p := range k.disjointR {
		ix.disjointBy[p.a] = append(ix.disjointBy[p.a], i)
		ix.disjointBy[p.b] = append(ix.disjointBy[p.b], i)
	}
	for i, r := range k.ranges {
		ix.rangesDirec[r.role] = append(ix.rangesDirec[r.role], i)
	}
	ix.charRoles = s.characteristicRoles()
	s.ix = ix
}

// characteristicRoles maps each characteristic to the roles that have it, with the statement that said so.
func (s *rlState) characteristicRoles() map[string]map[int32]int32 {
	out := map[string]map[int32]int32{}
	for c, pairs := range s.k.charOf {
		name := c.String()
		out[name] = map[int32]int32{}
		for _, p := range pairs {
			out[name][p.a] = p.src
		}
	}
	return out
}

// reset clears the facts of the previous round, derivations are kept for proofs.
func (s *rlState) reset() {
	s.types, s.typeList = map[int32]map[int32]bool{}, map[int32][]int32{}
	s.rels, s.out, s.in = map[atom]bool{}, map[int32][]edge{}, map[int32][]edge{}
	s.queue, s.merges, s.clashes = nil, nil, nil
	s.negSet = map[atom]triple{}
	for _, t := range s.k.negRels {
		s.negSet[relAtom(t.r, s.canon[t.s], s.canon[t.o])] = t
	}
}

// seed adds the asserted facts, rewritten to canonical individuals.
func (s *rlState) seed() {
	for n := int32(0); int(n) < s.k.nodes.size(); n++ {
		if s.canon[n] == n && !s.k.literal[n] {
			s.addType(n, topConcept, derivation{rule: "rdfs-top"})
		}
	}
	for _, t := range s.k.types {
		s.addType(s.canon[t.node], t.concept, s.rewritten(typeAtom(t.node, t.concept), t.src, t.node))
	}
	for _, t := range s.k.rels {
		s.addRel(t.r, s.canon[t.s], s.canon[t.o], s.rewritten(relAtom(t.r, t.s, t.o), t.src, t.s, t.o))
	}
	for _, l := range s.k.sames {
		for _, n := range l.nodes[1:] {
			s.addSame(l.nodes[0], n, by("asserted", l.src))
		}
	}
}

// merged lists, for the names that were merged into another one, that the two are the same.
func (s *rlState) merged(nodes ...int32) []atom {
	var out []atom
	for _, n := range nodes {
		if x := sameAtom(n, s.canon[n]); s.canon[n] != n && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// rewritten derives an asserted fact. When its individuals were merged, it is derived by eq-rep from the original.
func (s *rlState) rewritten(orig atom, src int32, nodes ...int32) derivation {
	premises := s.merged(nodes...)
	stated := by("asserted", src)
	if src == noStatement {
		stated = by("nominal", src)
	}
	if len(premises) == 0 {
		return stated
	}
	if _, ok := s.derivs[orig]; !ok {
		s.derivs[orig] = stated
	}
	return by("eq-rep", -1, append([]atom{orig}, premises...)...)
}

// addType records n : c the first time it is derived.
func (s *rlState) addType(n, c int32, how derivation) {
	if s.k.literal[n] {
		return
	}
	if s.types[n] == nil {
		s.types[n] = map[int32]bool{}
	}
	if s.types[n][c] {
		return
	}
	s.types[n][c] = true
	s.typeList[n] = append(s.typeList[n], c)
	a := typeAtom(n, c)
	if _, ok := s.derivs[a]; !ok {
		s.derivs[a] = how
	}
	s.queue = append(s.queue, a)
}

// addRel records r(a, b) the first time it is derived. Literals are never subjects.
func (s *rlState) addRel(r, a, b int32, how derivation) {
	if s.k.literal[a] {
		return
	}
	x := relAtom(r, a, b)
	if s.rels[x] {
		return
	}
	s.rels[x] = true
	s.out[a] = append(s.out[a], edge{role: r, node: b})
	s.in[b] = append(s.in[b], edge{role: r, node: a})
	if _, ok := s.derivs[x]; !ok {
		s.derivs[x] = how
	}
	s.queue = append(s.queue, x)
}

// addSame records that two individuals are the same. The merge happens at the end of the round. A literal is the same
// only as itself. An unnamed individual of a question stands for any value, so it may turn out to be a literal.
func (s *rlState) addSame(a, b int32, how derivation) {
	if a == b {
		return
	}
	x := sameAtom(a, b)
	if s.k.literal[a] && s.k.literal[b] {
		s.clashes = append(s.clashes, engineClash{kind: "different_literals",
			detail: "two different literal values where only one is allowed", premises: how.premises, src: how.src})
		return
	}
	if s.k.literal[a] && !s.isProbe(b) || s.k.literal[b] && !s.isProbe(a) {
		s.clashes = append(s.clashes, engineClash{kind: "literal_individual",
			detail: "a literal value and an individual where only one is allowed", premises: how.premises,
			src: how.src})
		return
	}
	if _, ok := s.derivs[x]; !ok {
		s.derivs[x] = how
	}
	s.merges = append(s.merges, x)
}

// isProbe tells whether an individual is one of the unnamed ones of a question.
func (s *rlState) isProbe(n int32) bool {
	return strings.HasPrefix(s.k.nodes.name(n), probePrefix)
}

// run processes the queue until nothing new is derived, or too much is.
func (s *rlState) run() {
	for len(s.queue) > 0 {
		if s.k.overflow = s.k.overflow || len(s.derivs) > maxDerived || s.steps <= 0; s.k.overflow {
			return
		}
		s.steps--
		a := s.queue[0]
		s.queue = s.queue[1:]
		if a.kind == atomType {
			s.onType(a.a, a.b)
		} else {
			s.onRel(a.a, a.b, a.c)
		}
	}
}

// onType applies the rules whose premise is a new n : c.
func (s *rlState) onType(n, c int32) {
	t := typeAtom(n, c)
	for _, d := range s.el.subList[c] {
		if d != c {
			s.addType(n, d, by("cax-sco", -1, t, subAtom(c, d)))
		}
	}
	if c == bottomConcept {
		s.clashes = append(s.clashes, engineClash{kind: "unsatisfiable_type",
			detail: "an individual is an instance of " +
				"owl:Nothing (disjoint or contradictory types)", premises: []atom{t}})
	}
	s.typeConjunctions(n, c)
	s.typeRestrictions(n, c)
	s.checkMaxCards(n, c)
	s.checkKeys(n, c)
	s.recheckMaxCards(n)
}

// recheckMaxCards looks again at the individuals linked to n, since a new class of n can make it count.
func (s *rlState) recheckMaxCards(n int32) {
	if len(s.k.maxCards) == 0 {
		return
	}
	for _, e := range s.in[n] {
		for _, c := range s.typeList[e.node] {
			s.checkMaxCards(e.node, c)
		}
	}
}

// typeConjunctions is cls-int1 over individuals: n : C1 ... Cn and C1 ⊓ ... ⊓ Cn ⊑ D give n : D.
func (s *rlState) typeConjunctions(n, c int32) {
	for _, i := range s.el.gciBy[c] {
		g := s.k.gcis[i]
		if len(g.lhs) < 2 || !s.typedAll(n, g.lhs) {
			continue
		}
		premises := make([]atom, 0, len(g.lhs))
		for _, l := range g.lhs {
			premises = append(premises, typeAtom(n, l))
		}
		s.addType(n, g.rhs, by("cls-int1", g.src, premises...))
	}
}

// typedAll tells whether n has every one of the types.
func (s *rlState) typedAll(n int32, cs []int32) bool {
	for _, c := range cs {
		if !s.types[n][c] {
			return false
		}
	}
	return true
}

// typeRestrictions applies cls-hv1, cls-avf and cls-svf1 for a new type.
func (s *rlState) typeRestrictions(n, c int32) {
	t := typeAtom(n, c)
	for _, i := range s.ix.hvByC[c] {
		h := s.k.hasValueRHS[i]
		s.addRel(h.role, n, s.canon[h.node], by("cls-hv1", h.src, append([]atom{t}, s.merged(h.node)...)...))
	}
	for _, i := range s.ix.allByC[c] {
		e := s.k.allRHS[i]
		for _, o := range s.out[n] {
			if o.role == e.role {
				s.addType(o.node, e.filler, by("cls-avf", e.src, t, relAtom(e.role, n, o.node)))
			}
		}
	}
	for _, i := range s.ix.someLHSByF[c] {
		e := s.k.someLHS[i]
		for _, in := range s.in[n] {
			if in.role == e.role {
				s.addType(in.node, e.concept, by("cls-svf1", e.src, relAtom(e.role, in.node, n), t))
			}
		}
	}
}

// onRel applies the rules whose premise is a new r(a, b).
func (s *rlState) onRel(r, a, b int32) {
	x := relAtom(r, a, b)
	for _, i := range s.el.inclUp[r] {
		inc := s.k.inclusions[i]
		s.addRel(inc.sup, a, b, by("prp-spo1", inc.src, x))
	}
	s.relInverses(r, a, b)
	s.relChains(r, a, b)
	s.relRestrictions(r, a, b)
	s.relCharacteristics(r, a, b)
	s.relClashes(r, a, b)
	for _, c := range s.typeList[a] {
		s.checkMaxCards(a, c)
		s.checkKeys(a, c)
	}
}

// relInverses applies prp-inv1, prp-inv2 and prp-symp.
func (s *rlState) relInverses(r, a, b int32) {
	x := relAtom(r, a, b)
	for _, i := range s.ix.invBy[r] {
		p := s.k.inverses[i]
		if p.a == r {
			s.addRel(p.b, b, a, by(invRule(p), p.src, x))
		}
		if p.b == r && p.a != p.b {
			s.addRel(p.a, b, a, by("prp-inv2", p.src, x))
		}
	}
}

// invRule names the rule for an inverse pair: symmetry when a property is its own inverse.
func invRule(p rolePair) string {
	if p.a == p.b {
		return "prp-symp"
	}
	return "prp-inv1"
}

// relChains applies prp-spo2 (and prp-trp, since transitivity is the chain r ∘ r ⊑ r).
func (s *rlState) relChains(r, a, b int32) {
	x := relAtom(r, a, b)
	for _, i := range s.el.chainFirst[r] {
		ch := s.k.chains[i]
		for _, e := range s.out[b] {
			if e.role == ch.second {
				s.addRel(ch.sup, a, e.node, by(chainRule(ch), ch.src, x, relAtom(e.role, b, e.node)))
			}
		}
	}
	for _, i := range s.el.chainSec[r] {
		ch := s.k.chains[i]
		for _, e := range s.in[a] {
			if e.role == ch.first {
				s.addRel(ch.sup, e.node, b, by(chainRule(ch), ch.src, relAtom(e.role, e.node, a), x))
			}
		}
	}
}

// chainRule names the rule for a chain: transitivity when it is r ∘ r ⊑ r.
func chainRule(ch roleChain) string {
	if ch.first == ch.second && ch.second == ch.sup {
		return "prp-trp"
	}
	return "prp-spo2"
}

// relRestrictions applies prp-dom (as ∃r.⊤ ⊑ C), cls-svf1, prp-rng and cls-avf for a new link.
func (s *rlState) relRestrictions(r, a, b int32) {
	x := relAtom(r, a, b)
	for _, i := range s.ix.someLHSByR[r] {
		e := s.k.someLHS[i]
		if e.filler == topConcept && s.k.literal[b] {
			s.addType(a, e.concept, by("prp-dom", e.src, x))
		} else if s.types[b][e.filler] {
			s.addType(a, e.concept, by(svfRule(e), e.src, x, typeAtom(b, e.filler)))
		}
	}
	for _, i := range s.ix.rangesDirec[r] {
		rg := s.k.ranges[i]
		s.addType(b, rg.concept, by("prp-rng", rg.src, x))
	}
	for _, i := range s.ix.allByR[r] {
		e := s.k.allRHS[i]
		if s.types[a][e.concept] {
			s.addType(b, e.filler, by("cls-avf", e.src, typeAtom(a, e.concept), x))
		}
	}
}

// svfRule names the rule for ∃r.F ⊑ C: a domain axiom when F is ⊤.
func svfRule(e existential) string {
	if e.filler == topConcept {
		return "prp-dom"
	}
	return "cls-svf1"
}

// relCharacteristics applies prp-fp and prp-ifp.
func (s *rlState) relCharacteristics(r, a, b int32) {
	x := relAtom(r, a, b)
	if src, ok := s.ix.charRoles["CHARACTERISTIC_FUNCTIONAL"][r]; ok {
		for _, e := range s.out[a] {
			if e.role == r && e.node != b {
				s.addSame(b, e.node, by("prp-fp", src, x, relAtom(r, a, e.node)))
			}
		}
	}
	if src, ok := s.ix.charRoles["CHARACTERISTIC_INVERSE_FUNCTIONAL"][r]; ok {
		for _, e := range s.in[b] {
			if e.role == r && e.node != a {
				s.addSame(a, e.node, by("prp-ifp", src, x, relAtom(r, e.node, b)))
			}
		}
	}
}

// relClashes applies prp-irp, prp-asyp, prp-pdw and prp-npa.
func (s *rlState) relClashes(r, a, b int32) {
	x := relAtom(r, a, b)
	if src, ok := s.ix.charRoles["CHARACTERISTIC_IRREFLEXIVE"][r]; ok && a == b {
		s.clash("irreflexive", "a property that may not link anything to itself does", src, x)
	}
	if src, ok := s.ix.charRoles["CHARACTERISTIC_ASYMMETRIC"][r]; ok && s.rels[relAtom(r, b, a)] {
		s.clash("asymmetric", "an asymmetric property links two individuals both ways", src, x, relAtom(r, b, a))
	}
	for _, i := range s.ix.disjointBy[r] {
		p := s.k.disjointR[i]
		other := p.a
		if other == r {
			other = p.b
		}
		if s.rels[relAtom(other, a, b)] {
			s.clash("disjoint_properties", "two disjoint properties link the same pair", p.src, x,
				relAtom(other, a, b))
		}
	}
	if no, ok := s.negSet[x]; ok {
		s.clash("negative_assertion", "a link that was stated not to hold is entailed", no.src,
			append([]atom{x}, s.merged(no.s, no.o)...)...)
	}
}

// clash records a contradiction.
func (s *rlState) clash(kind, detail string, src int32, premises ...atom) {
	c := engineClash{kind: kind, detail: detail, premises: premises}
	if src >= 0 {
		c.src = []int32{src}
	}
	s.clashes = append(s.clashes, c)
}

// checkMaxCards applies cls-maxc2 for an individual of a class that allows one value at most.
func (s *rlState) checkMaxCards(n, c int32) {
	for _, i := range s.ix.maxByC[c] {
		m := s.k.maxCards[i]
		var hits []int32
		for _, v := range s.linksOf(n, m.role) {
			if m.filler == topConcept || s.types[v][m.filler] {
				hits = append(hits, v)
			}
		}
		if len(hits) == 0 {
			continue
		}
		first := append(s.valueOf(n, hits[0], m), typeAtom(n, c))
		for _, h := range hits[1:] {
			s.addSame(hits[0], h, by("cls-maxc2", m.src, append(s.valueOf(n, h, m), first...)...))
		}
	}
}

// valueOf is what makes v count for a max cardinality: the link, and its class when the cardinality names one.
func (s *rlState) valueOf(n, v int32, m maxCard) []atom {
	out := []atom{relAtom(m.role, n, v)}
	if m.filler != topConcept {
		out = append(out, typeAtom(v, m.filler))
	}
	return out
}

// checkKeys applies prp-key: two individuals of a keyed class with the same key values are the same.
func (s *rlState) checkKeys(n, c int32) {
	for _, i := range s.ix.keysByC[c] {
		kk := s.k.keys[i]
		if len(s.linksOf(n, kk.roles[0])) == 0 {
			continue
		}
		for _, other := range s.typed() {
			if other == n || !s.types[other][c] {
				continue
			}
			if shared, ok := s.sharedValues(n, other, kk.roles); ok {
				s.addSame(n, other, by("prp-key", kk.src, append(shared, typeAtom(n, c), typeAtom(other, c))...))
			}
		}
	}
}

// typed lists the individuals that have a type, in the order they were numbered.
func (s *rlState) typed() []int32 {
	out := make([]int32, 0, len(s.types))
	for n := range s.types {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// linksOf lists what a role links an individual to.
func (s *rlState) linksOf(n, r int32) []int32 {
	var out []int32
	for _, e := range s.out[n] {
		if e.role == r {
			out = append(out, e.node)
		}
	}
	return out
}

// sharedValues finds a value two individuals share for every role, as links, false when a role has none.
func (s *rlState) sharedValues(a, b int32, roles []int32) ([]atom, bool) {
	var links []atom
	for _, r := range roles {
		i := slices.IndexFunc(s.linksOf(a, r), func(v int32) bool { return s.rels[relAtom(r, b, v)] })
		if i < 0 {
			return nil, false
		}
		v := s.linksOf(a, r)[i]
		links = append(links, relAtom(r, a, v), relAtom(r, b, v))
	}
	return links, true
}

// applyMerges unions the individuals found equal in this round. It reports whether anything changed.
func (s *rlState) applyMerges() bool {
	changed := false
	for _, m := range s.merges {
		a, b := s.find(m.a), s.find(m.b)
		if a == b {
			continue
		}
		if b < a {
			a, b = b, a
		}
		s.mergeEdges[m.a] = append(s.mergeEdges[m.a], m.b)
		s.mergeEdges[m.b] = append(s.mergeEdges[m.b], m.a)
		s.canon[b] = a
		changed = true
	}
	if changed {
		for i := range s.canon {
			s.canon[i] = s.find(int32(i))
		}
		s.deriveCanonicalSames()
	}
	return changed
}

// find returns the representative of an individual.
func (s *rlState) find(n int32) int32 {
	for s.canon[n] != n {
		n = s.canon[n]
	}
	return n
}

// deriveCanonicalSames makes sure every n = canon(n) atom has a derivation (eq-trans along merge edges).
func (s *rlState) deriveCanonicalSames() {
	for n := range s.canon {
		rep := s.canon[n]
		if int32(n) == rep {
			continue
		}
		if _, ok := s.derivs[sameAtom(int32(n), rep)]; ok {
			continue
		}
		path := s.mergePath(int32(n), rep)
		premises := make([]atom, 0, len(path))
		for i := 0; i+1 < len(path); i++ {
			premises = append(premises, sameAtom(path[i], path[i+1]))
		}
		s.derivs[sameAtom(int32(n), rep)] = by("eq-trans", -1, premises...)
	}
}

// mergePath finds a chain of direct merges from a to b.
func (s *rlState) mergePath(a, b int32) []int32 {
	prev := map[int32]int32{a: a}
	queue := []int32{a}
	for len(queue) > 0 && queue[0] != b {
		n := queue[0]
		queue = queue[1:]
		for _, m := range s.mergeEdges[n] {
			if _, ok := prev[m]; !ok {
				prev[m] = n
				queue = append(queue, m)
			}
		}
	}
	path := []int32{b}
	for path[len(path)-1] != a {
		path = append(path, prev[path[len(path)-1]])
	}
	return path
}

// checkDifferent applies eq-diff1: individuals stated different but found the same.
func (s *rlState) checkDifferent() {
	for _, d := range s.k.differents {
		for i := range d.nodes {
			for j := i + 1; j < len(d.nodes); j++ {
				a, b := d.nodes[i], d.nodes[j]
				if s.canon[a] == s.canon[b] {
					s.clash("different_same", "individuals stated to be different are entailed to be the same",
						d.src, s.sameNames(a, b))
				}
			}
		}
	}
}

// sameNames is that two names of one individual are the same, with a derivation from what each was merged into.
func (s *rlState) sameNames(a, b int32) atom {
	x := sameAtom(a, b)
	if _, ok := s.derivs[x]; ok {
		return x
	}
	if a == b {
		s.derivs[x] = by("nominal", noStatement)
	} else {
		s.derivs[x] = by("eq-trans", noStatement, s.merged(a, b)...)
	}
	return x
}

// The rules in plain words, for people who read a proof.

var reasons = map[string]string{
	"stated":              "it is stated",
	"all":                 "each part holds",
	"nominal":             "it is itself",
	"el-cr1":              "a kind of a kind is a kind",
	"el-cr2":              "it is in every one of the classes that together give this",
	"el-cr3":              "what holds for a class holds for its kinds",
	"el-cr4":              "whatever is linked that way is in the class",
	"el-cr5":              "it would need something that cannot exist",
	"el-cr10":             "the one relation is a kind of the other",
	"el-cr11":             "following the relations one after the other gives this one",
	"cax-sco":             "what is in a class is in the classes above it",
	"cls-int1":            "it is in every one of the classes that together give this",
	"cls-hv1":             "everything in the class has this value",
	"cls-avf":             "everything in the class leads only to such things",
	"cls-svf1":            "whatever is linked that way is in the class",
	"cls-maxc2":           "only one is allowed, so the two are one",
	"prp-dom":             "the relation starts only from such things",
	"prp-rng":             "the relation leads only to such things",
	"prp-spo1":            "the one relation is a kind of the other",
	"prp-spo2":            "following the relations one after the other gives this one",
	"prp-trp":             "the relation can be followed step by step",
	"prp-symp":            "the relation goes both ways",
	"prp-inv1":            "the one relation is the opposite of the other",
	"prp-inv2":            "the one relation is the opposite of the other",
	"prp-fp":              "the relation leads to one thing at most, so the two are one",
	"prp-ifp":             "the relation starts from one thing at most, so the two are one",
	"prp-key":             "nothing else shares these values, so the two are one",
	"eq-rep":              "the two names stand for the same thing",
	"eq-trans":            "the same as the same is the same",
	"unsatisfiable_type":  "nothing can be in classes that have nothing in common",
	"nothing":             "something always exists",
	"irreflexive":         "the relation never links a thing to itself",
	"asymmetric":          "the relation never goes both ways",
	"disjoint_properties": "the two relations never link the same pair",
	"negative_assertion":  "it is stated not to hold",
	"different_same":      "they are stated to be different",
	"literal_individual":  "a value is not a thing with a name",
	"different_literals":  "two different values cannot be one",
}

// ReasonOf says a rule in plain words.
func ReasonOf(rule string) string {
	return reasons[rule]
}

// Why not: single statements that would make a missing conclusion follow. Candidates come from what already follows
// about the two ends. Each is tried, and the ones that bring a contradiction are dropped.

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

// Statements in words.

// StatementWords says a statement.
func StatementWords(st *reasonerv1.Statement) []Word {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_Declare:
		return slices.Concat(word(kindWord(a.Declare.GetKind()), a.Declare.GetName()), plain(" is a term"))
	case *reasonerv1.Statement_SubClassOf:
		return everyIs(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_PartOf:
		return everyIs(Named(a.PartOf.GetPart()), SomeExpr(RelationOf(a.PartOf), Named(a.PartOf.GetWhole())))
	case *reasonerv1.Statement_EquivalentClasses:
		return classesWords(a.EquivalentClasses, " mean the same")
	case *reasonerv1.Statement_DisjointClasses:
		return classesWords(a.DisjointClasses, " have nothing in common")
	case *reasonerv1.Statement_ClassAssertion:
		who := word(Individual, a.ClassAssertion.GetIndividual())
		return append(who, exprWords(a.ClassAssertion.GetClass(), false)...)
	case *reasonerv1.Statement_PropertyAssertion:
		return linkWords(a.PropertyAssertion)
	case *reasonerv1.Statement_NegativePropertyAssertion:
		return append(plain("it is not so that "), linkWords(a.NegativePropertyAssertion)...)
	case *reasonerv1.Statement_SameAs:
		return namesWords(Individual, a.SameAs, " are the same")
	case *reasonerv1.Statement_DifferentFrom:
		return namesWords(Individual, a.DifferentFrom, " are different")
	}
	return relationWords(st)
}

// relationWords says a statement about properties.
func relationWords(st *reasonerv1.Statement) []Word {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		var out []Word
		for i, r := range a.SubPropertyOf.GetChain() {
			if i > 0 {
				out = append(out, Word{Text: ", then "})
			}
			out = append(out, quoted(r)...)
		}
		return slices.Concat(out, plain(" means "), quoted(a.SubPropertyOf.GetSup()))
	case *reasonerv1.Statement_InverseOf:
		return slices.Concat(quoted(a.InverseOf.GetProperty()), plain(" is the opposite of "),
			quoted(a.InverseOf.GetInverse()))
	case *reasonerv1.Statement_Characteristic:
		return append(quoted(a.Characteristic.GetProperty()), characteristicWord(a.Characteristic.GetCharacteristic()))
	case *reasonerv1.Statement_Domain:
		return slices.Concat(plain("whatever "), link(a.Domain.GetProperty()), plain("something"),
			exprWords(a.Domain.GetDomain(), false))
	case *reasonerv1.Statement_Range:
		return slices.Concat(plain("whatever something "), link(a.Range.GetProperty()),
			exprWords(a.Range.GetRange(), false))
	case *reasonerv1.Statement_HasKey:
		out := append(plain("no two "), word(Class, a.HasKey.GetClass())...)
		out = append(out, Word{Text: " share"})
		for _, r := range a.HasKey.GetProperties() {
			out = append(append(out, Word{Text: " "}), quoted(r)...)
		}
		return out
	case *reasonerv1.Statement_DisjointProperties:
		return namesWords(Property, a.DisjointProperties, " never link the same two things")
	}
	return nil
}

// characteristicWord says a characteristic after the property.
func characteristicWord(c reasonerv1.Characteristic) Word {
	return Word{Text: map[reasonerv1.Characteristic]string{
		reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:         " can be followed step by step",
		reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:          " goes both ways",
		reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC:         " never goes both ways",
		reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE:        " never links a thing to itself",
		reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL:         " leads to one thing at most",
		reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL: " starts from one thing at most",
	}[c]}
}

// kindWord is the word kind of a term.
func kindWord(k reasonerv1.TermKind) WordKind {
	switch k {
	case reasonerv1.TermKind_TERM_KIND_CLASS:
		return Class
	case reasonerv1.TermKind_TERM_KIND_INDIVIDUAL:
		return Individual
	}
	return Property
}

// word is a sentence of one name.
func word(k WordKind, name string) []Word {
	return []Word{{Kind: k, Text: name}}
}

// quoted is a property named rather than used as a verb.
func quoted(r string) []Word {
	return []Word{{Text: `"`}, {Kind: Property, Text: r}, {Text: `"`}}
}

// everyIs says sub ⊑ sup.
func everyIs(sub, sup *reasonerv1.ClassExpr) []Word {
	return slices.Concat(plain("every "), exprWords(sub, true), exprWords(sup, false))
}

// linkWords says a link between two individuals or to a value.
func linkWords(p *reasonerv1.PropertyAssertion) []Word {
	out := append(word(Individual, p.GetSubject()), link(p.GetProperty())...)
	if l := p.GetLiteral(); l != nil {
		return append(out, Word{Text: `"` + l.GetLexical() + `"`})
	}
	return append(out, Word{Kind: Individual, Text: p.GetIndividual()})
}

// classesWords says something about a list of classes.
func classesWords(l *reasonerv1.ClassList, what string) []Word {
	var out []Word
	for i, e := range l.GetItems() {
		if i > 0 {
			out = append(out, Word{Text: " and "})
		}
		out = append(out, exprWords(e, true)...)
	}
	return append(out, Word{Text: what})
}

// namesWords says something about a list of names.
func namesWords(k WordKind, l *reasonerv1.Names, what string) []Word {
	var out []Word
	for i, s := range l.GetNames() {
		if i > 0 {
			out = append(out, Word{Text: " and "})
		}
		out = append(out, Word{Kind: k, Text: s})
	}
	return append(out, Word{Text: what})
}

// FactWords says a fact.
func FactWords(f Fact) []Word {
	switch f.Relation {
	case IsA:
		return everyIs(Named(f.Subject), Named(f.Object))
	case InstanceOf:
		return append(word(Individual, f.Subject), exprWords(Named(f.Object), false)...)
	case SameAs:
		return namesWords(Individual, &reasonerv1.Names{Names: []string{f.Subject, f.Object}}, " are the same")
	}
	if f.Every {
		return everyIs(Named(f.Subject), SomeExpr(f.Relation, Named(f.Object)))
	}
	return slices.Concat(word(Individual, f.Subject), link(f.Relation), word(Individual, f.Object))
}
