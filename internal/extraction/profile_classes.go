// Relation profiles. A type word's profile is the set of relations and attributes its instances take part in, and on
// which side, each weighted by how much more often than chance the two go together (positive pointwise mutual
// information). The share of one word's profile that another also has (Weeds precision) says how well the first fits
// under the second. High in both directions means one class, even when the two words never name the same thing.

package extraction

import (
	"context"
	"math"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// profile is the weight of each relation side a type word takes part in.
type profile map[string]float64

// within is the share of a's profile that b also has, 0 for an empty profile.
func (a profile) within(b profile) float64 {
	var both, all float64
	for _, f := range basic.SortedKeys(a) {
		all += a[f]
		if b[f] > 0 {
			both += a[f]
		}
	}
	if all == 0 {
		return 0
	}
	return both / all
}

// profiles are the profiles of some type words. A side counts once an instance, and only from two instances on.
func (p *profiler) profiles(words strset) map[string]profile {
	uses := map[string]map[string]strset{}
	see := func(ek, side string) {
		et := p.entType[ek]
		if et == nil {
			return
		}
		for _, w := range et.keys {
			if !words[w] {
				continue
			}
			if uses[w] == nil {
				uses[w] = map[string]strset{}
			}
			if uses[w][side] == nil {
				uses[w][side] = strset{}
			}
			uses[w][side][ek] = true
		}
	}
	for k, o := range p.rels {
		for q := range o.anyPairs {
			see(q[0], baseKey(k)+" >")
			see(q[1], "> "+baseKey(k))
		}
	}
	for k, o := range p.atts {
		for q := range o.anyPairs {
			see(q[0], baseKey(k)+" =")
		}
	}
	return weigh(uses)
}

// weigh turns the uses of each word into its profile.
func weigh(uses map[string]map[string]strset) map[string]profile {
	byWord, bySide, all := map[string]float64{}, map[string]float64{}, 0.0
	for w, sides := range uses {
		for s, inst := range sides {
			n := float64(len(inst))
			byWord[w], bySide[s], all = byWord[w]+n, bySide[s]+n, all+n
		}
	}
	out := map[string]profile{}
	for w, sides := range uses {
		out[w] = profile{}
		for s, inst := range sides {
			n := float64(len(inst))
			if v := math.Log(n * all / (byWord[w] * bySide[s])); n >= 2 && v > 0 {
				out[w][s] = v
			}
		}
	}
	return out
}

// likePair is two type words and how alike their profiles are: the smaller of the two shares.
type likePair struct {
	a, b string
	like float64
}

// profileClasses clusters the candidate type words into classes: by what the sources state, by the instances they
// share, and by their profiles.
func (p *profiler) profileClasses(ctx context.Context, o *registry.Ontology) {
	g := p.groupWords(ctx, o)
	p.joinProfiles(ctx, g)
	g.finish(ctx)
}

// joinProfiles joins the words with like profiles, the most alike first. A group stays together only when each of its
// words is like each word of the other.
func (p *profiler) joinProfiles(ctx context.Context, g *wordGroups) {
	profs := p.profiles(g.cand)
	like := map[[2]string]float64{}
	var pairs []likePair
	words := basic.SortedKeys(profs)
	for i, a := range words {
		for _, b := range words[i+1:] {
			v := 0.0
			if !p.told(a, b) {
				if !p.comparable(a, b, profs) {
					continue
				}
				v = min(profs[a].within(profs[b]), profs[b].within(profs[a]))
			}
			like[[2]string{a, b}], like[[2]string{b, a}] = v, v
			if v >= p.pp.AskProfile && !g.hinted[[2]string{a, b}] && p.mayMerge(a, b) {
				pairs = append(pairs, likePair{a, b, v})
			}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].like > pairs[j].like })
	for _, q := range pairs {
		if !g.same(q.a, q.b) && p.linked(g, q, like) && p.one(ctx, q) {
			g.union(q.a, q.b, false)
		}
	}
}

