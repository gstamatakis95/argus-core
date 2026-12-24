// Consensus over independent readings of one corpus. A model backend answers the open extraction differently every time
// it is sampled, so one reading consolidated into a schema is one draw from a distribution of schemas. Discovery with
// such a backend makes K complete readings and merges them:
//
//  1. align the classes of different readings by label, type words and shared instances. The properties by the
//     (subject, object) pairs and values they were observed on, in either direction,
//  2. vote: an element is kept when a majority of the readings contain it,
//  3. decide label, parent, domain, range, datatype and cardinality by majority, with rule-based tie breaks that
//     do not depend on sampling counts.
//
// Alignment is extensional: the readings saw the same documents, so two properties that connect the same entity
// pairs are the same property whatever each reading called it. No model call is made here.

package extraction

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

const (
	clearShare = 0.6
	coverShare = 0.7
	noiseShare = 0.1
	// fewInstances is how many instances a class needs before what they are also called says something about it.
	fewInstances = 3
)

// vitem is one class of one reading.
type vitem struct {
	v int
	k string
}

// cmpV orders class items by reading, then key.
func cmpV(a, b vitem) int {
	if a.v != b.v {
		return cmp.Compare(a.v, b.v)
	}
	return cmp.Compare(a.k, b.k)
}

// pitem is one property of one reading.
type pitem struct {
	v, i int
}

// cmpP orders property items by reading, then position.
func cmpP(a, b pitem) int {
	if a.v != b.v {
		return cmp.Compare(a.v, b.v)
	}
	return cmp.Compare(a.i, b.i)
}

// pkey is a predicate key and whether it reads backwards.
type pkey struct {
	w   string
	inv bool
}

// cmpK orders predicate keys.
func cmpK(a, b pkey) int {
	if a.w != b.w {
		return cmp.Compare(a.w, b.w)
	}
	return cmp.Compare(b2i(a.inv), b2i(b.inv))
}

// jaccard is the Jaccard similarity of two sets.
func jaccard(a, b strset) float64 {
	u := len(a) + len(b) - a.inter(b)
	if u == 0 {
		return 0
	}
	return float64(a.inter(b)) / float64(u)
}

// clCand is a candidate alignment of two classes.
type clCand struct {
	score  float64
	ha, hb string
	a, b   vitem
}

// classGroups aligns the classes of the readings, at most one per reading in a group.
func classGroups(views []*Discovery) [][]vitem {
	var items []vitem
	for v, d := range views {
		for _, k := range basic.SortedKeys(d.cl) {
			items = append(items, vitem{v, k})
		}
	}
	g := newGroups[vitem]()
	g.perView, g.viewOf = true, func(it vitem) int { return it.v }
	cl := func(it vitem) *cluster { return views[it.v].cl[it.k] }
	words := map[vitem]strset{}
	for _, it := range items {
		g.add(it)
		w := strset{textutil.NormLabel(cl(it).label): true}
		for _, m := range cl(it).members {
			w[m] = true
		}
		words[it] = w
	}
	var cands []clCand
	for i, a := range items {
		for _, b := range items[i+1:] {
			if a.v == b.v {
				continue
			}
			if c, ok := classScore(cl(a), cl(b), words[a], words[b]); ok {
				cands = append(cands, clCand{score: c, ha: textutil.NormLabel(cl(a).label),
					hb: textutil.NormLabel(cl(b).label), a: a, b: b})
			}
		}
	}
	slices.SortFunc(cands, func(x, y clCand) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(x.ha, y.ha), cmp.Compare(x.hb, y.hb), cmpV(x.a, y.a),
			cmpV(x.b, y.b))
	})
	for _, c := range cands {
		g.union(c.a, c.b, false)
	}
	var out [][]vitem
	for _, m := range g.each() {
		ms := slices.Clone(m.keys)
		slices.SortFunc(ms, cmpV)
		out = append(out, ms)
	}
	return out
}

// classScore is how strongly two classes of different readings look like one.
func classScore(ca, cb *cluster, wa, wb strset) (float64, bool) {
	ha, hb := textutil.NormLabel(ca.label), textutil.NormLabel(cb.label)
	jac := jaccard(ca.inst, cb.inst)
	switch {
	case ca.bound != "" && ca.bound == cb.bound:
		return 4, true
	case ha == hb:
		return 3, true
	case wb[ha] || wa[hb]:
		return 2 + jac, true
	case wa.inter(wb) > 0:
		return 1 + jac, true
	case jac >= 0.5 && ca.inst.inter(cb.inst) >= 2:
		return jac, true
	}
	return 0, false
}

