// The two global consolidation passes of a model backend: every type word (class, literal value or noise, its
// canonical word and parent) and every predicate wording by type signature (its canonical wording, direction and
// whether it is single-valued). With several samples a majority decides.

package extraction

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// typeVocabulary lists every type word with its instances, labels and examples.
func typeVocabulary(dxs []*DocExtraction) (map[string]strset, []TypeWord) {
	tinst := map[string]strset{}
	tlab := map[string]*counter[string]{}
	tex := map[string]*counter[string]{}
	see := func(label, name string) {
		k := textutil.NormLabel(label)
		if k == "" || name == "" {
			return
		}
		if tinst[k] == nil {
			tinst[k], tlab[k], tex[k] = strset{}, newCounter[string](), newCounter[string]()
		}
		tinst[k][textutil.EntityKey(name)] = true
		tlab[k].add(strings.ToLower(label), 1)
		tex[k].add(name, 1)
	}
	for _, dx := range dxs {
		for _, m := range dx.Mentions {
			if !m.Pronoun {
				see(m.TypeLabel, m.Text)
			}
		}
		for _, f := range dx.Facts {
			see(f.SubjectType, f.Subject)
			if f.HasObject {
				see(f.ObjectType, f.Object)
			}
		}
	}
	var types []TypeWord
	for _, k := range basic.SortedKeys(tinst) {
		ex := byCount(tex[k])
		if len(ex) > 4 {
			ex = ex[:4]
		}
		types = append(types, TypeWord{Label: byCount(tlab[k])[0], Key: k, N: len(tinst[k]), Examples: ex})
	}
	return tinst, types
}

