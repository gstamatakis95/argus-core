// Properties: predicate wordings clustered by the pairs they connect (in either direction for relations) and by
// the backend's consolidation, summarised with their signature, bound to existing properties, merged when they
// have the same signature and mean the same, and finished with cardinality, aliases, datatype and definition.

package extraction

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// prop is one property candidate.
type prop struct {
	kind, label, bound, domain, rng, cardinality, datatype, definition string
	members                                                            []string
	flip                                                               map[string]bool
	labels                                                             map[string]string
	pairs                                                              map[pair]strset
	pairKeys                                                           []pair
	docs                                                               strset
	sigS, sigO, dtypes                                                 *counter[string]
	bySD                                                               map[pair]strset
	forms                                                              map[string]*counter[string]
	ev                                                                 []evRow
	boundInv, isKey                                                    bool
	aliases, extraAliases, enumValues                                  []string
	readings                                                           int
	pairVotes                                                          *counter[pair]
}

// addPair records a pair with the documents that state it.
func (c *prop) addPair(p pair, docs strset) {
	if _, ok := c.pairs[p]; !ok {
		c.pairs[p] = strset{}
		c.pairKeys = append(c.pairKeys, p)
	}
	c.pairs[p].union(docs)
}

// subjects lists the distinct subjects of a property's pairs.
func (c *prop) subjects() strset {
	out := strset{}
	for p := range c.pairs {
		out[p[0]] = true
	}
	return out
}

// baseKey is a predicate key without its signature and table tag.
func baseKey(k string) string {
	return strings.SplitN(strings.SplitN(k, "#", 2)[0], "@", 2)[0]
}

// labelCount is the number of asserted uses of a wording.
func labelCount(o *predObs) float64 {
	return o.labels.total()
}

// scoredPair is a candidate merge of two wordings.
type scoredPair struct {
	ratio float64
	agree int
	a, b  string
	flip  bool
}

// less orders candidate merges by each of their parts in turn.
func (s scoredPair) less(o scoredPair) bool {
	if s.ratio != o.ratio {
		return s.ratio < o.ratio
	}
	if s.agree != o.agree {
		return s.agree < o.agree
	}
	if s.a != o.a {
		return s.a < o.a
	}
	if s.b != o.b {
		return s.b < o.b
	}
	return !s.flip && o.flip
}

// clusterPreds groups the wordings that connect the same pairs, and the backend's consolidated groups.
func (d *Discovery) clusterPreds(ctx context.Context, obs map[string]*predObs, inverse bool) *groups[string] {
	g := newGroups[string]()
	var keys []string
	for _, k := range basic.SortedKeys(obs) {
		if !d.forbidProp[baseKey(k)] {
			keys = append(keys, k)
			g.add(k)
		}
	}
	var scored []scoredPair
	for i, a := range keys {
		if len(obs[a].pairs) == 0 {
			continue
		}
		for _, b := range keys[i+1:] {
			if len(obs[b].pairs) == 0 {
				continue
			}
			if best, ok := d.pairScore(obs[a], obs[b], a, b, inverse); ok {
				scored = append(scored, best)
			}
		}
	}
	d.unionCanon(g, keys, inverse)
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].less(scored[j]) })
	qs := make([]question, len(scored))
	for i, s := range scored {
		la, _, _ := obs[s.a].labels.top()
		lb, _, _ := obs[s.b].labels.top()
		qs[i] = question{a: s.a, b: s.b, flip: s.flip,
			cards: [2]ConceptCard{{Label: la, Kind: "property"}, {Label: lb, Kind: "property"}}}
	}
	d.join(ctx, g, qs, func(v string, sure float64) bool { return v != "different" || sure < 0.8 })
	return g
}

