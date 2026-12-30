// Consensus of properties: aligned by the pairs and values they were observed on (in either direction), kept by
// majority, labelled and oriented by the pooled wordings of all readings, typed by the classes their subjects and
// objects were seen with. A literal column that is a relation in other readings is folded into the relation.

package extraction

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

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
		"range_chosen": loose.NilIfBlank(ch.r), "labels": votes.asMap(), "pooled": pooledVotes,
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
			"why": fmt.Sprintf("same pairs as relation %s", loose.Quote(best.label))})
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