// merged is the consensus of K readings in the shape Discovery.Ops reads.
type merged struct {
	cl      map[string]*cluster
	clOrder []string
	parent  map[string]string
	props   []*prop
	surface map[string]*counter[string]
	report  map[string]any
}

// merger merges K readings.
type merger struct {
	views    []*Discovery
	k, need  int
	report   map[string]any
	groups   [][]vitem
	index    map[vitem]int
	why      map[int]string
	cl       map[string]*cluster
	clOrder  []string
	gid      map[vitem]string
	parent   map[string]string
	dom, rng map[pitem]string
	keys     map[pitem]map[pkey]bool
}

// add appends an entry to a list in the report.
func (m *merger) add(key string, entry map[string]any) {
	l, _ := m.report[key].([]any)
	m.report[key] = append(l, entry)
}

// mergeViews merges K readings (discoveries that have run their clustering) into one set of class clusters, parents
// and properties, need is the majority (0 for more than half).
func mergeViews(views []*Discovery, need int) merged {
	k := len(views)
	if need == 0 {
		need = k/2 + 1
	}
	m := &merger{views: views, k: k, need: need, cl: map[string]*cluster{}, gid: map[vitem]string{},
		parent: map[string]string{}, report: map[string]any{"views": k, "need": need, "classes_dropped": []any{},
			"properties_dropped": []any{}, "label_votes": []any{}}}
	m.groups = classGroups(views)
	m.index = map[vitem]int{}
	for gi, ms := range m.groups {
		for _, it := range ms {
			m.index[it] = gi
		}
	}
	m.reasons()
	m.keepClasses()
	m.ownAliases()
	m.parents()
	m.foldGeneric()
	m.nestContained()
	props := m.absorb(m.properties())
	surface := map[string]*counter[string]{}
	for _, d := range views {
		for e, c := range d.surface {
			if surface[e] == nil {
				surface[e] = newCounter[string]()
			}
			surface[e].update(c)
		}
	}
	m.summary(props)
	return merged{cl: m.cl, clOrder: m.clOrder, parent: m.parent, props: props, surface: surface, report: m.report}
}

// clusters are the clusters of a group's members.
func (m *merger) clusters(ms []vitem) []*cluster {
	out := make([]*cluster, len(ms))
	for i, it := range ms {
		out[i] = m.views[it.v].cl[it.k]
	}
	return out
}

// reasons decides which class groups are kept: a majority has them, or one is an existing class, or the
// sources define the term, or the readings only disagree on whether a word is a kind of its parent or another
// name for it, and then the distinction wins.
func (m *merger) reasons() {
	m.why = map[int]string{}
	for gi, ms := range m.groups {
		cs := m.clusters(ms)
		switch {
		case len(ms) >= m.need:
			m.why[gi] = "majority"
		case slices.ContainsFunc(cs, func(c *cluster) bool { return c.bound != "" }):
			m.why[gi] = "existing"
		case slices.ContainsFunc(cs, func(c *cluster) bool { return c.stated }):
			m.why[gi] = "defined in the sources"
		}
	}
	for gi, ms := range m.groups {
		if _, ok := m.why[gi]; !ok && m.kindOfParent(ms) {
			m.why[gi] = "kind of its parent in some readings, another name for it in the others"
		}
	}
}