// told tells whether two words are known to be two kinds, however alike their profiles are. "auto policy" and "home
// policy" differ in what sets them apart from other policies. And words that share a good part of their instances were
// already compared by those, so if they are still apart, one is broader than the other.
func (p *profiler) told(a, b string) bool {
	wa, wb := strings.Fields(a), strings.Fields(b)
	if len(wa) > 0 && len(wb) > 0 && wa[len(wa)-1] == wb[len(wb)-1] {
		return true
	}
	ia, ib := p.types[a].inst, p.types[b].inst
	return float64(ia.inter(ib)) > p.pp.SharedInstances*float64(min(len(ia), len(ib)))
}

// comparable tells whether two words have profiles with enough in them to be compared.
func (p *profiler) comparable(a, b string, profs map[string]profile) bool {
	return min(len(profs[a]), len(profs[b])) >= p.pp.MinRelations &&
		min(len(p.types[a].inst), len(p.types[b].inst)) >= p.pp.MinUses
}

// linked tells whether every word of a's group is like every word of b's.
func (p *profiler) linked(g *wordGroups, q likePair, like map[[2]string]float64) bool {
	for _, a := range g.membersOf(q.a) {
		for _, b := range g.membersOf(q.b) {
			if v, ok := like[[2]string{a, b}]; (ok && v < p.pp.AskProfile) || !p.mayMerge(a, b) {
				return false
			}
		}
	}
	return true
}

// one asks the backend whether two words are one class. A clear likeness needs no yes, only no clear no.
func (p *profiler) one(ctx context.Context, q likePair) bool {
	v, c := p.same(ctx, p.card(q.a), p.card(q.b))
	if v == "same" && c >= 0.8 {
		return true
	}
	return q.like >= p.pp.SameProfile && v == "different" && c < 0.8
}

// rootOf is the topmost class over an entity's, "?" when it has none.
func (d *Discovery) rootOf(ek string) string {
	c := d.etype(ek)
	if c == "" {
		return "?"
	}
	if up := d.anc(c); len(up) > 0 {
		return up[len(up)-1]
	}
	return c
}

// sidesKey names the topmost classes a pair connects.
func (d *Discovery) sidesKey(p pair) string {
	return d.rootOf(p[0]) + ">" + d.rootOf(p[1])
}

// splitSides finds the relations that connect kinds with no common parent, such as "located in" for buildings and for
// companies. Each such pair of kinds with enough support becomes a relation of its own, and the rest stays together.
func (p *profiler) splitSides() {
	split := map[string]strset{}
	for k, o := range p.rels {
		n, docs := map[string]int{}, map[string]strset{}
		for q, ds := range o.pairs {
			s := p.sidesKey(q)
			if docs[s] == nil {
				docs[s] = strset{}
			}
			n[s]++
			docs[s].union(ds)
		}
		own := strset{}
		for s := range n {
			if !strings.Contains(s, "?") && n[s] >= p.pp.MinPairs && len(docs[s]) >= p.pp.MinDocs {
				own[s] = true
			}
		}
		if len(own) > 1 {
			split[k] = own
		}
	}
	p.split = split
}

// splitKey is the key a pair of a relation is counted under: the relation's own, or one for the kinds the pair connects
// when the relation was split and they have a part of their own.
func (d *Discovery) splitKey(key string, p pair) string {
	own := d.split[key]
	if own == nil {
		return key
	}
	if s := d.sidesKey(p); own[s] {
		return key + "#" + s
	}
	return key
}

// bindSplit ties a relation that was split by what it connects to the existing one of that name between the same
// classes, or to none. The name alone would tie all of them to one property.
func (d *Discovery) bindSplit(c *prop, o *registry.Ontology) {
	if c.kind != "object" || d.split[strings.SplitN(c.members[0], "#", 2)[0]] == nil {
		return
	}
	c.bound, c.boundInv = "", false
	dom, rng := d.cl[c.domain], d.cl[c.rng]
	if dom == nil || rng == nil || dom.bound == "" || rng.bound == "" {
		return
	}
	for _, p := range o.ActiveProperties("") {
		if p.Kind != "object" || p.Domain != dom.bound || p.Range != rng.bound {
			continue
		}
		for _, lab := range append([]string{p.Label}, p.Aliases...) {
			if knowledge.PredKey(lab) == knowledge.PredKey(c.label) {
				c.bound = p.ID
				return
			}
		}
	}
}