// pairScore scores two wordings by how often the subjects they share lead to the same objects.
func (d *Discovery) pairScore(oa, ob *predObs, a, b string, inverse bool) (scoredPair, bool) {
	var best scoredPair
	found := false
	flips := []bool{false}
	if inverse {
		flips = append(flips, true)
	}
	for _, flip := range flips {
		qb := map[pair]bool{}
		for p := range ob.pairs {
			if flip {
				p = pair{p[1], p[0]}
			}
			qb[p] = true
		}
		sa, sb := strset{}, strset{}
		agree := strset{}
		for p := range oa.pairs {
			sa[p[0]] = true
			if qb[p] {
				agree[p[0]] = true
			}
		}
		for p := range qb {
			sb[p[0]] = true
		}
		shared := sa.inter(sb)
		if len(agree) >= 2 && float64(len(agree))/float64(shared) >= d.p.PairOverlap {
			c := scoredPair{-float64(len(agree)) / float64(shared), -len(agree), a, b, flip}
			if !found || c.less(best) {
				best, found = c, true
			}
		}
	}
	return best, found
}

// unionCanon joins the wordings the backend put in one group, with their orientation.
func (d *Discovery) unionCanon(g *groups[string], keys []string, inverse bool) {
	type member struct {
		k    string
		flip bool
	}
	by := map[string][]member{}
	for _, k := range keys {
		if c, ok := d.predCanon[k]; ok {
			by[c.root] = append(by[c.root], member{k, c.flip && inverse})
		}
	}
	for _, root := range basic.SortedKeys(by) {
		ms := by[root]
		for _, m := range ms[1:] {
			g.union(ms[0].k, m.k, ms[0].flip != m.flip)
		}
	}
}

// propCard is the concept card of a property. With a consolidating backend it carries signature and usage.
func (d *Discovery) propCard(c *prop) ConceptCard {
	if !d.sigKeys {
		return ConceptCard{Label: c.label, Kind: "property"}
	}
	lab := func(k string) string {
		if cl, ok := d.cl[k]; ok {
			return cl.label
		}
		if k == "" {
			return "?"
		}
		return k
	}
	sig := "attribute of " + lab(c.domain)
	if c.kind == "object" {
		sig = "relates " + lab(c.domain) + " to " + lab(c.rng)
	}
	var ex []string
	for i, e := range c.ev {
		if i == 3 {
			break
		}
		q, _ := e["quote"].(string)
		ex = append(ex, upto(q, 140))
	}
	return ConceptCard{Label: c.label, Kind: "property", Definition: sig, Examples: ex}
}

// summarise turns each group of wordings into a property candidate.
func (d *Discovery) summarise(obs map[string]*predObs, g *groups[string], kind string) []*prop {
	var out []*prop
	for _, gm := range g.each() {
		ms := append([]string(nil), gm.keys...)
		sort.Strings(ms)
		canon := mostUsed(obs, ms)
		if d.sigKeys {
			var worded []string
			for _, m := range ms {
				if !strings.Contains(strings.SplitN(m, "#", 2)[0], "@") && labelCount(obs[m]) >= 2 {
					worded = append(worded, m)
				}
			}
			if len(worded) > 0 {
				canon = mostUsed(obs, worded)
			}
		}
		out = append(out, d.summariseOne(obs, gm, ms, canon, kind))
	}
	return out
}

// mostUsed is the wording used most, then the first in order.
func mostUsed(obs map[string]*predObs, ms []string) string {
	best := ms[0]
	for _, m := range ms[1:] {
		if labelCount(obs[m]) > labelCount(obs[best]) {
			best = m
		}
	}
	return best
}

// summariseOne builds one property candidate from its group.
func (d *Discovery) summariseOne(obs map[string]*predObs, gm *members[string], ms []string, canon,
	kind string) *prop {
	flip0 := gm.flip[canon]
	c := &prop{kind: kind, members: ms, flip: map[string]bool{}, labels: map[string]string{},
		pairs: map[pair]strset{}, docs: strset{}, sigS: newCounter[string](), sigO: newCounter[string](),
		dtypes: newCounter[string](), bySD: map[pair]strset{}, forms: map[string]*counter[string]{}}
	anyp := map[pair]bool{}
	for _, m := range ms {
		o := obs[m]
		fl := gm.flip[m] != flip0
		for _, p := range o.pairKeys {
			c.addPair(orient(p, fl), o.pairs[p])
		}
		for p := range o.anyPairs {
			anyp[orient(p, fl)] = true
		}
		if !fl {
			for k, v := range o.bySD {
				if c.bySD[k] == nil {
					c.bySD[k] = strset{}
				}
				c.bySD[k].union(v)
			}
		}
		c.docs.union(o.docs)
		c.dtypes.plus(o.dtypes)
		c.flip[m] = fl
		c.labels[m] = canonicalWording(o.labels)
		c.forms[m] = o.labels.clone()
		c.ev = append(c.ev, o.ev...)
	}
	for _, p := range sortedPairs(anyp) {
		if ts := d.etype(p[0]); ts != "" {
			c.sigS.add(ts, 1)
		}
		if kind == "object" {
			if to := d.etype(p[1]); to != "" {
				c.sigO.add(to, 1)
			}
		}
	}
	c.label = c.labels[canon]
	if len(c.ev) > 3 {
		c.ev = c.ev[:3]
	}
	return c
}