// kindOfParent tells whether a group's readings agree on its parent group, which is kept, and every other
// reading has the group's word among the parent's own words.
func (m *merger) kindOfParent(ms []vitem) bool {
	heads := strset{}
	pgs := map[int]bool{}
	have := map[int]bool{}
	for _, it := range ms {
		heads[textutil.NormLabel(m.views[it.v].cl[it.k].label)] = true
		gi, ok := m.index[vitem{it.v, m.views[it.v].parent[it.k]}]
		if !ok {
			gi = -1
		}
		pgs[gi] = true
		have[it.v] = true
	}
	if len(pgs) != 1 {
		return false
	}
	var pg int
	for g := range pgs {
		pg = g
	}
	if _, ok := m.why[pg]; pg < 0 || !ok {
		return false
	}
	for u := range m.k {
		if have[u] {
			continue
		}
		found := false
		for _, it := range m.groups[pg] {
			if it.v == u && heads.inter(basic.SetOf(m.views[it.v].cl[it.k].members)) > 0 {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// instTotal is the number of instances the members of a group saw.
func (m *merger) instTotal(ms []vitem) int {
	n := 0
	for _, c := range m.clusters(ms) {
		n += len(c.inst)
	}
	return n
}

// keepClasses makes one consensus class of each kept group, the biggest first, each under the label most of
// its readings used that is not taken.
func (m *merger) keepClasses() {
	ranked := make([]int, len(m.groups))
	for i := range ranked {
		ranked[i] = i
	}
	slices.SortStableFunc(ranked, func(a, b int) int {
		return cmp.Or(cmp.Compare(len(m.groups[b]), len(m.groups[a])),
			cmp.Compare(m.instTotal(m.groups[b]), m.instTotal(m.groups[a])),
			slices.CompareFunc(m.groups[a], m.groups[b], cmpV))
	})
	taken := strset{}
	for _, gi := range ranked {
		m.keepClass(gi, taken)
	}
}

// keepClass makes the consensus class of one group, or records why it was dropped.
func (m *merger) keepClass(gi int, taken strset) {
	ms := m.groups[gi]
	cs := m.clusters(ms)
	heads, present := newCounter[string](), newCounter[string]()
	bound := ""
	for _, c := range cs {
		heads.add(textutil.NormLabel(c.label), 1)
		ws := basic.SetOf(c.members)
		ws[textutil.NormLabel(c.label)] = true
		for w := range ws {
			present.add(w, 1)
		}
		if bound == "" {
			bound = c.bound
		}
	}
	hs := slices.Clone(heads.keys)
	sort.Strings(hs)
	why, ok := m.why[gi]
	if !ok {
		m.add("classes_dropped", map[string]any{"labels": hs, "readings": len(ms)})
		return
	}
	if why != "majority" {
		m.add("classes_kept_below_majority", map[string]any{"label": hs[0], "readings": len(ms), "why": why})
	}
	word := m.freeWord(heads, present, taken)
	if word == "" {
		m.add("classes_dropped", map[string]any{"labels": hs, "readings": len(ms), "why": "label taken"})
		return
	}
	taken[word] = true
	if heads.size() > 1 {
		m.add("label_votes", map[string]any{"kind": "class", "chosen": word, "votes": heads.asMap()})
	}
	c := mergedCluster(cs, word, bound)
	c.readings = len(ms)
	m.cl[word] = c
	m.clOrder = append(m.clOrder, word)
	for _, it := range ms {
		m.gid[it] = word
	}
}

// freeWord is the label most readings used (then the most present, the shortest) that no class has taken.
func (m *merger) freeWord(heads, present *counter[string], taken strset) string {
	order := slices.Clone(heads.keys)
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return cmp.Or(cmp.Compare(heads.get(b), heads.get(a)), cmp.Compare(present.get(b), present.get(a)),
			cmp.Compare(len(strings.Fields(a)), len(strings.Fields(b))), cmp.Compare(a, b)) < 0
	})
	for _, w := range order {
		if !taken[w] {
			return w
		}
	}
	return ""
}

// mergedCluster joins the clusters of one group under a chosen word.
func mergedCluster(cs []*cluster, word, bound string) *cluster {
	var lead *cluster
	for _, c := range cs {
		if textutil.NormLabel(c.label) == word && c.stated {
			lead = c
			break
		}
	}
	for _, c := range cs {
		if lead == nil && textutil.NormLabel(c.label) == word {
			lead = c
		}
	}
	out := &cluster{key: word, head: word, label: lead.label, bound: bound, inst: strset{}, docs: strset{},
		definition: lead.definition, ev: lead.ev}
	members, aliases := strset{}, strset{}
	sum, n := 0.0, 0
	for _, c := range cs {
		for _, a := range append([]string{c.label}, c.aliases...) {
			if textutil.NormLabel(a) != word {
				aliases[a] = true
			}
		}
		members.union(basic.SetOf(c.members))
		out.inst.union(c.inst)
		out.docs.union(c.docs)
		if out.definition == "" && c.definition != "" {
			out.definition = c.definition
		}
		if c.hasParentConf {
			sum, n = sum+c.parentConf, n+1
		}
	}
	out.members, out.aliases = members.sorted(), aliases.sorted()
	if n > 0 {
		out.parentConf, out.hasParentConf = basic.Round(sum/float64(n), 3), true
	}
	return out
}

// ownAliases leaves each alias with one class: the label of another class wins over an alias, then the class
// more readings gave it to.
func (m *merger) ownAliases() {
	votes := map[string]*counter[string]{}
	for _, ms := range m.groups {
		for _, it := range ms {
			w, ok := m.gid[it]
			if !ok {
				continue
			}
			for _, a := range m.views[it.v].cl[it.k].aliases {
				na := textutil.NormLabel(a)
				if votes[na] == nil {
					votes[na] = newCounter[string]()
				}
				votes[na].add(w, 1)
			}
		}
	}
	for _, word := range m.clOrder {
		c := m.cl[word]
		var keep []string
		kept := strset{}
		for _, a := range c.aliases {
			na := textutil.NormLabel(a)
			owner := word
			if v := votes[na]; v != nil && v.size() > 0 {
				owner = byCountKey(v)
			}
			if _, isClass := m.cl[na]; !isClass && owner == word && !kept[na] {
				keep, kept[na] = append(keep, a), true
			}
		}
		c.aliases = keep
	}
}

// byCountKey is the most counted key, ties by key.
func byCountKey(c *counter[string]) string {
	ks := slices.Clone(c.keys)
	sort.Slice(ks, func(i, j int) bool {
		return cmp.Or(cmp.Compare(c.get(ks[j]), c.get(ks[i])), cmp.Compare(ks[i], ks[j])) < 0
	})
	return ks[0]
}

// ancGroups are the consensus classes above a class of one reading, nearest first.
func (m *merger) ancGroups(v int, c string) []string {
	var out []string
	seen := strset{c: true}
	for cur := m.views[v].parent[c]; cur != "" && !seen[cur]; cur = m.views[v].parent[cur] {
		seen[cur] = true
		if w, ok := m.gid[vitem{v, cur}]; ok {
			out = append(out, w)
		}
	}
	return out
}

// parents gives each class the direct parent most of the readings that have both classes gave it.
func (m *merger) parents() {
	direct := map[string]*counter[string]{}
	has := map[string]map[int]bool{}
	its := mapKeys(m.gid)
	slices.SortFunc(its, cmpV)
	for _, it := range its {
		w := m.gid[it]
		if has[w] == nil {
			has[w] = map[int]bool{}
		}
		has[w][it.v] = true
		for _, h := range m.ancGroups(it.v, it.k) {
			if h != w {
				if direct[w] == nil {
					direct[w] = newCounter[string]()
				}
				direct[w].add(h, 1)
				break
			}
		}
	}
	order := slices.Clone(m.clOrder)
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return cmp.Or(cmp.Compare(len(m.cl[b].inst), len(m.cl[a].inst)), cmp.Compare(a, b)) < 0
	})
	for _, w := range order {
		m.pickParent(w, direct[w], has)
	}
}

