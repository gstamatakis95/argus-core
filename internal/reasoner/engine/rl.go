// OWL 2 RL forward chaining over individuals (the rule names are the ones in the OWL 2 Profiles document,
// section 4.3). Types are closed under the EL classification, so cax-sco needs no separate pass. Equality is kept
// by merging individuals: when sameAs is derived, the run restarts on canonical individuals, which reaches the
// same fixpoint as the eq-rep rules.

package engine

import (
	"slices"
	"strings"
)

type clash struct {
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
	clashes    []clash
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
		s.clashes = append(s.clashes, clash{kind: "different_literals",
			detail: "two different literal values where only one is allowed", premises: how.premises, src: how.src})
		return
	}
	if s.k.literal[a] && !s.isProbe(b) || s.k.literal[b] && !s.isProbe(a) {
		s.clashes = append(s.clashes, clash{kind: "literal_individual",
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
		s.clashes = append(s.clashes, clash{kind: "unsatisfiable_type", detail: "an individual is an instance of " +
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
	c := clash{kind: kind, detail: detail, premises: premises}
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