// orient swaps a pair when flipped.
func orient(p pair, flip bool) pair {
	if flip {
		return pair{p[1], p[0]}
	}
	return p
}

// sortedPairs lists a set of pairs in order.
func sortedPairs(m map[pair]bool) []pair {
	out := make([]pair, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}

// propIndex maps the labels and aliases of the existing properties to their ids.
type propIndex struct {
	obj  map[string]predCanon
	data map[string]string
}

// indexProps indexes the existing properties by predicate key (an alias starting with ~ is an inverse wording).
func indexProps(o *registry.Ontology) propIndex {
	ix := propIndex{obj: map[string]predCanon{}, data: map[string]string{}}
	for _, p := range o.ActiveProperties("") {
		for _, lab := range append([]string{p.Label}, p.Aliases...) {
			inv := strings.HasPrefix(lab, "~")
			if p.Kind == "object" {
				k := knowledge.PredKey(strings.TrimLeft(lab, "~"))
				if _, ok := ix.obj[k]; !ok {
					ix.obj[k] = predCanon{p.ID, inv}
				}
			} else if k := knowledge.PredKey(lab); ix.data[k] == "" {
				ix.data[k] = p.ID
			}
		}
	}
	return ix
}

// bind ties a candidate to an existing property one of its wordings names.
func (ix propIndex) bind(c *prop) {
	c.bound, c.boundInv = "", false
	for _, m := range c.members {
		mk := baseKey(m)
		if b, ok := ix.obj[mk]; c.kind == "object" && ok {
			c.bound, c.boundInv = b.root, b.flip != c.flip[m]
			return
		}
		if b, ok := ix.data[mk]; c.kind == "data" && ok {
			c.bound = b
			return
		}
	}
}

// properties builds the property candidates and keeps the supported ones.
func (d *Discovery) properties(ctx context.Context, o *registry.Ontology) {
	ix := indexProps(o)
	rel := d.summarise(d.rels, d.clusterPreds(ctx, d.rels, true), "object")
	att := d.summarise(d.atts, d.clusterPreds(ctx, d.atts, false), "data")
	var strong, weak []*prop
	for _, c := range append(rel, att...) {
		ix.bind(c)
		if c.sigS.size() > 0 {
			c.domain = d.lca(c.sigS)
		}
		if c.kind == "object" && c.sigO.size() > 0 {
			c.rng = d.lca(c.sigO)
		}
		d.bindSplit(c, o)
		if d.supported(c) || c.bound != "" {
			strong = append(strong, c)
		} else {
			weak = append(weak, c)
		}
	}
	strong = d.mergeSame(ctx, strong)
	strong, weak = d.newLinks(ctx, strong, weak)
	d.fallback(ctx, strong, weak)
	d.props = nil
	var open []undefined
	for _, c := range strong {
		d.finish(c)
		d.props = append(d.props, c)
		open = append(open, undefined{ConceptCard{Label: c.label, Kind: "property"}, quotes(c.ev), &c.definition})
	}
	d.defineAll(ctx, open)
}

// supported tells whether a candidate has enough pairs, documents and a signature.
func (d *Discovery) supported(c *prop) bool {
	tabular := false
	for _, m := range c.members {
		if strings.Contains(strings.SplitN(m, "#", 2)[0], "@") {
			tabular = true
		}
	}
	ok := len(c.pairs) >= d.p.MinPairs && (len(c.docs) >= d.p.MinDocs || tabular) && c.domain != "" &&
		(c.kind == "data" || c.rng != "")
	if c.kind == "data" {
		vals := strset{}
		for p := range c.pairs {
			vals[p[1]] = true
		}
		if len(c.subjects()) < d.p.MinPairs || len(vals) < 2 {
			return false
		}
	}
	return ok
}

// newLinks takes in relations that were stated rarely when they are the only link between two kinds of things. Without
// them no question about that link can be asked, while a rare wording for a link that is there says little new. Rare
// wordings of one link count together, and the one stated most often gives the name.
func (d *Discovery) newLinks(ctx context.Context, strong, weak []*prop) ([]*prop, []*prop) {
	left := slices.Clone(weak)
	slices.SortStableFunc(left, func(a, b *prop) int { return cmp.Compare(len(b.pairs), len(a.pairs)) })
	var rest []*prop
	for len(left) > 0 {
		w := left[0]
		left = left[1:]
		if w.kind != "object" || w.domain == "" || w.rng == "" || d.linked(w, strong) {
			rest = append(rest, w)
			continue
		}
		var others, like []*prop
		var cards [][2]ConceptCard
		for _, o := range left {
			if d.alignable(w, o) {
				like, cards = append(like, o), append(cards, [2]ConceptCard{d.propCard(w), d.propCard(o)})
			}
		}
		d.sameAhead(ctx, cards)
		pairs := maps.Clone(w.pairs)
		for _, o := range like {
			if !d.different(ctx, w, o) {
				others = append(others, o)
				maps.Copy(pairs, o.pairs)
			}
		}
		if len(pairs) < d.p.LinkPairs {
			rest = append(rest, w)
			continue
		}
		for _, o := range others {
			absorb(w, o)
		}
		left = slices.DeleteFunc(left, func(o *prop) bool { return slices.Contains(others, o) })
		strong = append(strong, w)
	}
	return strong, rest
}

// different tells whether the backend is sure that two relations are not the same.
func (d *Discovery) different(ctx context.Context, a, b *prop) bool {
	v, conf := d.same(ctx, d.propCard(a), d.propCard(b))
	return v == "different" && conf >= 0.8
}

// linked tells whether a relation already connects the two classes of a candidate, either way round.
func (d *Discovery) linked(w *prop, strong []*prop) bool {
	for _, s := range strong {
		if s.kind != "object" {
			continue
		}
		if d.under(w.domain, s.domain) && d.under(w.rng, s.rng) ||
			d.under(w.domain, s.rng) && d.under(w.rng, s.domain) {
			return true
		}
	}
	return false
}

// mergeSame merges candidates with the same signature that the backend (or their pairs) say are the same.
func (d *Discovery) mergeSame(ctx context.Context, strong []*prop) []*prop {
	merged, apart := map[int]bool{}, map[[2]int]bool{}
	for i, a := range strong {
		if merged[i] {
			continue
		}
		d.sameAhead(ctx, d.surePairs(strong, merged, apart))
		for j := i + 1; j < len(strong); j++ {
			b := strong[j]
			if merged[j] || !d.alignable(a, b) {
				continue
			}
			if d.sameProp(ctx, a, b) {
				absorb(a, b)
				merged[j] = true
			} else {
				apart[[2]int{i, j}] = true
			}
		}
	}
	var out []*prop
	for i, c := range strong {
		if !merged[i] {
			out = append(out, c)
		}
	}
	return out
}

// surePairs are the pairs that mergeSame will ask about whatever the answers to the open ones before them are. A
// candidate that may be merged by then is left out, and so is a second bound one for a candidate that is not bound.
func (d *Discovery) surePairs(strong []*prop, merged map[int]bool, apart map[[2]int]bool) [][2]ConceptCard {
	var out [][2]ConceptCard
	gone := maps.Clone(merged)
	for i, a := range strong {
		for j := i + 1; j < len(strong); j++ {
			b := strong[j]
			if gone[i] || gone[j] || apart[[2]int{i, j}] || !d.alignable(a, b) {
				continue
			}
			if gone[j] = true; a.bound != "" || b.bound == "" {
				out = append(out, [2]ConceptCard{d.propCard(a), d.propCard(b)})
			}
		}
	}
	return out
}

// alignable tells whether two candidates have one kind, not both a bound, and b's types under a's.
func (d *Discovery) alignable(a, b *prop) bool {
	if a.kind != b.kind || (a.bound != "" && b.bound != "") {
		return false
	}
	return d.under(a.domain, b.domain) && (a.kind == "data" || d.under(a.rng, b.rng))
}

// sameProp asks the backend whether two candidates are one property, falling back to their pairs.
func (d *Discovery) sameProp(ctx context.Context, a, b *prop) bool {
	v, conf := d.same(ctx, d.propCard(a), d.propCard(b))
	if v == "different" && conf >= 0.8 {
		return false
	}
	nested := d.sigKeys && (v == "narrower" || v == "broader") && conf >= 0.8
	return (v == "same" && conf >= 0.8) || nested || d.compatible(a, b)
}

// compatible is the extensional test: both look functional, share subjects and never disagree on one.
func (d *Discovery) compatible(a, b *prop) bool {
	va, vb := valuesBySubject(a), valuesBySubject(b)
	for _, v := range va {
		if len(v) != 1 {
			return false
		}
	}
	for _, v := range vb {
		if len(v) != 1 {
			return false
		}
	}
	shared := 0
	for s, v := range va {
		w, ok := vb[s]
		if !ok {
			continue
		}
		shared++
		if len(v) != len(w) || v.inter(w) != len(v) {
			return false
		}
	}
	return shared >= 1 && min(len(va), len(vb)) >= d.p.MinPairs
}

// valuesBySubject groups a property's objects by subject.
func valuesBySubject(c *prop) map[string]strset {
	out := map[string]strset{}
	for p := range c.pairs {
		if out[p[0]] == nil {
			out[p[0]] = strset{}
		}
		out[p[0]][p[1]] = true
	}
	return out
}

// absorb merges b into a.
func absorb(a, b *prop) {
	for _, m := range b.members {
		a.members = append(a.members, m)
		a.flip[m], a.labels[m], a.forms[m] = b.flip[m], b.labels[m], b.forms[m]
	}
	for _, p := range b.pairKeys {
		a.addPair(p, b.pairs[p])
	}
	for k, v := range b.bySD {
		if a.bySD[k] == nil {
			a.bySD[k] = strset{}
		}
		a.bySD[k].union(v)
	}
	a.docs.union(b.docs)
	a.dtypes.plus(b.dtypes)
	if a.bound == "" {
		a.bound = b.bound
	}
	a.boundInv = a.boundInv || b.boundInv
}

// fallbackHit is a strong property a weak one could join, and whether it joins reversed.
type fallbackHit struct {
	s   *prop
	inv bool
}

// fallbackFor is the only kept relation or attribute whose types fit a rare one, false when there is none or several.
func (d *Discovery) fallbackFor(w *prop, strong []*prop) (fallbackHit, bool) {
	ds, _, ok := w.sigS.top()
	if !ok {
		return fallbackHit{}, false
	}
	hits := d.dataHits
	if w.kind == "object" {
		hits = d.objectHits
	}
	found := hits(w, ds, strong)
	if len(found) != 1 {
		return fallbackHit{}, false
	}
	return found[0], true
}

// fallback: a rare predicate between the same types joins the only strong match as an alias, unless a model says that
// it means something else. "Seeks" is no other word for "wears", although both lead from a person to a dress.
func (d *Discovery) fallback(ctx context.Context, strong, weak []*prop) {
	var rare []*prop
	var hits []fallbackHit
	var cards [][2]ConceptCard
	for _, w := range weak {
		if hit, ok := d.fallbackFor(w, strong); ok {
			rare, hits = append(rare, w), append(hits, hit)
			cards = append(cards, [2]ConceptCard{d.propCard(w), d.propCard(hit.s)})
		}
	}
	if d.sigKeys {
		d.sameAhead(ctx, cards)
	}
	for i, w := range rare {
		if d.sigKeys {
			if v, _ := d.same(ctx, cards[i][0], cards[i][1]); v == "different" {
				continue
			}
		}
		for _, m := range w.members {
			pre := ""
			if hits[i].inv != w.flip[m] {
				pre = "~"
			}
			hits[i].s.extraAliases = append(hits[i].s.extraAliases, pre+w.labels[m])
		}
	}
}

// objectHits lists the strong relations whose types fit a weak relation's, either way round.
func (d *Discovery) objectHits(w *prop, ds string, strong []*prop) []fallbackHit {
	var hits []fallbackHit
	do, _, _ := w.sigO.top()
	for _, s := range strong {
		if s.kind == "object" && d.under(ds, s.domain) && d.under(do, s.rng) {
			hits = append(hits, fallbackHit{s, false})
		}
	}
	for _, s := range strong {
		if s.kind == "object" && d.under(ds, s.rng) && d.under(do, s.domain) {
			hits = append(hits, fallbackHit{s, true})
		}
	}
	return hits
}

// dataHits lists the strong attributes with a weak attribute's domain and its (non-string) datatype.
func (d *Discovery) dataHits(w *prop, ds string, strong []*prop) []fallbackHit {
	var hits []fallbackHit
	dt, _, ok := w.dtypes.top()
	if !ok {
		dt = "string"
	}
	for _, s := range strong {
		if s.kind != "data" || !d.under(ds, s.domain) {
			continue
		}
		if st, _, _ := s.dtypes.top(); st == dt && dt != "string" {
			hits = append(hits, fallbackHit{s, false})
		}
	}
	return hits
}

// finish sets cardinality, aliases, datatype and key.
func (d *Discovery) finish(c *prop) {
	subjects := c.subjects()
	c.cardinality = d.cardinality(c, len(subjects))
	al := strset{}
	for _, m := range c.members {
		if c.labels[m] != c.label {
			pre := ""
			if c.flip[m] {
				pre = "~"
			}
			al[pre+c.labels[m]] = true
		}
	}
	for _, x := range c.extraAliases {
		al[x] = true
	}
	delete(al, c.label)
	c.aliases = al.sorted()
	if c.kind == "data" {
		d.finishData(c, subjects)
	}
}

// cardinality decides whether a property is functional ("one") or not ("many") from its pairs and, when the
// backend voted on its predicates, from those votes.
func (d *Discovery) cardinality(c *prop, subjects int) string {
	single := 0
	for _, v := range c.bySD {
		if len(v) == 1 {
			single++
		}
	}
	share := float64(single) / float64(max(1, len(c.bySD)))
	perSubject := float64(len(c.pairs)) / float64(max(1, subjects))
	votes, yes := 0, 0
	for _, m := range c.members {
		if v, ok := d.predSingle[m]; ok {
			votes++
			yes += basic.Bit(v)
		}
	}
	if votes > 0 {
		return oneIf(yes*2 > votes && share >= 0.8)
	}
	return oneIf(share >= d.p.FunctionalShare && perSubject <= 1.5 && subjects >= 4)
}

// oneIf names a functional cardinality when ok holds, else a multi-valued one.
func oneIf(ok bool) string {
	if ok {
		return "one"
	}
	return "many"
}

// finishData sets an attribute's datatype, enum values and whether it is a key.
func (d *Discovery) finishData(c *prop, subjects strset) {
	dt, _, ok := c.dtypes.top()
	if !ok {
		dt = "string"
	}
	distinct := strset{}
	for p := range c.pairs {
		distinct[p[1]] = true
	}
	c.enumValues = []string{}
	if (dt == "string" || dt == "enum") && len(distinct) <= 8 && len(c.pairs) >= 2*len(distinct) {
		dt, c.enumValues = "enum", distinct.sorted()
	}
	c.datatype = dt
	byVal := map[string]strset{}
	for p := range c.pairs {
		if byVal[p[1]] == nil {
			byVal[p[1]] = strset{}
		}
		byVal[p[1]][p[0]] = true
	}
	c.isKey = dt == "string" && len(subjects) >= 5 && len(byVal) >= len(subjects) && uniqueCodes(byVal)
}

// uniqueCodes tells whether every value belongs to one subject and looks like a code.
func uniqueCodes(byVal map[string]strset) bool {
	for v, ss := range byVal {
		if len(ss) != 1 || !strings.ContainsFunc(v, func(r rune) bool {
			return unicode.IsDigit(r) || r == '@' ||
				r == '['
		}) {
			return false
		}
	}
	return true
}