// pickParent sets the parent of a class with the largest share above one half that makes no cycle.
func (m *merger) pickParent(w string, direct *counter[string], has map[string]map[int]bool) {
	if direct == nil {
		return
	}
	share := map[string]float64{}
	var hs []string
	for _, h := range slices.Clone(direct.keys) {
		both := 0
		for v := range has[w] {
			if has[h][v] {
				both++
			}
		}
		share[h] = direct.get(h) / float64(both)
		if share[h] > 0.5 {
			hs = append(hs, h)
		}
	}
	sort.Slice(hs, func(i, j int) bool {
		a, b := hs[i], hs[j]
		return cmp.Or(cmp.Compare(share[b], share[a]), cmp.Compare(direct.get(b), direct.get(a)), cmp.Compare(a, b)) < 0
	})
	for _, h := range hs {
		if !m.cycle(w, h) {
			m.parent[w], m.cl[w].parent = h, h
			return
		}
	}
}

// mapKeys lists the keys of a map.
func mapKeys[K comparable, V any](mp map[K]V) []K {
	out := make([]K, 0, len(mp))
	for k := range mp {
		out = append(out, k)
	}
	return out
}

// cycle tells whether making par the parent of child closes a cycle.
func (m *merger) cycle(child, par string) bool {
	for cur := par; cur != ""; cur = m.parent[cur] {
		if cur == child {
			return true
		}
	}
	return false
}

