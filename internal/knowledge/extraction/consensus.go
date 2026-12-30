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
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
)

const (
	clearShare = 0.6
	coverShare = 0.7
	// rivalShare is the part of what was observed that other kinds may have before one kind no longer speaks for all.
	rivalShare = 0.2
	noiseShare = 0.1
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
	return cmp.Compare(basic.Bit(a.inv), basic.Bit(b.inv))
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
	props := m.link(m.absorb(m.properties()))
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
// instances in other readings ("person" beside "policyholder" and "agent"): it is another name for that parent. A class
// whose definition names that parent is a kind of it and stays.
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
	if ok && genus(c.definition, []ConceptCard{{Label: tgt.label}}) == 0 {
		return false
	}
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

// lca is the class that covers the types observed on one side of a property (types under a tenth are noise). A class
// with a clear share stands for all, unless other kinds have a fair part: a vaguer word for the same class is no rival.
// With family, less of it is enough when those kinds are kin of the common one.
func (m *merger) lca(counts *counter[string], family bool) string {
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
	rivals, kin := m.rivals(counts, keep[0])
	if counts.get(keep[0])/total >= clearShare && rivals/total <= rivalShare && (!family || kin/total < noiseShare) {
		return keep[0]
	}
	return covering(keep, counts, m.chain)
}

// rivals counts what was observed of other kinds than a class and those above and below it, and how much of that is
// kin: kinds that share a parent with the class. A stranger is often a slip, but kin says that the property is one of
// the family, as when outages, bugs and requests all affect a feature.
func (m *merger) rivals(counts *counter[string], class string) (all, kin float64) {
	above := m.chain(class)
	for _, c := range slices.Clone(counts.keys) {
		if m.related(class, c) {
			continue
		}
		all += counts.get(c)
		if slices.ContainsFunc(m.chain(c), func(a string) bool { return slices.Contains(above, a) }) {
			kin += counts.get(c)
		}
	}
	return all, kin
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
		return cmp.Or(cmp.Compare(len(strings.Fields(a)), len(strings.Fields(b))),
			cmp.Compare(utf8.RuneCountInString(a), utf8.RuneCountInString(b)),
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
		r := basic.NilIfBlank(p.rng)
		if p.rng == "" {
			r = basic.NilIfBlank(p.datatype)
		}
		ps = append(ps, map[string]any{"label": p.label, "domain": basic.NilIfBlank(p.domain), "range": r,
			"readings": p.readings})
	}
	m.report["properties"] = ps
}

// consensus makes K independent readings of the same documents and merges them by majority vote. Each reading
// has its own extraction sample and its own sample of the consolidation passes, so the vote covers both sources
// of run-to-run variance. The readings do not wait for each other, and the first one that fails ends the others.
func (d *Discovery) consensus(ctx context.Context, docIDs []string, o *registry.Ontology, vw Viewer, k int) error {
	subs := make([]*Discovery, k)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	parallel(k, k, func(i int) {
		s := newDiscovery(d.docs, d.reg, d.review, vw.ForView(i), d.p)
		s.embedder, s.rules = d.embedder, d.rules
		subs[i] = s
		dxs, err := d.Gather(ctx, s.backend, docIDs, o)
		if err == nil {
			s.read(ctx, dxs, o, []int{i})
			err = s.err
		}
		if err != nil {
			stop(err)
		}
	})
	if err := context.Cause(ctx); err != nil {
		return err
	}
	mg := mergeViews(subs, 0)
	d.cl, d.clOrder, d.parent, d.props, d.surface, d.report = mg.cl, mg.clOrder, mg.parent, mg.props, mg.surface,
		mg.report
	d.dxs = subs[0].dxs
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

// Consensus of properties: aligned by the pairs and values they were observed on (in either direction), kept by
// majority, labelled and oriented by the pooled wordings of all readings, typed by the classes their subjects and
// objects were seen with. A literal column that is a relation in other readings is folded into the relation.

// prCand is a candidate alignment of two properties.
type prCand struct {
	score  float64
	la, lb string
	a, b   pitem
	flip   bool
}

// pr is a property of one reading.
func (m *merger) pr(it pitem) *prop {
	return m.views[it.v].props[it.i]
}

// propKeys are the predicate keys of a property's label and aliases, with their direction.
func propKeys(p *prop) map[pkey]bool {
	out := map[pkey]bool{}
	for _, x := range append([]string{p.label}, p.aliases...) {
		out[pkey{knowledge.PredKey(trimTilde(x)), strings.HasPrefix(x, "~")}] = true
	}
	return out
}

// pairSet is the set of a property's pairs, flipped when asked.
func pairSet(p *prop, flip bool) map[pair]bool {
	out := map[pair]bool{}
	for k := range p.pairs {
		if flip {
			k = pair{k[1], k[0]}
		}
		out[k] = true
	}
	return out
}

// propGroups aligns the properties of the readings.
func (m *merger) propGroups() (*groups[pitem], []pitem) {
	var items []pitem
	for v, d := range m.views {
		for i := range d.props {
			items = append(items, pitem{v, i})
		}
	}
	m.dom, m.rng, m.keys = map[pitem]string{}, map[pitem]string{}, map[pitem]map[pkey]bool{}
	g := newGroups[pitem]()
	g.perView, g.viewOf = true, func(it pitem) int { return it.v }
	for _, it := range items {
		p := m.pr(it)
		m.dom[it] = m.toGroup(it.v, p.domain)
		if p.kind == "object" {
			m.rng[it] = m.toGroup(it.v, p.rng)
		}
		m.keys[it] = propKeys(p)
		g.add(it)
	}
	var cands []prCand
	for i, a := range items {
		for _, b := range items[i+1:] {
			if a.v == b.v || m.pr(a).kind != m.pr(b).kind {
				continue
			}
			if s, flip, ok := m.propScore(a, b); ok {
				cands = append(cands, prCand{score: s, la: m.pr(a).label, lb: m.pr(b).label, a: a, b: b, flip: flip})
			}
		}
	}
	slices.SortFunc(cands, func(x, y prCand) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(x.la, y.la), cmp.Compare(x.lb, y.lb), cmpP(x.a, y.a),
			cmpP(x.b, y.b), cmp.Compare(basic.Bit(x.flip), basic.Bit(y.flip)))
	})
	for _, c := range cands {
		g.union(c.a, c.b, c.flip)
	}
	return g, items
}