// byCount lists a counter's keys by count, then text.
func byCount(c *counter[string]) []string {
	keys := append([]string(nil), c.keys...)
	sort.SliceStable(keys, func(i, j int) bool {
		if c.n[keys[i]] != c.n[keys[j]] {
			return c.n[keys[i]] > c.n[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// majority is the value with the most votes when it has at least need of them.
func majority(c *counter[string], need int) (string, bool) {
	k, n, ok := c.top()
	return k, ok && int(n) >= need
}

// typeVotes are the votes of the samples on the type words.
type typeVotes struct {
	kind, parent map[string]*counter[string]
	head         *counter[string]
	co           map[[2]string]int
}

// vote adds one sample's answer.
func (v *typeVotes) vote(res map[string]TypeCanon, byLabel map[string]string, tinst map[string]strset) {
	grp := map[string][]string{}
	for _, lab := range basic.SortedKeys(res) {
		tc := res[lab]
		k, ok := byLabel[lab]
		if !ok {
			continue
		}
		ck, pk := textutil.NormLabel(tc.Canonical), textutil.NormLabel(tc.Parent)
		if v.kind[k] == nil {
			v.kind[k] = newCounter[string]()
		}
		v.kind[k].add(tc.Kind, 1)
		if tc.Kind != "class" {
			continue
		}
		h := k
		if _, ok := tinst[ck]; ok {
			h = ck
		}
		grp[h] = append(grp[h], k)
		v.head.add(h, 1)
		if _, ok := tinst[pk]; ok && pk != "" {
			if v.parent[k] == nil {
				v.parent[k] = newCounter[string]()
			}
			v.parent[k].add(pk, 1)
		}
	}
	for _, ms := range grp {
		for _, x := range ms {
			for _, y := range ms {
				if x < y {
					v.co[[2]string{x, y}]++
				}
			}
		}
	}
}

// canonTypes runs the type pass and keeps what a majority agrees on.
func (d *Discovery) canonTypes(ctx context.Context, cons Consolidator, dxs []*DocExtraction, idx []int, need int) {
	tinst, types := typeVocabulary(dxs)
	if len(types) == 0 {
		return
	}
	byLabel := map[string]string{}
	for _, t := range types {
		byLabel[t.Label] = t.Key
	}
	v := &typeVotes{kind: map[string]*counter[string]{}, parent: map[string]*counter[string]{},
		head: newCounter[string](), co: map[[2]string]int{}}
	for _, res := range samplesOf(idx, func(i int) map[string]TypeCanon {
		r, err := cons.CanonTypes(ctx, types, i)
		d.fail(err)
		return r
	}) {
		v.vote(res, byLabel, tinst)
	}
	kindOf := map[string]string{}
	for k, c := range v.kind {
		if w, ok := majority(c, need); ok {
			kindOf[k] = w
			switch w {
			case "drop":
				d.droppedTypes[k] = true
			case "value":
				d.literalTypes[k] = true
			}
		}
	}
	headOf := d.typeHeads(tinst, v, kindOf, need)
	for _, k := range basic.SortedKeys(v.parent) {
		par, ok := majority(v.parent[k], need)
		if ok && kindOf[k] == "class" && orSelf(headOf, par) != orSelf(headOf, k) {
			d.typeParent[k] = par
		}
	}
}

// typeHeads groups the type words a majority puts together and names each group by its most voted word.
func (d *Discovery) typeHeads(tinst map[string]strset, v *typeVotes, kindOf map[string]string,
	need int) map[string]string {
	tg := newGroups[string]()
	for _, k := range basic.SortedKeys(tinst) {
		tg.add(k)
	}
	pairs := make([][2]string, 0, len(v.co))
	for p := range v.co {
		pairs = append(pairs, p)
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	for _, p := range pairs {
		if v.co[p] >= need && kindOf[p[0]] == "class" && kindOf[p[1]] == "class" {
			tg.union(p[0], p[1], false)
		}
	}
	headOf := map[string]string{}
	for _, g := range tg.each() {
		ms := append([]string(nil), g.keys...)
		sort.SliceStable(ms, func(i, j int) bool {
			hi, hj := v.head.get(ms[i]), v.head.get(ms[j])
			if hi != hj {
				return hi > hj
			}
			if len(tinst[ms[i]]) != len(tinst[ms[j]]) {
				return len(tinst[ms[i]]) > len(tinst[ms[j]])
			}
			return ms[i] < ms[j]
		})
		for _, m := range g.keys {
			headOf[m] = ms[0]
			if m != ms[0] {
				d.typeCanon[m] = ms[0]
			}
		}
	}
	return headOf
}

// orSelf is m[k], k itself when absent.
func orSelf(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}

// samplesOf runs one consolidation pass per sample at the same time and returns the answers in order.
func samplesOf[T any](idx []int, fn func(i int) T) []T {
	out := make([]T, len(idx))
	parallel(len(idx), len(idx), func(j int) { out[j] = fn(idx[j]) })
	return out
}

// predVocabulary lists every predicate wording by its signature key.
func (d *Discovery) predVocabulary(dxs []*DocExtraction) []PredWording {
	type acc struct {
		w      PredWording
		labels *counter[string]
	}
	preds := map[string]*acc{}
	for _, dx := range dxs {
		for _, f := range dx.Facts {
			k := d.pkey(f)
			if k == "" {
				continue
			}
			a, ok := preds[k]
			if !ok {
				sig := strings.SplitN(strings.SplitN(k, "#", 2)[1], ">", 2)
				a = &acc{w: PredWording{Key: k, Example: f.Quote, SubjectType: sig[0], ObjectType: sig[1]},
					labels: newCounter[string]()}
				preds[k] = a
			}
			a.labels.add(strings.ToLower(f.Predicate), 1)
			a.w.N++
			if q := f.Quote; utf8.RuneCountInString(q) < utf8.RuneCountInString(a.w.Example) ||
				(utf8.RuneCountInString(q) == utf8.RuneCountInString(a.w.Example) && q < a.w.Example) {
				a.w.Example = q
			}
		}
	}
	var out []PredWording
	for _, k := range basic.SortedKeys(preds) {
		a := preds[k]
		a.w.Label = byCount(a.labels)[0]
		out = append(out, a.w)
	}
	return out
}

// predMember is one predicate of a reading's group and whether the reading inverts it.
type predMember struct {
	k   string
	inv bool
}

// canonPreds runs the predicate pass and keeps the groups and directions a majority agrees on.
func (d *Discovery) canonPreds(ctx context.Context, cons Consolidator, dxs []*DocExtraction, idx []int, need int) {
	plist := d.predVocabulary(dxs)
	if len(plist) == 0 {
		return
	}
	pco := map[[2]string]*[2]int{}
	single := map[string]*[2]int{}
	for _, res := range samplesOf(idx, func(i int) map[string]PredCanon {
		return d.canonLong(ctx, cons, plist, i)
	}) {
		countPredReading(res, pco, single)
	}
	pg := newGroups[string]()
	for _, p := range plist {
		pg.add(p.Key)
	}
	unionPreds(pg, pco, need)
	for _, root := range pg.roots() {
		g := pg.mem[root]
		for _, m := range g.keys {
			d.predCanon[m] = predCanon{root, g.flip[m]}
		}
	}
	for k, v := range single {
		d.predSingle[k] = v[1] >= need
	}
}

// countPredReading adds one reading's co-grouped predicate pairs (by relative direction) and its
// single-valued votes to the tallies.
func countPredReading(res map[string]PredCanon, pco map[[2]string]*[2]int, single map[string]*[2]int) {
	grp := map[string][]predMember{}
	for _, k := range basic.SortedKeys(res) {
		pc := res[k]
		grp[pc.Canonical] = append(grp[pc.Canonical], predMember{k, pc.Inverse})
		if single[k] == nil {
			single[k] = &[2]int{}
		}
		single[k][basic.Bit(pc.SingleValued)]++
	}
	for _, ms := range grp {
		for _, x := range ms {
			for _, y := range ms {
				if x.k < y.k {
					p := [2]string{x.k, y.k}
					if pco[p] == nil {
						pco[p] = &[2]int{}
					}
					pco[p][basic.Bit(x.inv != y.inv)]++
				}
			}
		}
	}
}

// unionPreds joins the predicate pairs enough readings grouped, in the direction most of them chose.
func unionPreds(pg *groups[string], pco map[[2]string]*[2]int, need int) {
	keys := make([][2]string, 0, len(pco))
	for p := range pco {
		keys = append(keys, p)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	for _, p := range keys {
		v := pco[p]
		flip, n := false, v[0]
		if v[1] > v[0] {
			flip, n = true, v[1]
		}
		if v[0]+v[1] >= need && n >= need {
			pg.union(p[0], p[1], flip)
		}
	}
}