// foldGeneric folds a generic class into the parent of the role classes that account for nearly all its
// instances in other readings ("person" beside "policyholder" and "agent"): it is another name for that parent.
func (m *merger) foldGeneric() {
	for _, w := range basic.SortedKeys(m.cl) {
		c, ok := m.cl[w]
		if !ok || c.bound != "" || len(c.inst) == 0 {
			continue
		}
		byParent := map[string][]string{}
		for _, h := range basic.SortedKeys(m.cl) {
			if p := m.parent[h]; h != w && p != "" && p != w && m.cl[h].inst.inter(c.inst) >= 2 {
				byParent[p] = append(byParent[p], h)
			}
		}
		for _, par := range basic.SortedKeys(byParent) {
			if m.fold(w, par, byParent[par]) {
				break
			}
		}
	}
}

// fold folds class w into par when par's children kids cover enough of its instances, true when it did.
func (m *merger) fold(w, par string, kids []string) bool {
	c := m.cl[w]
	covered := strset{}
	for _, h := range kids {
		covered.union(m.cl[h].inst.and(c.inst))
	}
	tgt, ok := m.cl[par]
	if !ok || len(kids) < 2 || float64(len(covered)) < coverShare*float64(len(c.inst)) || m.cycle(w, par) || par == w {
		return false
	}
	delete(m.cl, w)
	m.clOrder = slices.DeleteFunc(m.clOrder, func(k string) bool { return k == w })
	al := strset(basic.SetOf(tgt.aliases))
	al[c.label] = true
	al.union(basic.SetOf(c.aliases))
	delete(al, tgt.label)
	tgt.aliases = al.sorted()
	mem := strset(basic.SetOf(tgt.members))
	mem.union(basic.SetOf(c.members))
	tgt.members = mem.sorted()
	tgt.inst.union(c.inst)
	tgt.docs.union(c.docs)
	for it, word := range m.gid {
		if word == w {
			m.gid[it] = par
		}
	}
	for h, p := range m.parent {
		if p == w {
			m.parent[h], m.cl[h].parent = par, par
		}
	}
	delete(m.parent, w)
	var by []string
	for _, h := range kids {
		by = append(by, m.cl[h].label)
	}
	m.add("classes_folded", map[string]any{"label": c.label, "into": tgt.label, "covered_by": by})
	return true
}

// nestContained puts a class under the wider one that nearly all its instances also go by, such as "adjuster" under
// "person". When the two are unrelated, whoever is called both gets one of them by chance, and facts that need the
// other one are held back. A class that is in the ontology already keeps its place.
func (m *merger) nestContained() {
	for _, a := range basic.SortedKeys(m.cl) {
		b := m.container(a)
		if b == "" {
			continue
		}
		p := m.parent[a]
		if p != "" && m.parent[b] == "" {
			m.parent[b], m.cl[b].parent = p, p
		}
		m.parent[a], m.cl[a].parent = b, b
		m.add("classes_nested", map[string]any{"label": m.cl[a].label, "into": m.cl[b].label})
	}
}

// container is the smallest wider class that has nearly all instances of a class and fits between it and its parent,
// empty for none.
func (m *merger) container(a string) string {
	ia, best := m.cl[a].inst, ""
	if len(ia) < fewInstances || m.cl[a].bound != "" {
		return ""
	}
	for _, b := range basic.SortedKeys(m.cl) {
		ib := m.cl[b].inst
		if len(ib) <= len(ia) || float64(ia.inter(ib)) < coverShare*float64(len(ia)) || m.related(a, b) {
			continue
		}
		p := m.parent[a]
		if fits := p == "" || m.parent[b] == "" && !m.cycle(b, p) || m.parent[b] == p; !fits {
			continue
		}
		if best == "" || len(ib) < len(m.cl[best].inst) {
			best = b
		}
	}
	return best
}

// toGroup is the consensus class of a class of one reading, else of its nearest kept ancestor.
func (m *merger) toGroup(v int, c string) string {
	if c == "" {
		return ""
	}
	if w, ok := m.gid[vitem{v, c}]; ok && w != "" {
		return w
	}
	if a := m.ancGroups(v, c); len(a) > 0 {
		return a[0]
	}
	return ""
}

// chain is a consensus class and its ancestors.
func (m *merger) chain(x string) []string {
	out := []string{x}
	for cur := m.parent[x]; cur != "" && !slices.Contains(out, cur); cur = m.parent[cur] {
		out = append(out, cur)
	}
	return out
}

// related tells whether two consensus classes sit on one branch.
func (m *merger) related(a, b string) bool {
	return a != "" && b != "" && (slices.Contains(m.chain(b), a) || slices.Contains(m.chain(a), b))
}

