// Package engine is the reasoner: OWL 2 EL classification of the class hierarchy (with existential
// restrictions, role hierarchies and role chains, so part-whole questions between classes have answers) and
// OWL 2 RL forward chaining over individuals. Every derived atom keeps the rule and premises that produced it,
// so any answer can be turned into a proof whose leaves are asserted statements.
//
// This file holds the symbol tables and the normalised axioms the rules run on.
package engine

import (
	"strconv"

	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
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
	n       uint32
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
