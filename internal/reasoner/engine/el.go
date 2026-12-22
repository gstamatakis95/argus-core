// OWL 2 EL classification by completion rules (Baader, Brandt, Lutz 2005, the rule set ELK implements). For every
// concept C it computes S(C), the named and internal concepts that subsume C, and the links C ⊑ ∃r.D. Ranges are
// handled by giving each (filler, role) pair its own successor node that also carries the role's ranges.

package engine

import "slices"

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