// lca is the class that covers the types observed on one side of a property (types under a tenth are noise).
func (m *merger) lca(counts *counter[string]) string {
	total := counts.total()
	if total == 0 {
		return ""
	}
	var keep []string
	for _, c := range slices.Clone(counts.keys) {
		if counts.get(c)/total >= noiseShare {
			keep = append(keep, c)
		}
	}
	if len(keep) == 0 {
		return ""
	}
	sort.Slice(keep, func(i, j int) bool {
		return cmp.Or(cmp.Compare(counts.get(keep[j]), counts.get(keep[i])), cmp.Compare(keep[i], keep[j])) < 0
	})
	if counts.get(keep[0])/total >= clearShare {
		return keep[0]
	}
	return covering(keep, counts, m.chain)
}

// covering is the class that covers the most of what was observed, the closest one when several cover as much. Often
// that is a common parent of all. When a stray observation has none in common with the rest, it is outvoted.
func covering(seen []string, counts *counter[string], chain func(string) []string) string {
	sums := newCounter[string]()
	for _, c := range seen {
		for _, a := range chain(c) {
			sums.add(a, counts.get(c))
		}
	}
	best := ""
	for _, c := range sums.keys {
		closer := sums.get(c) == sums.get(best) && slices.Contains(chain(c), best)
		if best == "" || sums.get(c) > sums.get(best) || closer {
			best = c
		}
	}
	return best
}

// wording is, among the wordings used at least half as often as the most used one, the shortest.
func wording(fc *counter[string]) string {
	_, top, _ := fc.top()
	var cands []string
	for _, f := range slices.Clone(fc.keys) {
		if 2*fc.get(f) >= top {
			cands = append(cands, f)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		return cmp.Or(cmp.Compare(len(strings.Fields(a)), len(strings.Fields(b))), cmp.Compare(rlen(a), rlen(b)),
			cmp.Compare(a, b)) < 0
	})
	return cands[0]
}

// summary records the kept classes and properties in the report.
func (m *merger) summary(props []*prop) {
	classes := map[string]any{}
	for w, c := range m.cl {
		classes[w] = c.readings
	}
	m.report["classes"] = classes
	var ps []any
	for _, p := range props {
		r := nilIfBlank(p.rng)
		if p.rng == "" {
			r = nilIfBlank(p.datatype)
		}
		ps = append(ps, map[string]any{"label": p.label, "domain": nilIfBlank(p.domain), "range": r,
			"readings": p.readings})
	}
	m.report["properties"] = ps
}

// nilIfBlank maps the empty string to nil.
func nilIfBlank(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// consensus makes K independent readings of the same documents and merges them by majority vote. Each reading
// has its own extraction sample and its own sample of the consolidation passes, so the vote covers both sources
// of run-to-run variance.
func (d *Discovery) consensus(ctx context.Context, docIDs []string, o *registry.Ontology, vw Viewer, k int) error {
	subs := make([]*Discovery, k)
	all := make([][]*DocExtraction, k)
	for i := range k {
		s := newDiscovery(d.docs, d.reg, d.review, vw.ForView(i), d.p)
		s.embedder, s.rules = d.embedder, d.rules
		subs[i] = s
		dxs, err := d.Gather(ctx, s.backend, docIDs, o)
		if err != nil {
			return err
		}
		all[i] = dxs
	}
	parallel(k, k, func(i int) { subs[i].read(ctx, all[i], o, []int{i}) })
	for _, s := range subs {
		if s.err != nil {
			return s.err
		}
	}
	mg := mergeViews(subs, 0)
	d.cl, d.clOrder, d.parent, d.props, d.surface, d.report = mg.cl, mg.clOrder, mg.parent, mg.props, mg.surface,
		mg.report
	d.dxs = all[0]
	d.readings = subs
	return nil
}

// Readings are the independent readings the last run merged, none when it made a single one.
func (d *Discovery) Readings() []*Discovery { return d.readings }

// SchemaOfViews is the schema discovery proposes from these readings alone, on an empty ontology: saved readings
// replayed in other combinations show how stable the consensus is, without another model call.
func SchemaOfViews(views []*Discovery, p Params) *registry.Ontology {
	mg := mergeViews(views, 0)
	d := &Discovery{p: p, cl: mg.cl, clOrder: mg.clOrder, parent: mg.parent, props: mg.props, surface: mg.surface}
	o := registry.New()
	for _, it := range d.Ops(context.Background(), o) {
		_, _ = o.Apply(it.op, "agent")
	}
	return o
}