// propScore is the best alignment score of two properties and its direction.
func (m *merger) propScore(a, b pitem) (float64, bool, bool) {
	pa := m.pr(a)
	flips := []bool{false}
	if pa.kind == "object" {
		flips = append(flips, true)
	}
	best, bestFlip, found := 0.0, false, false
	for _, flip := range flips {
		if s, ok := m.scoreDir(a, b, flip); ok && (!found || s > best) {
			best, bestFlip, found = s, flip, true
		}
	}
	return best, bestFlip, found
}

// scoreDir scores two properties read in one direction.
func (m *merger) scoreDir(a, b pitem, flip bool) (float64, bool) {
	pa, pb := m.pr(a), m.pr(b)
	sa, qb := pairSet(pa, false), pairSet(pb, flip)
	inter, ov := overlap(sa, qb)
	same, shared := m.labelsAgree(a, b, flip)
	typed := m.typesAgree(a, b, flip, pa.kind == "data")
	switch {
	case pa.bound != "" && pa.bound == pb.bound:
		return 4, true
	case inter >= 2 && ov >= 0.5 && (shared || typed):
		return 2 + ov + same, true
	case shared && typed && (pa.kind == "object" || inter >= 1 || len(sa) == 0 || len(qb) == 0):
		return 1 + ov + same, true
	}
	return 0, false
}

// typesAgree tells whether two properties have related domains and, unless data, related ranges, with b read
// in direction flip.
func (m *merger) typesAgree(a, b pitem, flip, data bool) bool {
	db, rb := m.dom[b], m.rng[b]
	if flip {
		db, rb = m.rng[b], m.dom[b]
	}
	return m.related(m.dom[a], db) && (data || m.related(m.rng[a], rb))
}

// overlap counts the pairs two properties share and their share of the smaller set.
func overlap(sa, qb map[pair]bool) (int, float64) {
	inter := 0
	for k := range sa {
		if qb[k] {
			inter++
		}
	}
	if len(sa) == 0 || len(qb) == 0 {
		return inter, 0
	}
	return inter, float64(inter) / float64(min(len(sa), len(qb)))
}

// labelsAgree tells (as 1 or 0) whether each of two properties has the other's label among its wordings, and
// whether they share any wording, with b read in direction flip.
func (m *merger) labelsAgree(a, b pitem, flip bool) (float64, bool) {
	kb := map[pkey]bool{}
	for k := range m.keys[b] {
		kb[pkey{k.w, k.inv != flip}] = true
	}
	same := 0.0
	if kb[pkey{knowledge.PredKey(m.pr(a).label), false}] && m.keys[a][pkey{knowledge.PredKey(m.pr(b).label), flip}] {
		same = 1
	}
	shared := false
	for k := range m.keys[a] {
		shared = shared || kb[k]
	}
	return same, shared
}

// pgroup is one aligned group of properties: its members, sorted, with their orientation.
type pgroup struct {
	ms   []pitem
	flip map[pitem]bool
}

// properties makes one consensus property of each group a majority of readings has.
func (m *merger) properties() []*prop {
	g, _ := m.propGroups()
	var gs []pgroup
	for _, mem := range g.each() {
		ms := slices.Clone(mem.keys)
		slices.SortFunc(ms, cmpP)
		gs = append(gs, pgroup{ms: ms, flip: mem.flip})
	}
	nPairs := func(ms []pitem) int {
		n := 0
		for _, it := range ms {
			n += len(m.pr(it).pairs)
		}
		return n
	}
	slices.SortStableFunc(gs, func(x, y pgroup) int {
		return cmp.Or(cmp.Compare(len(y.ms), len(x.ms)), cmp.Compare(nPairs(y.ms), nPairs(x.ms)),
			slices.CompareFunc(x.ms, y.ms, cmpP))
	})
	classWords := strset{}
	for _, c := range m.cl {
		for _, w := range append(append([]string{c.label}, c.aliases...), c.members...) {
			classWords[knowledge.PredKey(w)] = true
		}
	}
	used := map[[3]string]bool{}
	var out []*prop
	for _, pg := range gs {
		if p := m.property(pg, classWords, used); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// labelsOf lists the distinct labels of a group's members, sorted.
func (m *merger) labelsOf(ms []pitem) []string {
	s := strset{}
	for _, it := range ms {
		s[m.pr(it).label] = true
	}
	return s.sorted()
}

// pooled are the wordings of a group's members pooled by (wording, direction), with the uses outside table
// headers.
type pooled struct {
	forms    map[pkey]*counter[string]
	order    []pkey
	sentence map[pkey]float64
	total    map[pkey]float64
}

// pool pools the wordings of a group's members.
func (m *merger) pool(pg pgroup) *pooled {
	pl := &pooled{forms: map[pkey]*counter[string]{}, sentence: map[pkey]float64{}, total: map[pkey]float64{}}
	for _, it := range pg.ms {
		p := m.pr(it)
		for _, mm := range basic.SortedKeys(p.forms) {
			fc := p.forms[mm]
			base, _, _ := strings.Cut(mm, "#")
			kf := pkey{strings.SplitN(base, "@", 2)[0], p.flip[mm] != pg.flip[it]}
			if pl.forms[kf] == nil {
				pl.forms[kf] = newCounter[string]()
				pl.order = append(pl.order, kf)
			}
			pl.forms[kf].update(fc)
			pl.total[kf] += fc.total()
			if !strings.Contains(base, "@") {
				pl.sentence[kf] += fc.total()
			}
		}
	}
	return pl
}

// wordingOrder lists the pooled wordings to try for a label: in the direction most uses read, sentence wordings
// first, class names last, the shortest of the frequent ones first, then the rest by use.
func (pl *pooled) wordingOrder(classWords strset) []pkey {
	mass := map[bool]float64{}
	for _, kf := range pl.order {
		mass[kf.inv] += pl.total[kf]
	}
	way := mass[true] > mass[false]
	pick := func(ok func(pkey) bool) []pkey {
		var out []pkey
		for _, kf := range pl.order {
			if ok(kf) {
				out = append(out, kf)
			}
		}
		return out
	}
	worded := pick(func(kf pkey) bool { return pl.sentence[kf] >= 2 && kf.inv == way })
	if len(worded) == 0 {
		worded = pick(func(kf pkey) bool { return kf.inv == way })
	}
	if len(worded) == 0 {
		worded = slices.Clone(pl.order)
	}
	if nc := slices.DeleteFunc(slices.Clone(worded), func(kf pkey) bool { return classWords[kf.w] }); len(nc) > 0 {
		worded = nc
	}
	top := 0.0
	for _, kf := range worded {
		top = max(top, pl.total[kf])
	}
	var order []pkey
	for _, kf := range worded {
		if 2*pl.total[kf] >= top {
			order = append(order, kf)
		}
	}
	slices.SortFunc(order, func(a, b pkey) int {
		return cmp.Or(cmp.Compare(len(strings.Fields(a.w)), len(strings.Fields(b.w))),
			cmp.Compare(utf8.RuneCountInString(a.w), utf8.RuneCountInString(b.w)), cmpK(a, b))
	})
	rest := slices.DeleteFunc(slices.Clone(pl.order), func(kf pkey) bool { return slices.Contains(order, kf) })
	slices.SortFunc(rest, func(a, b pkey) int { return cmp.Or(cmp.Compare(pl.total[b], pl.total[a]), cmpK(a, b)) })
	return append(order, rest...)
}

// chosen is the label, direction and signature picked for a consensus property.
type chosen struct {
	kf     pkey
	fl     map[pitem]bool
	d, r   string
	label  string
	sd, so *counter[string]
}

// sides counts the consensus classes seen on the subject and object side when members read in direction fl.
func (m *merger) sides(ms []pitem, fl map[pitem]bool) (*counter[string], *counter[string]) {
	sd, so := newCounter[string](), newCounter[string]()
	for _, it := range ms {
		p := m.pr(it)
		cs, co := p.sigS, p.sigO
		if fl[it] {
			cs, co = p.sigO, p.sigS
		}
		for _, c := range cs.keys {
			if g := m.toGroup(it.v, c); g != "" {
				sd.add(g, cs.get(c))
			}
		}
		for _, c := range co.keys {
			if g := m.toGroup(it.v, c); g != "" {
				so.add(g, co.get(c))
			}
		}
	}
	return sd, so
}

// oriented are the pairs of things that members state when they read in direction fl, each with the readings it is in.
func (m *merger) oriented(ms []pitem, fl map[pitem]bool) map[pair]map[int]bool {
	out := map[pair]map[int]bool{}
	for _, it := range ms {
		for p := range m.pr(it).pairs {
			q := orient(p, fl[it])
			if out[q] == nil {
				out[q] = map[int]bool{}
			}
			out[q][it.v] = true
		}
	}
	return out
}

// wider is a class above the one chosen for a side of a property, when a fair part of the pairs has a thing there that
// is of the class above and in no reading of the chosen one: "impacts" ends at a feature when incidents hit
// integrations and also a feature that is none. A thing that some reading puts into the chosen class only has a vaguer
// word in the others, and does not count. A pair weighs as many times as readings state it, and one that a single
// reading states is often misread and is left out.
func (m *merger) wider(class string, said map[pair]map[int]bool, side int) string {
	if class == "" {
		return ""
	}
	inside := m.under(class)
	for _, above := range m.chain(class)[1:] {
		pairs, plain, all := 0, 0, 0
		for p, by := range said {
			in, up := inside[p[side]], m.cl[above].inst[p[side]]
			if len(by) < 2 || (!in && !up) {
				continue
			}
			all += len(by)
			if !in {
				pairs++
				plain += len(by)
			}
		}
		if pairs >= 2 && float64(plain) >= rivalShare*float64(all) {
			return above
		}
	}
	return class
}

// under are the things of a class and of the classes below it.
func (m *merger) under(class string) strset {
	out := strset{}
	for w, c := range m.cl {
		if slices.Contains(m.chain(w), class) {
			out.union(c.inst)
		}
	}
	return out
}

// choose picks the first wording whose direction gives a typed signature no other property has taken.
func (m *merger) choose(pg pgroup, pl *pooled, order []pkey, used map[[3]string]bool) *chosen {
	kind := m.pr(pg.ms[0]).kind
	for _, kf := range order {
		fl := map[pitem]bool{}
		for _, it := range pg.ms {
			fl[it] = pg.flip[it] != kf.inv
		}
		sd, so := m.sides(pg.ms, fl)
		d, r := m.lca(sd, kind == "object"), ""
		if kind == "object" {
			said := m.oriented(pg.ms, fl)
			d, r = m.wider(d, said, 0), m.wider(m.lca(so, true), said, 1)
		}
		if d == "" || (kind == "object" && r == "") {
			continue
		}
		label := wording(pl.forms[kf])
		sig := [3]string{kind, d, textutil.NormLabel(label)}
		if used[sig] {
			continue
		}
		used[sig] = true
		return &chosen{kf: kf, fl: fl, d: d, r: r, label: label, sd: sd, so: so}
	}
	return nil
}

// property makes the consensus property of one group, nil when it is voted out.
func (m *merger) property(pg pgroup, classWords strset, used map[[3]string]bool) *prop {
	ms := pg.ms
	var boundM *pitem
	for i := range ms {
		if m.pr(ms[i]).bound != "" {
			boundM = &ms[i]
			break
		}
	}
	if len(ms) < m.need && boundM == nil {
		doms := strset{}
		for _, it := range ms {
			doms[keyText(m.dom[it])] = true
		}
		m.add("properties_dropped", map[string]any{"labels": m.labelsOf(ms), "readings": len(ms),
			"domain": doms.sorted()})
		return nil
	}
	pl := m.pool(pg)
	ch := m.choose(pg, pl, pl.wordingOrder(classWords), used)
	if ch == nil {
		m.add("properties_dropped", map[string]any{"labels": m.labelsOf(ms), "readings": len(ms),
			"why": "no typed label free"})
		return nil
	}
	m.vote(pg, pl, ch)
	return m.build(pg, ch, boundM)
}

// keyText is a class key, None when there is none.
func keyText(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

// tilde writes a predicate key with its direction.
func tilde(k pkey) string {
	if k.inv {
		return "~" + k.w
	}
	return k.w
}

// vote records how the readings voted on a property when they disagreed.
func (m *merger) vote(pg pgroup, pl *pooled, ch *chosen) {
	votes := newCounter[string]()
	dv, rv := newCounter[string](), newCounter[string]()
	for _, it := range pg.ms {
		votes.add(tilde(pkey{knowledge.PredKey(m.pr(it).label), pg.flip[it]}), 1)
		d, r := m.dom[it], m.rng[it]
		if ch.fl[it] {
			d, r = r, d
		}
		dv.add(keyText(d), 1)
		rv.add(keyText(r), 1)
	}
	if votes.size() <= 1 && dv.size() <= 1 && rv.size() <= 1 {
		return
	}
	top := slices.Clone(pl.order)
	slices.SortStableFunc(top, func(a, b pkey) int { return cmp.Compare(pl.total[b], pl.total[a]) })
	pooledVotes := map[string]int{}
	for _, kf := range top[:min(6, len(top))] {
		pooledVotes[tilde(kf)] = int(pl.total[kf])
	}
	m.add("label_votes", map[string]any{"kind": "property", "chosen": ch.label, "domain_chosen": ch.d,
		"range_chosen": basic.NilIfBlank(ch.r), "labels": votes.asMap(), "pooled": pooledVotes,
		"types": []any{ch.sd.asMap(), ch.so.asMap()}, "domain": dv.asMap(), "range": rv.asMap()})
}

// build assembles the consensus property from its members read in the chosen direction.
func (m *merger) build(pg pgroup, ch *chosen, boundM *pitem) *prop {
	ms := pg.ms
	lead := m.pr(ms[0])
	for _, it := range ms {
		if !ch.fl[it] {
			lead = m.pr(it)
			break
		}
	}
	out := &prop{kind: lead.kind, label: ch.label, pairs: map[pair]strset{}, pairVotes: newCounter[pair](),
		docs: strset{}, ev: lead.ev, definition: lead.definition, domain: ch.d, rng: ch.r, readings: len(ms)}
	seen := map[pkey]bool{{knowledge.PredKey(ch.label), false}: true}
	al := []string{}
	ones := 0
	for _, it := range ms {
		p := m.pr(it)
		for _, k := range p.pairKeys {
			key := k
			if ch.fl[it] {
				key = pair{k[1], k[0]}
			}
			out.addPair(key, p.pairs[k])
			out.pairVotes.add(key, 1)
		}
		for _, a := range append([]string{p.label}, p.aliases...) {
			inv := strings.HasPrefix(a, "~") != ch.fl[it]
			ak := pkey{knowledge.PredKey(trimTilde(a)), inv}
			if ak.w != "" && !seen[ak] {
				seen[ak] = true
				al = append(al, tilde(pkey{trimTilde(a), inv}))
			}
		}
		out.docs.union(p.docs)
		if p.cardinality == "one" {
			ones++
		}
	}
	sort.Strings(al)
	out.aliases = al
	maj := max(m.need, len(ms)/2+1)
	out.cardinality = "many"
	if ones >= maj {
		out.cardinality = "one"
	}
	if boundM != nil {
		out.bound, out.boundInv = m.pr(*boundM).bound, m.pr(*boundM).boundInv != ch.fl[*boundM]
	}
	if out.kind == "data" {
		m.dataType(out, ms, maj)
	}
	return out
}

// dataType sets a consensus attribute's datatype, enum values (the values a majority of readings saw) and key.
func (m *merger) dataType(out *prop, ms []pitem, maj int) {
	dts := newCounter[string]()
	keys := 0
	for _, it := range ms {
		dts.plus(m.pr(it).dtypes)
		if m.pr(it).isKey {
			keys++
		}
	}
	dt := "string"
	if dts.size() > 0 {
		dt = byCountKey(dts)
	}
	var vals []string
	for _, k := range out.pairVotes.keys {
		if out.pairVotes.get(k) >= float64(min(m.need, len(ms))) {
			vals = append(vals, k[1])
		}
	}
	distinct := basic.SortedKeys(basic.SetOf(vals))
	out.enumValues = []string{}
	if (dt == "string" || dt == "enum") && len(vals) > 0 && len(distinct) <= 8 && len(vals) >= 2*len(distinct) {
		dt, out.enumValues = "enum", distinct
	} else if dt == "enum" {
		dt = "string"
	}
	out.datatype = dt
	out.isKey = keys >= maj
}

// absorb folds a literal column into the relation with the same pairs ("plan" as text beside "subscribes to" a
// plan): a table column read as a literal in some readings and as an entity in others.
func (m *merger) absorb(props []*prop) []*prop {
	var out []*prop
	for _, dp := range props {
		if dp.kind != "data" || (dp.datatype != "string" && dp.datatype != "enum") || dp.bound != "" {
			out = append(out, dp)
			continue
		}
		best := m.relationOf(dp, props)
		if best == nil {
			out = append(out, dp)
			continue
		}
		fold(dp, best)
		m.add("properties_dropped", map[string]any{"labels": []string{dp.label}, "readings": dp.readings,
			"why": fmt.Sprintf("same pairs as relation %s", basic.Quote(best.label))})
	}
	return out
}

// relationOf is the relation whose pairs cover at least half of a literal column's (subject, named value) pairs,
// the one with most in common, nil when none does.
func (m *merger) relationOf(dp *prop, props []*prop) *prop {
	named := map[pair]bool{}
	for k := range dp.pairs {
		named[pair{k[0], textutil.EntityKey(k[1])}] = true
	}
	var best *prop
	bestN := 0
	for _, op := range props {
		if op.kind != "object" || !m.related(dp.domain, op.domain) {
			continue
		}
		inter := 0
		for k := range named {
			if _, ok := op.pairs[k]; ok {
				inter++
			}
		}
		if inter >= 2 && 2*inter >= len(named) && (best == nil || inter > bestN) {
			best, bestN = op, inter
		}
	}
	return best
}

// fold adds a literal column's wordings to the relation it is folded into.
func fold(dp, rel *prop) {
	have := strset{}
	for _, a := range append([]string{rel.label}, rel.aliases...) {
		have[knowledge.PredKey(trimTilde(a))] = true
	}
	for _, a := range append([]string{dp.label}, dp.aliases...) {
		if !strings.HasPrefix(a, "~") && !have[knowledge.PredKey(a)] {
			rel.aliases = append(rel.aliases, a)
		}
	}
	sort.Strings(rel.aliases)
}

// link turns a literal column whose values are the names of one class into a relation to that class, such as "office"
// of an adjuster when the offices are things of their own. A column between two classes that are linked already stays
// as it is.
func (m *merger) link(props []*prop) []*prop {
	for _, p := range props {
		if p.kind != "data" || (p.datatype != "string" && p.datatype != "enum") || p.bound != "" {
			continue
		}
		rng := m.namedClass(p)
		joined := slices.ContainsFunc(props, func(o *prop) bool {
			return o.kind == "object" && (m.related(p.domain, o.domain) && m.related(rng, o.rng) ||
				m.related(p.domain, o.rng) && m.related(rng, o.domain))
		})
		if rng == "" || joined {
			continue
		}
		p.kind, p.rng, p.datatype, p.enumValues, p.isKey = "object", rng, "", nil, false
		pairs, keys, votes := p.pairs, p.pairKeys, p.pairVotes
		p.pairs, p.pairKeys, p.pairVotes = map[pair]strset{}, nil, newCounter[pair]()
		for _, k := range keys {
			named := pair{k[0], textutil.EntityKey(k[1])}
			p.addPair(named, pairs[k])
			p.pairVotes.add(named, votes.get(k))
		}
		m.add("attributes_linked", map[string]any{"label": p.label, "to": m.cl[rng].label})
	}
	return props
}

// namedClass is the smallest class, outside the column's own branch, that has nearly all values of a literal column
// among its instances, empty for none or for a column with fewer than two different values.
func (m *merger) namedClass(p *prop) string {
	values := strset{}
	for k := range p.pairs {
		values[textutil.EntityKey(k[1])] = true
	}
	best := ""
	for _, w := range basic.SortedKeys(m.cl) {
		in := m.cl[w].inst
		if len(values) < 2 || float64(in.inter(values)) < coverShare*float64(len(values)) || m.related(w, p.domain) {
			continue
		}
		if best == "" || len(in) < len(m.cl[best].inst) {
			best = w
		}
	}
	return best
}

// Collections with a fixed order: a counter that remembers insertion order (most_common breaks ties by it), sets with
// sorted views, and the union-find with an orientation bit per member that discovery and consensus merge with. Results
// depend on these orders, so they are kept exactly.

// counter is an insertion-ordered Counter.
type counter[K comparable] struct {
	keys []K
	n    map[K]float64
}

// newCounter makes an empty counter.
func newCounter[K comparable]() *counter[K] {
	return &counter[K]{n: map[K]float64{}}
}

// add adds to a key's count, inserting it when new (also with zero, as c[k] += 0 does).
func (c *counter[K]) add(k K, v float64) {
	if _, ok := c.n[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.n[k] += v
}

// setDefault inserts a key with zero when it is not there.
func (c *counter[K]) setDefault(k K) {
	c.add(k, 0)
}

// get is a key's count, zero when absent.
func (c *counter[K]) get(k K) float64 {
	if c == nil {
		return 0
	}
	return c.n[k]
}

// size is the number of keys.
func (c *counter[K]) size() int {
	if c == nil {
		return 0
	}
	return len(c.keys)
}

// total is the sum of the counts.
func (c *counter[K]) total() float64 {
	t := 0.0
	if c == nil {
		return t
	}
	for _, k := range c.keys {
		t += c.n[k]
	}
	return t
}

// top is most_common(1): the first key with the highest count, false when empty.
func (c *counter[K]) top() (K, float64, bool) {
	var best K
	if c.size() == 0 {
		return best, 0, false
	}
	bv := 0.0
	for i, k := range c.keys {
		if i == 0 || c.n[k] > bv {
			best, bv = k, c.n[k]
		}
	}
	return best, bv, true
}

// plus adds the counts of another counter, and keeps the positive ones only.
func (c *counter[K]) plus(o *counter[K]) {
	if o == nil {
		return
	}
	for _, k := range o.keys {
		c.add(k, o.n[k])
	}
	var keep []K
	for _, k := range c.keys {
		if c.n[k] > 0 {
			keep = append(keep, k)
		} else {
			delete(c.n, k)
		}
	}
	c.keys = keep
}

// update adds every count of o, keeping zeros (Counter.update).
func (c *counter[K]) update(o *counter[K]) {
	if o == nil {
		return
	}
	for _, k := range o.keys {
		c.add(k, o.n[k])
	}
}

// asMap is the counts as whole numbers, for a report.
func (c *counter[K]) asMap() map[K]int {
	out := map[K]int{}
	for _, k := range c.keys {
		out[k] = int(c.n[k])
	}
	return out
}

// clone copies a counter.
func (c *counter[K]) clone() *counter[K] {
	out := newCounter[K]()
	if c != nil {
		out.update(c)
	}
	return out
}

// strset is a set of strings.
type strset map[string]bool

// sorted lists the set in order.
func (s strset) sorted() []string {
	return basic.SortedKeys(s)
}

// union adds every member of o.
func (s strset) union(o strset) {
	for k := range o {
		s[k] = true
	}
}

// inter counts the members both sets have.
func (s strset) inter(o strset) int {
	n := 0
	for k := range s {
		if o[k] {
			n++
		}
	}
	return n
}

// and is the intersection of two sets.
func (s strset) and(o strset) strset {
	out := strset{}
	for k := range s {
		if o[k] {
			out[k] = true
		}
	}
	return out
}

// subset tells whether every member of s is in o.
func (s strset) subset(o strset) bool {
	for k := range s {
		if !o[k] {
			return false
		}
	}
	return true
}

// members is one group of a union-find: members in insertion order, each with its orientation.
type members[K comparable] struct {
	keys []K
	flip map[K]bool
}

// groups is a union-find with an orientation bit per member, so inverse predicates can be merged. With perView
// set, a group never holds two members of one reading.
type groups[K comparable] struct {
	root    map[K]K
	order   []K
	mem     map[K]*members[K]
	viewOf  func(K) int
	perView bool
}

// newGroups makes an empty union-find.
func newGroups[K comparable]() *groups[K] {
	return &groups[K]{root: map[K]K{}, mem: map[K]*members[K]{}}
}

// add adds a key as its own group, unless it is there.
func (g *groups[K]) add(k K) {
	if _, ok := g.root[k]; ok {
		return
	}
	g.root[k] = k
	g.order = append(g.order, k)
	g.mem[k] = &members[K]{keys: []K{k}, flip: map[K]bool{k: false}}
}

// same tells whether two keys are in one group.
func (g *groups[K]) same(a, b K) bool {
	return g.root[a] == g.root[b]
}

// union joins the groups of a and b, flip says b reads in the other direction. False when nothing changed.
func (g *groups[K]) union(a, b K, flip bool) bool {
	ra, rb := g.root[a], g.root[b]
	if ra == rb {
		return false
	}
	ma, mb := g.mem[ra], g.mem[rb]
	if g.perView && g.sharesView(ma, mb) {
		return false
	}
	rel := ma.flip[a] != mb.flip[b] != flip
	for _, m := range mb.keys {
		ma.keys = append(ma.keys, m)
		ma.flip[m] = mb.flip[m] != rel
		g.root[m] = ra
	}
	delete(g.mem, rb)
	g.order = slices.DeleteFunc(g.order, func(k K) bool { return k == rb })
	return true
}

// sharesView tells whether two groups hold members of one reading.
func (g *groups[K]) sharesView(a, b *members[K]) bool {
	seen := map[int]bool{}
	for _, k := range a.keys {
		seen[g.viewOf(k)] = true
	}
	for _, k := range b.keys {
		if seen[g.viewOf(k)] {
			return true
		}
	}
	return false
}

// each lists the groups in insertion order of their roots.
func (g *groups[K]) each() []*members[K] {
	out := make([]*members[K], len(g.order))
	for i, r := range g.order {
		out[i] = g.mem[r]
	}
	return out
}

// roots lists the roots in order.
func (g *groups[K]) roots() []K {
	return slices.Clone(g.order)
}
