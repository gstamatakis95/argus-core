// Grouping puts texts into groups, without a model of its own and without knowing where the texts come from.
//
// There are two ways. Patterns are texts that share most of their words, such as a hundred reports of one error that
// differ in an id and a time. Topics are texts that mean about the same, found from one vector per
// text. Both are stages of internal/kit/algo, so another algorithm can take the place of either.

package clusters

import (
	"cmp"
	"container/heap"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Token is a word of a text.
type Token = textutil.Token

// Blank stands in the place of a word that varies.
const Blank int32 = 0

// blankMark is Blank in a wording that is written out. No word looks like it.
const blankMark = "_"

// Words numbers the words of many texts, so that a text is a short list of numbers. Blank is no word.
type Words struct {
	ids  map[string]int32
	list []string
}

// newWords starts a numbering.
func newWords() *Words {
	return &Words{ids: map[string]int32{}, list: []string{""}}
}

// ID is the number of a word, and whether any text has it.
func (w *Words) ID(key string) (int32, bool) {
	id, ok := w.ids[key]
	return id, ok
}

// Word is the word with a number.
func (w *Words) Word(id int32) string { return w.list[id] }

// Len is one more than the highest number.
func (w *Words) Len() int { return len(w.list) }

// add numbers a word.
func (w *Words) add(key string) int32 {
	id, ok := w.ids[key]
	if !ok {
		id = int32(len(w.list)) //nolint:gosec // a corpus has far fewer words
		w.ids[key], w.list = id, append(w.list, key)
	}
	return id
}

// put adds a word to a text, unless it is a second blank in a row.
func put(to []int32, id int32) []int32 {
	if id == Blank && len(to) > 0 && to[len(to)-1] == Blank {
		return to
	}
	return append(to, id)
}

// Cutting the trees at a distance, and what is said about each group that comes out: how alike its texts are, how far
// the nearest other group is, and how clearly it stands apart.

// Measures say how good a group is.
type Measures struct {
	Spread float64 // the mean distance of its texts to its central one, 0 when they are all the same
	Gap    float64 // the distance of its centre to that of the nearest other group
	// Separation compares, for each text, the centre of its group with the nearest other one (the simplified
	// silhouette): 1 is clearly apart, 0 is on the border, below 0 is closer to the other group.
	Separation float64
}

// Group is a group of leaves.
type Group struct {
	Leaves  []int
	Texts   int
	Medoid  int // the leaf that is closest to all others
	Nearest int // the nearest other group, -1 when none has anything in common with it
	Measures
}

// Cut groups the leaves whose mean distance is at most a value. The largest group comes first. Leaves of different
// parts are never in one group.
func (f *Forest) Cut(distance float64) []Group {
	m := &measuring{f: f, of: make([]int, len(f.Leaves)), next: make([]float64, len(f.Leaves))}
	s := newSets(len(f.b.families))
	for _, j := range f.joints {
		if j.at <= float32(distance) {
			s.join(j.a, j.b)
		}
	}
	size := make([]int, len(s))
	for i := range s {
		size[s.of(i)]++
	}
	at := map[[2]int]int{}
	for _, x := range f.blocks {
		r := s.of(x.family)
		if size[r] == 1 {
			m.split(x, float32(distance))
			continue
		}
		g, ok := at[[2]int{x.part, r}]
		if !ok {
			g = m.open(x.n)
			at[[2]int{x.part, r}] = g
		}
		for l := x.first; l < x.first+x.n; l++ {
			m.put(g, l)
		}
	}
	m.all()
	return sorted(m.groups)
}

// sorted puts the largest group first, and of equal ones the one with the earliest central leaf.
func sorted(all []Group) []Group {
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(all[b].Texts, all[a].Texts), cmp.Compare(all[a].Medoid, all[b].Medoid))
	})
	at, out := make([]int, len(all)), make([]Group, len(all))
	for i, o := range order {
		at[o], out[i] = i, all[o]
	}
	for i := range out {
		if out[i].Nearest >= 0 {
			out[i].Nearest = at[out[i].Nearest]
		}
	}
	return out
}

// measuring makes groups and works out their measures.
type measuring struct {
	f      *Forest
	groups []Group
	of     []int     // the group of each leaf
	next   []float64 // the distance of each leaf to the nearest other group
}

// open starts a group that will have about n leaves.
func (m *measuring) open(n int) int {
	m.groups = append(m.groups, Group{Leaves: make([]int, 0, n)})
	return len(m.groups) - 1
}

// put adds a leaf to a group.
func (m *measuring) put(group, leaf int) {
	m.of[leaf] = group
	m.groups[group].Leaves = append(m.groups[group].Leaves, leaf)
}

// split adds the groups that the tree of a family falls into at a distance, of those leaves that a block has.
func (m *measuring) split(x block, distance float32) {
	if x.n == 1 {
		m.put(m.open(1), x.first)
		return
	}
	f := m.f.b.families[x.family]
	s := newSets(len(f.leaves))
	for _, j := range f.joints {
		if j.at > distance {
			break
		}
		s.join(j.a, j.b)
	}
	at := map[int]int{}
	for l := x.first; l < x.first+x.n; l++ {
		r := s.of(m.f.Leaves[l].at)
		g, ok := at[r]
		if !ok {
			g = m.open(1)
			at[r] = g
		}
		m.put(g, l)
	}
}

// all measures every group.
func (m *measuring) all() {
	each(len(m.groups), func(i int) { m.middle(&m.groups[i]) })
	m.across()
	each(len(m.f.blocks), m.within)
	each(len(m.groups), func(i int) { m.separation(&m.groups[i]) })
}

// middle finds the central leaf of a group and the spread around it. In a group of several families it is the central
// one of the largest family.
func (m *measuring) middle(g *Group) {
	g.Nearest, g.Gap = -1, 1
	texts := map[int]int{}
	most := m.f.Leaves[g.Leaves[0]].family
	for _, l := range g.Leaves {
		x := m.f.Leaves[l]
		g.Texts += x.Texts
		texts[x.family] += x.Texts
		if texts[x.family] > texts[most] {
			most = x.family
		}
	}
	in := g.Leaves
	if len(texts) > 1 {
		in = nil
		for _, l := range g.Leaves {
			if m.f.Leaves[l].family == most {
				in = append(in, l)
			}
		}
	}
	best := math.Inf(1)
	for _, a := range in {
		sum := 0.0
		for _, b := range in {
			sum += float64(m.f.Leaves[b].Texts) * m.f.Between(a, b)
		}
		if sum < best {
			best, g.Medoid = sum, a
		}
	}
	for _, l := range g.Leaves {
		m.next[l] = m.f.Between(l, g.Medoid)
		g.Spread += m.next[l] * float64(m.f.Leaves[l].Texts) / float64(g.Texts)
	}
}

// within compares the groups that a block falls into. After it, next holds for each leaf how much farther the nearest
// other group is, as a silhouette.
func (m *measuring) within(i int) {
	x := m.f.blocks[i]
	var gs []int
	outside := m.groups[m.of[x.first]].Gap
	for l := x.first; l < x.first+x.n; l++ {
		if g := m.of[l]; m.groups[g].Medoid == l {
			gs = append(gs, g)
		}
	}
	for l := x.first; l < x.first+x.n; l++ {
		own, other := m.of[l], outside
		for _, g := range gs {
			if g == own {
				continue
			}
			d := m.f.Between(l, m.groups[g].Medoid)
			other = min(other, d)
			if o := &m.groups[own]; o.Medoid == l && d < o.Gap {
				o.Gap, o.Nearest = d, g
			}
		}
		m.next[l] = silhouette(m.next[l], other)
	}
}

// across compares groups of families that are related, those of one part with each other.
func (m *measuring) across() {
	first := make([]int, len(m.f.b.families))
	for from := 0; from < len(m.f.blocks); {
		to := from
		for ; to < len(m.f.blocks) && m.f.blocks[to].part == m.f.blocks[from].part; to++ {
			first[m.f.blocks[to].family] = m.f.blocks[to].first + 1
		}
		for _, x := range m.f.blocks[from:to] {
			m.related(x, first)
		}
		for _, x := range m.f.blocks[from:to] {
			first[x.family] = 0
		}
		from = to
	}
}

// related compares the group of a block with those of the related families. first has one more than the first leaf of
// each family in the part, 0 for a family that is not in it.
func (m *measuring) related(x block, first []int) {
	for _, r := range m.f.b.families[x.family].by {
		if first[r.to] == 0 {
			continue
		}
		a, b, d := m.of[x.first], m.of[first[r.to]-1], float64(r.at)
		if a == b {
			continue
		}
		if g := &m.groups[a]; d < g.Gap {
			g.Gap, g.Nearest = d, b
		}
		if g := &m.groups[b]; d < g.Gap {
			g.Gap, g.Nearest = d, a
		}
	}
}

// separation is the mean silhouette of the texts of a group. A text on its own has none.
func (m *measuring) separation(g *Group) {
	if g.Texts < 2 {
		return
	}
	for _, l := range g.Leaves {
		g.Separation += m.next[l] * float64(m.f.Leaves[l].Texts) / float64(g.Texts)
	}
}

// silhouette compares the distance to the own group with that to the next best.
func silhouette(own, other float64) float64 {
	if m := max(own, other); m > 0 {
		return (other - own) / m
	}
	return 0
}

// The tree above the families. Families that have something in common are related, and only relations are looked at, so
// the work grows with the number of families and not with the pairs of them. Two families without a relation count as
// having nothing in common.

// relation is what a family has in common with an older one.
type relation struct {
	to int32
	at float32 // the distance of their most frequent wordings
}

// relatives are the relations to families that a wording is like.
func relatives(like []likeness) []relation {
	out := make([]relation, len(like))
	for i, l := range like {
		out[i] = relation{int32(l.family), 1} //nolint:gosec // few
	}
	return out
}

// pair is two groups of families that could become one.
type pair struct {
	a, b   int
	common float64
	ages   [2]int // of the groups when it was made. A pair of groups that changed since is out of date
}

// pairs is a heap with the most alike pair on top.
type pairs []pair

// Len is the number of pairs.
func (p pairs) Len() int { return len(p) }

// Less orders by likeness, and equal pairs by their number so that the result is always the same.
func (p pairs) Less(i, j int) bool {
	x, y := p[i], p[j]
	if x.common != y.common {
		return x.common > y.common
	}
	if x.a != y.a {
		return x.a < y.a
	}
	return x.b < y.b
}

// Swap changes the places of two pairs.
func (p pairs) Swap(i, j int) { p[i], p[j] = p[j], p[i] }

// Push adds a pair.
func (p *pairs) Push(x any) { *p = append(*p, x.(pair)) } //nolint:errcheck // only pairs are pushed

// Pop takes the last pair.
func (p *pairs) Pop() any {
	old := *p
	x := old[len(old)-1]
	*p = old[:len(old)-1]
	return x
}

// linking joins families by the mean of what they have in common.
type linking struct {
	common []map[int]float64 // the sum over the pairs of families of two groups
	size   []float64
	age    []int
	height []float32
	next   pairs
}

// linkFamilies builds the tree. A joint is never below the distance at which both families are whole.
func linkFamilies(fs []*family) []joint {
	l := &linking{common: make([]map[int]float64, len(fs)), size: make([]float64, len(fs)), age: make([]int, len(fs)),
		height: make([]float32, len(fs))}
	for i, f := range fs {
		l.size[i], l.height[i] = 1, f.height()
		for _, r := range f.by {
			if to := int(r.to); r.at < 1 && len(f.leaves) > 0 && len(fs[to].leaves) > 0 {
				l.relate(i, to, float64(1-r.at))
				l.relate(to, i, float64(1-r.at))
				l.next = append(l.next, l.pair(i, to))
			}
		}
	}
	heap.Init(&l.next)
	var out []joint
	for len(l.next) > 0 {
		p, _ := heap.Pop(&l.next).(pair)
		if p.ages != [2]int{l.age[p.a], l.age[p.b]} {
			continue
		}
		at := max(float32(1-p.common), l.height[p.a], l.height[p.b])
		out = append(out, joint{p.a, p.b, at})
		l.merge(p.a, p.b, at)
	}
	return out
}

// relate notes what a group has in common with another.
func (l *linking) relate(a, b int, common float64) {
	if l.common[a] == nil {
		l.common[a] = map[int]float64{}
	}
	l.common[a][b] = common
}

// pair is two groups as they are now.
func (l *linking) pair(a, b int) pair {
	a, b = min(a, b), max(a, b)
	return pair{a, b, l.common[a][b] / (l.size[a] * l.size[b]), [2]int{l.age[a], l.age[b]}}
}

// merge makes one group of two. The one with more relations takes in the other.
func (l *linking) merge(a, b int, at float32) {
	if len(l.common[a]) < len(l.common[b]) {
		a, b = b, a
	}
	delete(l.common[a], b)
	delete(l.common[b], a)
	for c, v := range l.common[b] {
		delete(l.common[c], b)
		l.common[a][c] += v
	}
	l.size[a] += l.size[b]
	l.height[a] = at
	l.age[a]++
	l.age[b] = -1
	l.common[b] = nil
	for c, v := range l.common[a] {
		l.common[c][a] = v
		heap.Push(&l.next, l.pair(a, c))
	}
}

// Merging: k-means that starts with several small groups for each topic, and then makes the two that are the closest
// one, until as many are left as there are topics. A few centres that begin at a bad place spoil a topic, while a small
// group is nearly always right, and one topic may be made of several small groups that lie side by side.

// fewestInSmall is how many points a small group has at least, on average.
const fewestInSmall = 3

// smallRounds is how often the centres of small groups move at most. They need not be exact.
const smallRounds = 10

// merged brings small groups down to a number of topics. The cost of making two groups one is how much further their
// texts are from their centre then (the criterion of Ward).
func merged(p Points, small [][]float32, topics int) [][]float32 {
	of := p.Assign(small)
	weight, sums := make([]float64, len(small)), make([][]float32, len(small))
	for g := range sums {
		sums[g] = make([]float32, p.Dims)
	}
	for i, v := range p.Vectors {
		v.addTo(sums[of[i]], p.pull(i))
		weight[of[i]] += float64(p.pull(i))
	}
	m := &merging{cost: make([][]float64, len(small)), weight: weight}
	for a := range m.cost {
		m.cost[a] = make([]float64, len(small))
		m.live, m.square = append(m.live, weight[a] > 0), append(m.square, Vector{Val: sums[a]}.length())
		if m.live[a] {
			m.left++
		}
	}
	each(len(small), func(a int) { m.compare(a, sums) })
	for m.left > topics {
		a, b := m.cheapest()
		m.join(a, b)
		for i := range sums[a] {
			sums[a][i] += sums[b][i]
		}
	}
	var out [][]float32
	for g, live := range m.live {
		if live {
			scale(sums[g])
			out = append(out, sums[g])
		}
	}
	return out
}

// merging is what is known of the groups while they become fewer.
type merging struct {
	cost   [][]float64 // of making two groups one
	weight []float64
	square []float64 // the squared length of the sum of each group's vectors, before any became one
	live   []bool
	left   int
}

// compare fills in what making group a one with every other group costs, from the sums of their vectors. Most places of
// a sum of words are zero, so only those that a has are looked at.
func (m *merging) compare(a int, sums [][]float32) {
	if !m.live[a] {
		return
	}
	var at []int
	for i, x := range sums[a] {
		if x != 0 {
			at = append(at, i)
		}
	}
	na := m.weight[a]
	for b, sum := range sums {
		if !m.live[b] {
			continue
		}
		nb, dot := m.weight[b], 0.0
		for _, i := range at {
			dot += float64(sums[a][i]) * float64(sum[i])
		}
		far := m.square[a]/(na*na) + m.square[b]/(nb*nb) - 2*dot/(na*nb)
		m.cost[a][b] = max(0, far) * na * nb / (na + nb)
	}
}

// cheapest are the two groups whose merging costs the least, the first of them when several do.
func (m *merging) cheapest() (int, int) {
	x, y, least := 0, 0, math.Inf(1)
	for a, row := range m.cost {
		if !m.live[a] {
			continue
		}
		for b := a + 1; b < len(row); b++ {
			if m.live[b] && (y == 0 || row[b] < least) {
				x, y, least = a, b, row[b]
			}
		}
	}
	return x, y
}

// join makes group b a part of group a. What merging a with another one costs from then on follows from the costs
// before (Lance and Williams).
func (m *merging) join(a, b int) {
	na, nb, between := m.weight[a], m.weight[b], m.cost[a][b]
	m.live[b], m.weight[a] = false, na+nb
	m.left--
	for c, live := range m.live {
		if !live || c == a {
			continue
		}
		n := m.weight[c]
		d := ((na+n)*m.cost[a][c] + (nb+n)*m.cost[b][c] - n*between) / (na + nb + n)
		m.cost[a][c], m.cost[c][a] = d, d
	}
}

// What a pattern is called. The name is the line of its central text that says the most
// about it, with a mark in the place of everything that varies.

const (
	// Gap is the mark in the place of what varies.
	Gap = "[…]"

	common           = 0.8 // the share of the texts that must have a word for it to be part of the wording
	groupingLineLong = 18  // the words of a name at most
	nameLong         = 120 // the characters of a name at most
)

// Fixed are the words that most texts of a group have.
func (f *Forest) Fixed(g Group) map[int32]bool {
	n := map[int32]int{}
	for _, l := range g.Leaves {
		for w := range counts(f.Leaves[l].Words) {
			n[w] += f.Leaves[l].Texts
		}
	}
	out := map[int32]bool{}
	for w, k := range n {
		if float64(k) >= common*float64(g.Texts) {
			out[w] = true
		}
	}
	return out
}

// Frequencies count in how many texts each word is.
func (f *Forest) Frequencies() []int {
	df, seen := make([]int, f.Words.Len()), make([]int, f.Words.Len())
	for i, l := range f.Leaves {
		for _, w := range l.Words {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				df[w] += l.Texts
			}
		}
	}
	return df
}

// Line is a part of a text, in bytes, and the name made of it.
type Line struct {
	Start, End int
	Name       string
}

// Tell finds the line of a text that says the most about its group. fixed are the words of the wording, df in how
// many texts each word is.
func (f *Forest) Tell(text string, fixed map[int32]bool, df []int) Line {
	ts := textutil.FormTokens(text, 2000)
	if len(ts) == 0 {
		return Line{Name: Gap}
	}
	var most Line
	best := math.Inf(-1)
	for i, l := range linesOf(text, ts) {
		score := f.score(l, fixed, df) / (1 + 0.1*float64(i))
		if score > best {
			best = score
			most = Line{l[0].Start, l[len(l)-1].End, f.write(text, l, fixed)}
		}
	}
	return most
}

// linesOf cuts the words of a text into lines, and long lines into pieces.
func linesOf(text string, ts []Token) [][]Token {
	var out [][]Token
	from := 0
	for i := 1; i <= len(ts); i++ {
		if i == len(ts) || i-from == groupingLineLong || strings.ContainsAny(text[ts[i-1].End:ts[i].Start], "\r\n") {
			out = append(out, ts[from:i])
			from = i
		}
	}
	return out
}

// score is how much a line tells: how rare its fixed words are, less when it has only a few or varies a lot.
func (f *Forest) score(line []Token, fixed map[int32]bool, df []int) float64 {
	sum, n := 0.0, 0.0
	for _, t := range line {
		if id, ok := f.fixedWord(t, fixed); ok {
			sum += math.Log(1 + float64(f.Texts)/float64(max(1, df[id])))
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n * min(1, n/6) * (0.75 + 0.25*n/float64(len(line)))
}

// fixedWord is the number of a word that is part of the wording.
func (f *Forest) fixedWord(t Token, fixed map[int32]bool) (int32, bool) {
	id, ok := f.Words.ID(t.Key)
	return id, ok && !t.Varies && fixed[id]
}

// write writes a line with a mark for what varies.
func (f *Forest) write(text string, line []Token, fixed map[int32]bool) string {
	var b strings.Builder
	gap, end := false, line[0].Start
	for _, t := range line {
		if _, ok := f.fixedWord(t, fixed); !ok {
			if !gap {
				b.WriteString(text[end:t.Start])
				b.WriteString(Gap)
			}
			gap, end = true, t.End
			continue
		}
		b.WriteString(text[end:t.Start])
		b.WriteString(text[t.Start:t.End])
		gap, end = false, t.End
	}
	rest := text[end:]
	if i := strings.IndexFunc(rest, func(r rune) bool { return !unicode.IsPunct(r) }); i > 0 && i <= 2 {
		b.WriteString(rest[:i])
	}
	return strings.Trim(Short(b.String(), nameLong), ",;:- ")
}

// Short puts a text on one line and cuts it after a word when it is longer than most characters.
func Short(s string, most int) string { return textutil.Short(s, most) }

// Finding the wordings that may be alike without comparing every pair. Each gets a short signature (MinHash) of its
// pieces, runs of a few words. Only wordings whose signatures agree in a part are looked at.

const (
	bands  = 16 // the parts of a signature that wordings are looked up by
	rows   = 2  // values in a part
	values = 64 // of a signature
)

// signature is the MinHash of a text. The share of equal values estimates the share of pieces two texts have in common.
type signature [values]uint32

// mix scrambles a number so that every bit of it matters (the finaliser of SplitMix64).
func mix(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

// piecesOf are the runs of n words of a text, as sorted numbers without repeats. A shorter text is one piece.
func piecesOf(words []int32, n int) []uint64 {
	if len(words) == 0 {
		return nil
	}
	n = min(n, len(words))
	out := make([]uint64, 0, len(words)-n+1)
	for i := 0; i+n <= len(words); i++ {
		h := uint64(n)
		for _, w := range words[i : i+n] {
			h = mix(h ^ uint64(uint32(w))) //nolint:gosec // numbers of words are not negative
		}
		out = append(out, h)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sign makes the signature of a text from its pieces.
func sign(pieces []uint64) signature {
	var s signature
	for i := range s {
		s[i] = ^uint32(0)
	}
	for _, p := range pieces {
		a, b := mix(p), mix(p^0x9e3779b97f4a7c15)|1
		for i := range s {
			s[i] = min(s[i], uint32(a>>32)) //nolint:gosec // the upper half fits
			a += b
		}
	}
	return s
}

// agree is the share of equal values of two signatures.
func agree(a, b *signature) float64 {
	n := 0
	for i := range a {
		if a[i] == b[i] {
			n++
		}
	}
	return float64(n) / float64(len(a))
}

// shareOf is the share of the pieces of two wordings that both have.
func shareOf(a, b []uint64) float64 {
	both := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch cmp.Compare(a[i], b[j]) {
		case -1:
			i++
		case 1:
			j++
		default:
			both++
			i++
			j++
		}
	}
	return float64(both) / float64(max(1, len(a)+len(b)-both))
}

// sets joins things into sets.
type sets []int

// newSets starts with every thing on its own.
func newSets(n int) sets {
	s := make(sets, n)
	for i := range s {
		s[i] = i
	}
	return s
}

// of is the thing that stands for the set of another.
func (s sets) of(i int) int {
	for s[i] != i {
		s[i] = s[s[i]]
		i = s[i]
	}
	return i
}

// join makes one set of two. The earliest thing stands for it.
func (s sets) join(a, b int) {
	a, b = s.of(a), s.of(b)
	s[max(a, b)] = min(a, b)
}

// chunk is how many small pieces of work a processor takes at a time.
const chunk = 32

// each runs a piece of work for 0 to n-1 on all processors. When one panics, so does the caller, who may recover.
func each(n int, do func(i int)) {
	var wg sync.WaitGroup
	var failed atomic.Pointer[any]
	defer func() {
		if x := failed.Load(); x != nil {
			panic(*x)
		}
	}()
	var next atomic.Int64
	size := 1
	if n > 100*chunk {
		size = chunk
	}
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			defer func() {
				if x := recover(); x != nil {
					failed.CompareAndSwap(nil, &x)
				}
			}()
			for {
				end := int(next.Add(int64(size)))
				for i := end - size; i < min(end, n); i++ {
					do(i)
				}
				if end >= n {
					return
				}
			}
		})
	}
	wg.Wait()
}

const (
	looked  = 64   // the newest families of one band that are looked at
	related = 16   // the families that one is related to at most
	little  = 0.08 // the least share in common that makes two families related
)

// lookup finds the families whose first wording may be like another one.
type lookup struct {
	sigs []signature
	last map[uint64]int32 // the newest family with a part of a signature
	prev [][bands]int32   // the one before it, for each part, -1 for none
}

// newLookup starts empty.
func newLookup() *lookup { return &lookup{last: map[uint64]int32{}} }

// partOf is a part of a signature as a key.
func partOf(s *signature, band int) uint64 {
	h := uint64(band)
	for _, v := range s[band*rows : (band+1)*rows] {
		h = mix(h<<32 ^ h>>32 ^ uint64(v))
	}
	return h
}

// add takes in the first wording of the next family.
func (l *lookup) add(s signature) {
	at := int32(len(l.sigs)) //nolint:gosec // few
	var before [bands]int32
	for b := range bands {
		k := partOf(&s, b)
		was, ok := l.last[k]
		if !ok {
			was = -1
		}
		before[b], l.last[k] = was, at
	}
	l.sigs, l.prev = append(l.sigs, s), append(l.prev, before)
}

// likeness is a family and the share it has in common.
type likeness struct {
	family int
	share  float64
}

// like finds the families that have something in common with a wording, the most alike first, and of equal ones the
// oldest.
func (l *lookup) like(s *signature) []likeness {
	seen := map[int32]bool{}
	var out []likeness
	for b := range bands {
		at, ok := l.last[partOf(s, b)]
		for n := 0; ok && at >= 0 && n < looked; n++ {
			if !seen[at] {
				seen[at] = true
				if v := agree(&l.sigs[at], s); v >= little {
					out = append(out, likeness{int(at), v})
				}
			}
			at = l.prev[at][b]
		}
	}
	slices.SortFunc(out, func(a, b likeness) int {
		return cmp.Or(cmp.Compare(b.share, a.share), cmp.Compare(a.family, b.family))
	})
	return out[:min(len(out), related)]
}

// Patterns: texts that share most of their words. Texts come one at a time, and each finds its place without the others
// being read again:
//
//  1. Numbers, ids and codes become blanks. What is left is the wording, and equal wordings are one.
//  2. A new wording joins the family whose first wording is the most alike, or starts a family.
//  3. In a family, a word that changes while the words around it stay is a blank too, such as a user's name. Wordings
//     that are equal then are one leaf.
//  4. The distance of two leaves is the share of their pieces that only one of them has. Rare pieces count for more, so
//     the lines that every error report has do not make two errors alike.
//  5. Each family has a tree of its leaves, and the families are linked by one above.
//
// Comparing with the first wording only is what keeps families apart. If any two alike wordings went together, a chain
// of small steps would join errors that have nothing in common but the server they ran on.

// Patterner finds how alike texts are by their words.
type Patterner interface {
	// Wording is a text as it is compared: its words with a mark for what varies. Equal wordings are kept once.
	Wording(text string) string
	// Open starts a collection of wordings.
	Open() Collection
}

// Collection takes in wordings one at a time.
type Collection interface {
	// Add takes in a wording and numbers it, from 0 on.
	Add(wording string) int
	// Weigh says how many texts have a wording now. One that no text has any more is forgotten.
	Weigh(wording, texts int)
	// Forest is how far the wordings are apart. It works out only what changed since the last call.
	Forest() *Forest
}

// Patterns is the stage that finds texts with the same wording.
var Patterns = algo.NewStage[struct{}, Patterner]("patterns", "shared_words")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Patterns, "shared_words", "Blanks out what varies, then compares the runs of words that texts "+
		"share. Calls no model.", SharedWords{Run: 3, Varied: 5, Words: 500, Compared: 400, Alike: 0.5},
		func(_ struct{}, c SharedWords) (Patterner, error) { return c, nil }, algo.Label{Title: "Shared words"})
}

// SharedWords compares texts by the runs of words they share.
type SharedWords struct {
	Run      int     `json:"run"`      // the words in a run
	Varied   int     `json:"varied"`   // a place with this many different words is a blank
	Words    int     `json:"words"`    // the words of a text that are read
	Compared int     `json:"compared"` // the wordings of one family that are compared pair by pair
	Alike    float64 `json:"alike"`    // the word pairs that a wording shares with the first of its family
}

// Check refuses values that cannot work.
func (c SharedWords) Check() error {
	if c.Run < 1 || c.Varied < 2 || c.Words < 1 || c.Compared < 2 || c.Compared > 5000 {
		return fmt.Errorf("run and words must be at least 1, varied at least 2, and compared from 2 to 5000")
	}
	if !(c.Alike > 0 && c.Alike <= 1) {
		return fmt.Errorf("alike must be above 0 and at most 1")
	}
	return nil
}

// Wording is a text with a mark for what varies.
func (c SharedWords) Wording(text string) string {
	var b strings.Builder
	last := false
	for _, t := range textutil.FormTokens(text, c.Words) {
		if t.Varies && last {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		last = t.Varies
		if last {
			b.WriteString(blankMark)
		} else {
			b.WriteString(t.Key)
		}
	}
	return b.String()
}

// Open starts a collection.
func (c SharedWords) Open() Collection {
	return &shared{c: c, words: newWords(), near: newLookup(), tally: newTally()}
}

// Leaf is one wording: the texts that are equal once what varies is blank.
type Leaf struct {
	Texts int     // how many
	Words []int32 // with Blank for what varies

	family, at int // where it is
}

// member is a wording as it came.
type member struct {
	words  []int32
	texts  int
	family int32
	leaf   int32 // in its family, -1 for none
}

// shared is a collection of wordings.
type shared struct {
	c        SharedWords
	words    *Words
	members  []member
	families []*family
	near     *lookup
	tally    *groupingTally
	texts    int
	stale    []int // families that changed since the last forest
	weighed  int   // the texts at the last time that every family was measured
}

// Add puts a wording into a family.
func (b *shared) Add(wording string) int {
	var ws []int32
	for w := range strings.FieldsSeq(wording) {
		id := Blank
		if w != blankMark {
			id = b.words.add(w)
		}
		ws = put(ws, id)
	}
	n := len(b.members)
	pairs := piecesOf(ws, 2)
	sig := sign(pairs)
	like := b.near.like(&sig)
	at := b.home(pairs, like)
	if at < 0 {
		at = len(b.families)
		b.families = append(b.families, &family{by: relatives(like), first: n})
		b.near.add(sig)
	}
	b.members = append(b.members, member{words: slices.Clip(ws), family: int32(at), leaf: -1}) //nolint:gosec // few
	f := b.families[at]
	f.members = append(f.members, n)
	f.learn(b, n)
	b.touch(at)
	return n
}

// checked is how many families a wording is compared with word for word before it joins one.
const checked = 4

// home is the family that a wording belongs to, -1 for none. The signatures only estimate how alike two wordings are.
func (b *shared) home(pairs []uint64, like []likeness) int {
	best, at := b.c.Alike, -1
	for _, l := range like[:min(len(like), checked)] {
		share := l.share
		if first := b.members[b.families[l.family].first].words; first != nil {
			share = shareOf(pairs, piecesOf(first, 2))
		}
		if share >= best && (at < 0 || share > best) {
			best, at = share, l.family
		}
	}
	return at
}

// Weigh says how many texts have a wording.
func (b *shared) Weigh(wording, texts int) {
	m := &b.members[wording]
	if m.texts == texts {
		return
	}
	b.texts += texts - m.texts
	m.texts = texts
	if texts == 0 {
		f := b.families[m.family]
		f.members = slices.DeleteFunc(f.members, func(i int) bool { return i == wording })
		m.words, m.leaf, f.seen = nil, -1, nil
	}
	b.touch(int(m.family))
}

// touch notes that a family changed.
func (b *shared) touch(family int) {
	if f := b.families[family]; !f.stale {
		f.stale = true
		b.stale = append(b.stale, family)
	}
}

// Forest brings the families that changed up to date and links all of them. What a piece counts depends on all texts,
// so when these have doubled, every family is measured again.
func (b *shared) Forest() *Forest {
	if b.texts > 2*b.weighed {
		b.weighed = b.texts
		for i := range b.families {
			b.touch(i)
		}
	}
	slices.Sort(b.stale)
	was := make([][]Leaf, len(b.stale))
	each(len(b.stale), func(i int) {
		f := b.families[b.stale[i]]
		was[i] = f.leaves
		f.fold(b)
	})
	for i, at := range b.stale {
		b.count(was[i], -1)
		b.count(b.families[at].leaves, 1)
	}
	each(len(b.stale), func(i int) { b.families[b.stale[i]].grow(b) })
	b.relate()
	for _, at := range b.stale {
		b.families[at].stale = false
	}
	b.stale = b.stale[:0]
	return b.plant()
}

// count adds the pieces of leaves to the tally, or takes them out.
func (b *shared) count(leaves []Leaf, times int) {
	for i := range leaves {
		b.tally.add(piecesOf(leaves[i].Words, b.c.Run), times*leaves[i].Texts)
	}
}

// relate measures the distance of families to those that they have something in common with.
func (b *shared) relate() {
	each(len(b.families), func(i int) {
		f := b.families[i]
		for k := range f.by {
			g := b.families[f.by[k].to]
			if (f.stale || g.stale) && len(f.leaves) > 0 && len(g.leaves) > 0 {
				f.by[k].at = b.apart(f.leaves[0].Words, g.leaves[0].Words)
			}
		}
	})
}

// apart is the distance of two wordings.
func (b *shared) apart(x, y []int32) float32 {
	return b.tally.apart(b.tally.weighted(piecesOf(x, b.c.Run)), b.tally.weighted(piecesOf(y, b.c.Run)))
}

// family is wordings that are alike enough to be compared pair by pair.
type family struct {
	first   int // the wording it started with
	members []int
	seen    map[[3]int32][]int32 // the words found between others, once there are enough wordings to learn from
	by      []relation           // the older families it has something in common with
	leaves  []Leaf               // the most frequent first
	d       square
	joints  []joint
	stale   bool
}

// learn notes which words of a wording stand between which others.
func (f *family) learn(b *shared, n int) {
	if len(f.members) < b.c.Varied {
		return
	}
	in := []int{n}
	if f.seen == nil {
		f.seen, in = map[[3]int32][]int32{}, f.members
	}
	for _, m := range in {
		ws := b.members[m].words
		for i, w := range ws {
			k := around(ws, i)
			if had := f.seen[k]; len(had) < b.c.Varied && !slices.Contains(had, w) {
				f.seen[k] = append(had, w)
			}
		}
	}
}

// around are the word before a place and the two behind it, -1 beyond the ends.
func around(words []int32, i int) [3]int32 {
	k := [3]int32{-1, -1, -1}
	if i > 0 {
		k[0] = words[i-1]
	}
	copy(k[1:], words[i+1:min(i+3, len(words))])
	return k
}

// fold makes the leaves: what varies is blank, and equal wordings are one. Of more leaves than can be compared, the
// rare ones go to the most alike of the others. After a wording left, what varies is learned again from the others.
func (f *family) fold(b *shared) {
	if f.seen == nil && len(f.members) > 0 {
		f.learn(b, f.members[0])
	}
	if len(f.members) == 1 {
		m := &b.members[f.members[0]]
		m.leaf, f.leaves = 0, []Leaf{{Texts: m.texts, Words: m.words}}
		return
	}
	var leaves []Leaf
	at := map[string]int32{}
	for _, m := range f.members {
		x := &b.members[m]
		ws := f.blanked(x.words, b.c.Varied)
		k := groupingKeyOf(ws)
		i, ok := at[k]
		if !ok {
			i = int32(len(leaves)) //nolint:gosec // few
			at[k], leaves = i, append(leaves, Leaf{Words: ws})
		}
		leaves[i].Texts += x.texts
		x.leaf = i
	}
	order := make([]int, len(leaves))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(leaves[j].Texts, leaves[i].Texts) })
	kept := order[:min(len(order), b.c.Compared)]
	to := f.adopt(b, leaves, kept, order[len(kept):])
	f.leaves = make([]Leaf, len(kept))
	for i, o := range kept {
		f.leaves[i], to[o] = Leaf{Words: leaves[o].Words}, int32(i) //nolint:gosec // few
	}
	for _, m := range f.members {
		x := &b.members[m]
		x.leaf = to[x.leaf]
		f.leaves[x.leaf].Texts += x.texts
	}
}

// blanked is a wording with a blank in each place where the family has many different words.
func (f *family) blanked(words []int32, varied int) []int32 {
	if f.seen == nil {
		return words
	}
	out := make([]int32, 0, len(words))
	for i, w := range words {
		if len(f.seen[around(words, i)]) >= varied {
			w = Blank
		}
		out = put(out, w)
	}
	return slices.Clip(out)
}

// adopt finds the most alike of the kept leaves for each of the rest. It returns a place for every leaf.
func (f *family) adopt(b *shared, leaves []Leaf, kept, rest []int) []int32 {
	to := make([]int32, len(leaves))
	if len(rest) == 0 {
		return to
	}
	sigs := make([]signature, len(kept))
	for i, l := range kept {
		sigs[i] = sign(piecesOf(leaves[l].Words, b.c.Run))
	}
	each(len(rest), func(i int) {
		sig, best := sign(piecesOf(leaves[rest[i]].Words, b.c.Run)), -1.0
		for k := range sigs {
			if v := agree(&sigs[k], &sig); v > best {
				best, to[rest[i]] = v, int32(k) //nolint:gosec // few
			}
		}
	})
	return to
}

// groupingKeyOf is a wording as the key of a map.
func groupingKeyOf(words []int32) string {
	key := make([]byte, 0, 4*len(words))
	for _, w := range words {
		key = append(key, byte(w), byte(w>>8), byte(w>>16), byte(w>>24)) //nolint:gosec // the bytes of a number
	}
	return string(key)
}

// grow measures the leaves and links them.
func (f *family) grow(b *shared) {
	n := len(f.leaves)
	if n < 2 {
		f.d, f.joints = square{}, nil
		return
	}
	f.d = newSquare(n)
	ps, weight := make([][]piece, n), make([]float64, n)
	for i, l := range f.leaves {
		ps[i], weight[i] = b.tally.weighted(piecesOf(l.Words, b.c.Run)), float64(l.Texts)
	}
	each(n, func(i int) {
		for j := range i {
			f.d.row(i)[j] = b.tally.apart(ps[i], ps[j])
		}
	})
	for i := range n {
		for j := range i {
			f.d.row(j)[i] = f.d.row(i)[j]
		}
	}
	f.joints = link(f.d, weight)
}

// height is the distance at which all leaves of a family are one group.
func (f *family) height() float32 {
	if len(f.joints) == 0 {
		return 0
	}
	return f.joints[len(f.joints)-1].at
}

// between is the distance of two leaves of a family.
func (f *family) between(i, j int) float32 {
	if i == j {
		return 0
	}
	return f.d.row(i)[j]
}

// Forest holds the wordings of many texts and how far apart they are.
type Forest struct {
	Words  *Words
	Leaves []*Leaf
	Of     []int // the leaf of each wording, -1 for one that no text has
	Texts  int

	b      *shared
	blocks []block
	joints []joint
}

// block is the leaves of a family that are in one part, which follow each other. A forest that was not split has one
// part.
type block struct {
	part, family, first, n int
}

// plant numbers the leaves of all families and links the families.
func (b *shared) plant() *Forest {
	f := &Forest{Words: b.words, Texts: b.texts, b: b, Of: make([]int, len(b.members))}
	first := make([]int, len(b.families))
	for i, x := range b.families {
		first[i] = len(f.Leaves)
		if len(x.leaves) > 0 {
			f.blocks = append(f.blocks, block{0, i, first[i], len(x.leaves)})
		}
		for k := range x.leaves {
			l := &x.leaves[k]
			l.family, l.at = i, k
			f.Leaves = append(f.Leaves, l)
		}
	}
	for i, m := range b.members {
		f.Of[i] = -1
		if m.leaf >= 0 {
			f.Of[i] = first[m.family] + int(m.leaf)
		}
	}
	f.joints = linkFamilies(b.families)
	return f
}

// Between is the distance of two leaves.
func (f *Forest) Between(a, b int) float64 {
	x, y := f.Leaves[a], f.Leaves[b]
	if x.family == y.family {
		return float64(f.b.families[x.family].between(x.at, y.at))
	}
	return float64(f.b.apart(x.Words, y.Words))
}

// Places on a plane: things of which only the distances are known are drawn so that close ones are close together. A
// plane cannot show all distances as they are, so the picture is the best that two directions can do.

// At is a place on the plane.
type At struct{ X, Y float64 }

// Placer finds places for things from the distances between them. The same distances always give the same places.
type Placer interface {
	Place(apart [][]float64) []At
}

// Plane is the stage that places clusters.
var Plane = algo.NewStage[struct{}, Placer]("cluster_map", "stress")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Plane, "stress", "Places clusters on a plane and moves them until the distances in the picture are "+
		"as close as they can be to the real ones. Calls no model.", Stress{Rounds: 60},
		func(_ struct{}, s Stress) (Placer, error) { return s, nil })
}

// Stress is multidimensional scaling: it starts from the two directions in which the things differ the most, and then
// moves every thing to where the others want it (SMACOF).
type Stress struct {
	Rounds int `json:"rounds"` // how often everything is moved
}

// Place finds the places.
func (s Stress) Place(apart [][]float64) []At {
	at := directions(apart)
	for range s.Rounds {
		at = moveAll(apart, at)
	}
	return at
}

// moveAll moves every thing to the mean of the places where each other one wants it (a Guttman transform).
func moveAll(apart [][]float64, at []At) []At {
	n := len(at)
	out := make([]At, n)
	for i := range at {
		for j := range at {
			dx, dy := at[i].X-at[j].X, at[i].Y-at[j].Y
			if d := math.Hypot(dx, dy); d > 1e-9 {
				out[i].X += at[j].X + dx*apart[i][j]/d
				out[i].Y += at[j].Y + dy*apart[i][j]/d
			} else {
				out[i].X += at[j].X
				out[i].Y += at[j].Y
			}
		}
		out[i].X /= float64(n)
		out[i].Y /= float64(n)
	}
	return out
}

// directions are the places along the two directions in which the things differ the most (classical scaling).
func directions(apart [][]float64) []At {
	n := len(apart)
	b, mean, all := make([][]float64, n), make([]float64, n), 0.0
	for i := range b {
		b[i] = make([]float64, n)
		for j, d := range apart[i] {
			b[i][j] = -d * d / 2
			mean[i] += b[i][j] / float64(n)
		}
		all += mean[i] / float64(n)
	}
	for i := range b {
		for j := range b[i] {
			b[i][j] += all - mean[i] - mean[j]
		}
	}
	out := make([]At, n)
	x := strongest(b, nil)
	y := strongest(b, x)
	for i := range out {
		out[i] = At{x[i], y[i]}
	}
	return out
}

// strongest is the main direction of a symmetric matrix, scaled by its strength (power iteration). It stays at a right
// angle to another one.
func strongest(b [][]float64, besides []float64) []float64 {
	v := make([]float64, len(b))
	for i := range v {
		v[i] = math.Cos(float64(i*i)+1) + 0.01*float64(i%7)
	}
	strength := 0.0
	for range 100 {
		remove(v, besides)
		strength = length(v)
		if strength < 1e-12 {
			clear(v)
			return v
		}
		next := make([]float64, len(v))
		for i := range b {
			for j, x := range v {
				next[i] += b[i][j] * x / strength
			}
		}
		v = next
	}
	remove(v, besides)
	if strength = length(v); strength < 1e-12 {
		clear(v)
		return v
	}
	by := math.Sqrt(strength) / strength
	if largest := slices.MaxFunc(v, func(a, b float64) int {
		return cmp.Compare(math.Abs(a), math.Abs(b))
	}); largest < 0 {
		by = -by
	}
	for i := range v {
		v[i] *= by
	}
	return v
}

// remove takes the part of a vector away that goes in the direction of another one.
func remove(v, besides []float64) {
	l := length(besides)
	if l < 1e-12 {
		return
	}
	dot := 0.0
	for i := range v {
		dot += v[i] * besides[i] / l
	}
	for i := range v {
		v[i] -= dot * besides[i] / l
	}
}

// length is the length of a vector.
func length(v []float64) float64 {
	sum := 0.0
	for _, x := range v {
		sum += x * x
	}
	return math.Sqrt(sum)
}

// Apart are the distances between vectors, each to each.
func Apart(vs []Vector, dims int) [][]float64 {
	out := make([][]float64, len(vs))
	for i := range out {
		out[i] = make([]float64, len(vs))
	}
	each(len(vs), func(i int) {
		full := make([]float32, dims)
		vs[i].addTo(full, 1)
		for j := i + 1; j < len(vs); j++ {
			out[i][j] = min(1, max(0, 1-vs[j].Dot(full)))
		}
	})
	for i := range out {
		for j := range i {
			out[i][j] = out[j][i]
		}
	}
	return out
}

// Splitting a forest: the texts are in parts already, such as those of one customer each, and the groups are to stay
// inside them. The wordings and their distances are those of all texts, so nothing is measured again.

// Share is how many texts with the wording of a leaf are in a part.
type Share struct {
	Part, Leaf, Texts int
}

// Split makes a forest of the texts that are in parts, and leaves out the others. A wording that is in several parts
// is a leaf in each of them. The leaves are in the order that the shares are put in, those of one part together.
func (f *Forest) Split(shares []Share) *Forest {
	slices.SortFunc(shares, func(a, b Share) int {
		return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.Leaf, b.Leaf))
	})
	out := &Forest{Words: f.Words, b: f.b, joints: f.joints, Leaves: make([]*Leaf, len(shares))}
	for i, s := range shares {
		l := *f.Leaves[s.Leaf]
		l.Texts = s.Texts
		out.Leaves[i], out.Texts = &l, out.Texts+s.Texts
		if n := len(out.blocks); n > 0 && out.blocks[n-1].part == s.Part && out.blocks[n-1].family == l.family {
			out.blocks[n-1].n++
			continue
		}
		out.blocks = append(out.blocks, block{s.Part, l.family, i, 1})
	}
	return out
}

// What a piece is worth when two wordings are compared: the fewer texts have it, the more it says. The counts are kept
// in a table of fixed size, so that a million different texts need no more room for them than a hundred. Two pieces
// may share a place in it, which makes one of them count for a little less than it should.

const (
	tallyBits = 22
	tallySize = 1 << tallyBits
)

// groupingTally counts in how many texts each piece is.
type groupingTally struct {
	n     []int32
	texts int
}

// newTally starts with no texts.
func newTally() *groupingTally { return &groupingTally{n: make([]int32, tallySize)} }

// groupingPlaces are the two places of a piece. The lower count of both is the better one.
func groupingPlaces(p uint64) (uint64, uint64) { return p % tallySize, p >> (64 - tallyBits) }

// add counts the pieces of some texts with the same wording, or takes them out when texts is below 0.
func (t *groupingTally) add(pieces []uint64, texts int) {
	t.texts += texts
	for _, p := range pieces {
		i, j := groupingPlaces(p)
		t.n[i] += int32(texts) //nolint:gosec // at most the number of documents
		if i != j {
			t.n[j] += int32(texts) //nolint:gosec // at most the number of documents
		}
	}
}

// piece is a run of words and what it counts.
type piece struct {
	hash  uint64
	worth float64
}

// weighted says what each piece counts.
func (t *groupingTally) weighted(pieces []uint64) []piece {
	out := make([]piece, len(pieces))
	for k, p := range pieces {
		i, j := groupingPlaces(p)
		out[k] = piece{p, math.Log(1 + float64(t.texts)/float64(max(1, min(t.n[i], t.n[j]))))}
	}
	return out
}

// apart is the distance of two wordings by their sorted pieces: 0 for the same, 1 for nothing in common.
func (t *groupingTally) apart(a, b []piece) float32 {
	both, all := 0.0, 0.0
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || i < len(a) && a[i].hash < b[j].hash:
			all += a[i].worth
			i++
		case i == len(a) || b[j].hash < a[i].hash:
			all += b[j].worth
			j++
		default:
			both += a[i].worth
			all += a[i].worth
			i++
			j++
		}
	}
	if all == 0 {
		return 0
	}
	return float32(1 - both/all)
}

// Topics: texts that mean about the same, found from one vector per text. The vectors come from an embedding model, or
// from the words of the texts when there is none.
//
// The number of topics is the caller's choice. Suggest tries several numbers and names the one whose topics stand
// apart the clearest.

// Vector is a vector of length one, in one of three forms. At and Val hold the values that are not zero, and where they
// are. Val alone holds one for every place. Small holds one for every place in a byte, as parts of Unit, which needs a
// quarter of the room and is what a corpus keeps.
type Vector struct {
	At    []int32
	Val   []float32
	Small []int8
	Unit  float32
}

// unit scales a vector to length one. A vector of zeros stays one.
func (v Vector) unit() Vector {
	scale(v.Val)
	return v
}

// scale gives values length one.
func scale(v []float32) {
	sum := 0.0
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	by := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= by
	}
}

// Dense is a vector with a value for every place, scaled to length one.
func Dense(v []float32) Vector { return Vector{Val: slices.Clone(v)}.unit() }

// Shrink writes values as a small vector of length one.
func Shrink(v []float32) Vector {
	v = Dense(v).Val
	most := float32(0)
	for _, x := range v {
		most = max(most, x, -x)
	}
	out := Vector{Small: make([]int8, len(v)), Unit: most / math.MaxInt8}
	if most == 0 {
		return out
	}
	for i, x := range v {
		out.Small[i] = int8(math.Round(float64(x / out.Unit)))
	}
	return out
}

// Empty tells whether a vector has no values, because its text has yet to be read.
func (v Vector) Empty() bool { return len(v.Val) == 0 && len(v.Small) == 0 }

// Full is a vector with a value for every place.
func (v Vector) Full() []float32 {
	out := make([]float32, len(v.Small))
	for i, x := range v.Small {
		out[i] = float32(x) * v.Unit
	}
	return out
}

// Dot multiplies a vector with one that has a value for every place.
func (v Vector) Dot(c []float32) float64 {
	sum := float32(0)
	if v.At != nil {
		for i, at := range v.At {
			sum += v.Val[i] * c[at]
		}
		return float64(sum)
	}
	if v.Small != nil {
		c = c[:len(v.Small)]
		for i, x := range v.Small {
			sum += float32(x) * c[i]
		}
		return float64(sum * v.Unit)
	}
	c = c[:len(v.Val)]
	for i, x := range v.Val {
		sum += x * c[i]
	}
	return float64(sum)
}

// addTo adds a vector to a sum, by times.
func (v Vector) addTo(sum []float32, by float32) {
	if v.At != nil {
		for i, at := range v.At {
			sum[at] += by * v.Val[i]
		}
		return
	}
	for i, x := range v.Small {
		sum[i] += by * v.Unit * float32(x)
	}
	for i, x := range v.Val {
		sum[i] += by * x
	}
}

// Points are the texts to put into topics.
type Points struct {
	Vectors []Vector
	Dims    int
	Texts   []int // how many texts each stands for
}

// pull is how strongly a point draws the centre of its topic.
func (p Points) pull(i int) float32 { return float32(pull(p.Texts[i])) }

// some are at most n of the points that have a vector. Which ones hangs on their vectors only, so that nearly the same
// are taken again after a few points came. None is small, because they are compared many times.
func (p Points) some(n int) Points {
	type ranked struct {
		at   int
		rank uint64
	}
	var have []ranked
	for i, v := range p.Vectors {
		if !v.Empty() {
			have = append(have, ranked{i, v.rank()})
		}
	}
	if len(have) > n {
		slices.SortFunc(have, func(a, b ranked) int {
			return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.at, b.at))
		})
		have = have[:n]
	}
	out := Points{Dims: p.Dims}
	for _, h := range have {
		v := p.Vectors[h.at]
		if v.Small != nil {
			v = Vector{Val: v.Full()}
		}
		out.Vectors, out.Texts = append(out.Vectors, v), append(out.Texts, p.Texts[h.at])
	}
	return out
}

// rank is a number made of the places of a vector, or of its first values. It looks random and is always the same.
func (v Vector) rank() uint64 {
	h := uint64(len(v.At))
	for _, at := range v.At {
		h = mix(h ^ uint64(uint32(at))) //nolint:gosec // places are not negative
	}
	for _, x := range v.Small[:min(len(v.Small), 64)] {
		h = mix(h ^ uint64(uint8(x))) //nolint:gosec // the bits of a value
	}
	return h
}

// Assign is the nearest centre of every point.
func (p Points) Assign(centres [][]float32) []int {
	of := make([]int, len(p.Vectors))
	each(len(of), func(i int) { of[i], _ = Closest(p.Vectors[i], centres) })
	return of
}

// Complete gives the points without a vector the topic whose texts are worded the most like them. words has the same
// points as vectors of words.
func (p Points) Complete(words Points, of []int, topics int) {
	var missing []int
	own := Points{Dims: words.Dims}
	var in []int
	for i, v := range p.Vectors {
		if v.Empty() {
			missing = append(missing, i)
			continue
		}
		own.Vectors, own.Texts = append(own.Vectors, words.Vectors[i]), append(own.Texts, words.Texts[i])
		in = append(in, of[i])
	}
	if len(missing) == 0 || len(in) == 0 {
		return
	}
	centres := sumsOf(own, in, topics)
	for _, i := range missing {
		of[i], _ = Closest(words.Vectors[i], centres)
	}
}

// Topicer finds the centres of topics.
type Topicer interface {
	// Centres looks for a number of topics from the start. It may find fewer.
	Centres(p Points, topics int) [][]float32
	// Move brings centres up to date after points came or went. It also tells how well they fit, from 0 to 1.
	Move(p Points, centres [][]float32) ([][]float32, float64)
}

// Topics is the stage that groups texts by meaning.
var Topics = algo.NewStage[struct{}, Topicer]("topics", "kmeans")

// init registers the algorithms of the stage.
func init() {
	algo.Register(Topics, "kmeans", "Makes several small groups for each topic, merges the closest, and moves the "+
		"centres until every text is with the nearest one. Calls no model.",
		KMeans{Restarts: 2, Rounds: 25, Sample: 4000, Small: 4},
		func(_ struct{}, c KMeans) (Topicer, error) { return c, nil }, algo.Label{Title: "K-means"})
}

// KMeans is spherical k-means: the angle between vectors is their distance.
type KMeans struct {
	Restarts int `json:"restarts"` // tries with other first centres, of which the best counts
	Rounds   int `json:"rounds"`   // at most this many moves of the centres
	Sample   int `json:"sample"`   // the texts that move the centres when there are more
	Small    int `json:"small"`    // the small groups that are made for each topic and then merged, 1 for none
}

// Check refuses values that cannot work.
func (c KMeans) Check() error {
	if c.Restarts < 1 || c.Rounds < 1 || c.Sample < 10 || c.Small < 1 {
		return fmt.Errorf("restarts, rounds and small must be at least 1, and sample at least 10")
	}
	return nil
}

// Centres finds the centres. The same points always give the same ones.
func (c KMeans) Centres(p Points, topics int) [][]float32 {
	p = p.some(c.Sample)
	topics = min(topics, len(p.Vectors))
	if topics < 1 {
		return nil
	}
	tries, fit := make([][][]float32, c.Restarts), make([]float64, c.Restarts)
	each(c.Restarts, func(i int) {
		r := rand.New(rand.NewPCG(uint64(i), uint64(topics))) //nolint:gosec // it must repeat, not be secret
		tries[i], fit[i] = c.settle(p, c.first(p, topics, r), c.Rounds)
	})
	best := 0
	for i := range fit {
		if fit[i] > fit[best] {
			best = i
		}
	}
	return tries[best]
}

// first are the centres to begin with.
func (c KMeans) first(p Points, topics int, r *rand.Rand) [][]float32 {
	small := min(topics*c.Small, len(p.Vectors)/fewestInSmall)
	if small <= topics {
		return starts(p, topics, r)
	}
	centres, _ := c.settle(p, starts(p, small, r), smallRounds)
	return merged(p, centres, topics)
}

// Move goes on from known centres, so that a topic stays the same topic while its documents change.
func (c KMeans) Move(p Points, centres [][]float32) ([][]float32, float64) {
	return c.settle(p.some(c.Sample), centres, movedRounds)
}

// movedRounds is how often known centres are moved. They are close to where they belong.
const movedRounds = 3

// settle moves centres until every point is with the nearest one, and tells how well they fit: the mean likeness of a
// point to its centre.
func (c KMeans) settle(p Points, centres [][]float32, rounds int) ([][]float32, float64) {
	of, now, far := make([]int, len(p.Vectors)), make([]int, len(p.Vectors)), make([]float64, len(p.Vectors))
	fit := 0.0
	all := 0.0
	for i := range p.Vectors {
		all += float64(p.pull(i))
	}
	for range rounds {
		moved := false
		fit = 0
		each(len(now), func(i int) { now[i], far[i] = Closest(p.Vectors[i], centres) })
		for i, g := range now {
			moved = moved || g != of[i]
			of[i] = g
			fit += float64(p.pull(i)) * (1 - far[i]) / all
		}
		centres = next(p, of, centres)
		if !moved {
			break
		}
	}
	return centres, fit
}

// starts picks the first centres: each next one is likely far from those before (k-means++).
func starts(p Points, topics int, r *rand.Rand) [][]float32 {
	far := make([]float64, len(p.Vectors))
	for i := range far {
		far[i] = 1
	}
	var out [][]float32
	for len(out) < topics {
		sum := 0.0
		for i := range far {
			sum += far[i] * float64(p.pull(i))
		}
		if sum <= 0 {
			break
		}
		at, left := 0, r.Float64()*sum
		for i := range far {
			if far[i] > 0 {
				at = i
			}
			if left -= far[i] * float64(p.pull(i)); left < 0 {
				break
			}
		}
		c := make([]float32, p.Dims)
		p.Vectors[at].addTo(c, 1)
		out = append(out, c)
		for i, v := range p.Vectors {
			d := max(0, 1-v.Dot(c))
			far[i] = min(far[i], d*d)
		}
		far[at] = 0
	}
	return out
}

// next are the middles of the groups of points. A group without points keeps the centre that it had.
func next(p Points, of []int, had [][]float32) [][]float32 {
	out := sumsOf(p, of, len(had))
	empty := make([]bool, len(had))
	for g := range empty {
		empty[g] = true
	}
	for _, g := range of {
		empty[g] = false
	}
	for g := range out {
		if empty[g] {
			out[g] = had[g]
		}
	}
	return out
}

// centresOf are the middles of the groups of points, nil when a group is empty.
func centresOf(p Points, of []int, groups int) [][]float32 {
	n := make([]int, groups)
	for _, g := range of {
		n[g]++
	}
	if slices.Contains(n, 0) {
		return nil
	}
	return sumsOf(p, of, groups)
}

// sumsOf are the middles of the groups of points. That of an empty group is zero.
func sumsOf(p Points, of []int, groups int) [][]float32 {
	out := make([][]float32, groups)
	for g := range out {
		out[g] = make([]float32, p.Dims)
	}
	for i, v := range p.Vectors {
		v.addTo(out[of[i]], p.pull(i))
	}
	for g := range out {
		scale(out[g])
	}
	return out
}

// Middle is the centre of some points.
func Middle(p Points) []float32 {
	return centresOf(p, make([]int, len(p.Vectors)), 1)[0]
}

// Closest is the nearest centre to a vector, and how far it is.
func Closest(v Vector, centres [][]float32) (int, float64) {
	at, best := 0, math.Inf(1)
	for g, c := range centres {
		if d := 1 - v.Dot(c); d < best {
			at, best = g, d
		}
	}
	return at, max(0, best)
}

// Topic is a group of points.
type Topic struct {
	Points  []int
	Texts   int
	Centre  []float32
	Central int // the point closest to the centre
	Nearest int // the nearest other topic, -1 when there is none
	Measures
}

// measured is about how many points the separation of topics is taken from.
const measured = 5000

// Describe measures topics, given the topic of every point. Topics without points are left out, the largest comes
// first.
func Describe(p Points, of []int, topics int) []Topic {
	in := make([]Topic, topics)
	for i, g := range of {
		in[g].Points = append(in[g].Points, i)
		in[g].Texts += p.Texts[i]
	}
	in = slices.DeleteFunc(in, func(t Topic) bool { return len(t.Points) == 0 })
	slices.SortStableFunc(in, func(a, b Topic) int { return b.Texts - a.Texts })
	sorted := make([]int, len(of))
	for g, t := range in {
		for _, i := range t.Points {
			sorted[i] = g
		}
	}
	centres := centresOf(p, sorted, len(in))
	each(len(in), func(g int) { in[g].centre(p, centres, g) })
	step := max(1, len(p.Vectors)/measured)
	seen := make([]float64, len(in))
	for i, v := range separations(p, sorted, len(in), step) {
		g, n := sorted[i*step], float64(p.Texts[i*step])
		in[g].Separation += v * n
		seen[g] += n
	}
	for g := range in {
		in[g].Separation /= max(1, seen[g])
	}
	return in
}

// Ordered puts topics in the order of a number each has.
func Ordered(all []Topic, by func(Topic) int) []Topic {
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return by(all[a]) - by(all[b]) })
	at, out := make([]int, len(all)), make([]Topic, len(all))
	for i, o := range order {
		at[o], out[i] = i, all[o]
	}
	for i := range out {
		if out[i].Nearest >= 0 {
			out[i].Nearest = at[out[i].Nearest]
		}
	}
	return out
}

// centre fills in what the centres tell of topic g.
func (t *Topic) centre(p Points, centres [][]float32, g int) {
	t.Centre, t.Nearest, t.Gap = centres[g], -1, 1
	best := math.Inf(1)
	for _, i := range t.Points {
		d := max(0, 1-p.Vectors[i].Dot(t.Centre))
		t.Spread += d * float64(p.Texts[i]) / float64(t.Texts)
		if d < best {
			t.Central, best = i, d
		}
	}
	for h, c := range centres {
		if d := max(0, 1-(Vector{Val: c}).Dot(t.Centre)); h != g && (t.Nearest < 0 || d < t.Gap) {
			t.Nearest, t.Gap = h, d
		}
	}
}

// separations are the silhouettes of every step-th point. The mean distance of a point to a topic is its distance
// to the mean of the topic's vectors, so every pair counts although none is compared.
func separations(p Points, of []int, topics, step int) []float64 {
	sums, n := make([][]float32, topics), make([]float64, topics)
	for g := range sums {
		sums[g] = make([]float32, p.Dims)
	}
	for i, v := range p.Vectors {
		v.addTo(sums[of[i]], float32(p.Texts[i]))
		n[of[i]] += float64(p.Texts[i])
	}
	out := make([]float64, (len(p.Vectors)+step-1)/step)
	if topics < 2 {
		return out
	}
	each(len(out), func(k int) {
		i := k * step
		v, own, other := p.Vectors[i], 0.0, math.Inf(1)
		if n[of[i]] < 2 {
			return
		}
		for g, sum := range sums {
			if g == of[i] {
				own = max(0, (n[g]-v.Dot(sum)-(1-v.length()))/(n[g]-1))
			} else {
				other = min(other, max(0, 1-v.Dot(sum)/n[g]))
			}
		}
		out[k] = silhouette(own, other)
	})
	return out
}

// length is the squared length of a vector: one, or zero for a text without a word that counts.
func (v Vector) length() float64 {
	sum := 0.0
	for _, x := range v.Val {
		sum += float64(x) * float64(x)
	}
	for _, x := range v.Small {
		sum += float64(x) * float64(x) * float64(v.Unit) * float64(v.Unit)
	}
	return sum
}

// groupingNumbers are the numbers of topics that Suggest tries.
var groupingNumbers = []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 16, 18, 20, 24, 28, 32, 40}

// groupingTried is how many points Suggest looks at.
const groupingTried = 1200

// Suggest is the number of topics that stand apart the clearest, 1 when there is too little to tell. It tries no more
// than the root of twice the points, because the measure grows on while topics break up into groups too small to name.
func Suggest(p Points, by Topicer) int {
	best, at := math.Inf(-1), 1
	for _, t := range Try(p, by) {
		if t.Separation > best {
			best, at = t.Separation, t.Topics
		}
	}
	return at
}

// Trial is a number of topics and how clearly they stand apart.
type Trial struct {
	Topics     int
	Separation float64
}

// Try measures several numbers of topics on a sample of the points.
func Try(p Points, by Topicer) []Trial {
	most := math.Sqrt(2 * float64(len(p.Vectors)))
	p = p.some(groupingTried)
	var out []Trial
	for _, k := range groupingNumbers {
		if float64(k) > most {
			break
		}
		centres := by.Centres(p, k)
		out = append(out, Trial{k, groupingMean(separations(p, p.Assign(centres), len(centres), 1), p.Texts)})
	}
	return out
}

// groupingMean is the mean over all texts.
func groupingMean(v []float64, texts []int) float64 {
	sum, n := 0.0, 0.0
	for i, x := range v {
		sum += x * float64(texts[i])
		n += float64(texts[i])
	}
	return sum / n
}

// The tree of the texts of one neighbourhood: which two groups are the closest, then the next two, up to one group.
// The distance of two groups is the mean distance of their documents (average linkage). The tree is built once and can
// be cut at any distance at no cost, which is what the detail control does.

// joint is one step of a tree: two leaves whose groups become one at a distance.
type joint struct {
	a, b int
	at   float32
}

// Tree joins a few leaves step by step, the most alike first. A joint names them by their places in the list.
func (f *Forest) Tree(leaves []int) []joint {
	d, weight := newSquare(len(leaves)), make([]float64, len(leaves))
	for i, a := range leaves {
		weight[i] = float64(f.Leaves[a].Texts)
		for j, b := range leaves {
			if i != j {
				d.row(i)[j] = float32(f.Between(a, b))
			}
		}
	}
	return link(d, weight)
}

// square is a table of distances between n things.
type square struct {
	n int
	d []float32
}

// newSquare makes a table of zeros.
func newSquare(n int) square { return square{n, make([]float32, n*n)} }

// row are the distances of one thing.
func (s square) row(i int) []float32 { return s.d[i*s.n : (i+1)*s.n] }

// link builds the tree of the things in a table by following nearest neighbours. weight says how many documents are
// behind each.
func link(d square, weight []float64) []joint {
	c := &chain{d: square{d.n, slices.Clone(d.d)}, w: slices.Clone(weight), live: make([]bool, d.n)}
	for i := range c.live {
		c.live[i] = true
	}
	out := make([]joint, 0, max(d.n-1, 0))
	for len(out) < d.n-1 {
		x, y, at := c.next()
		out = append(out, joint{x, y, at})
		c.merge(x, y)
	}
	slices.SortStableFunc(out, func(p, q joint) int {
		switch {
		case p.at < q.at:
			return -1
		case p.at > q.at:
			return 1
		}
		return 0
	})
	return out
}

// chain follows nearest neighbours until two are each other's nearest.
type chain struct {
	d    square
	w    []float64
	live []bool
	path []int
}

// next finds two groups that are each other's nearest.
func (c *chain) next() (int, int, float32) {
	if len(c.path) == 0 {
		c.path = append(c.path, slices.Index(c.live, true))
	}
	for {
		x, before := c.path[len(c.path)-1], -1
		best := float32(math.Inf(1))
		if len(c.path) > 1 {
			before = c.path[len(c.path)-2]
			best = c.d.row(x)[before]
		}
		y := before
		for j, v := range c.d.row(x) {
			if v < best && j != x && c.live[j] {
				best, y = v, j
			}
		}
		if y == before {
			c.path = c.path[:len(c.path)-2]
			return x, y, best
		}
		c.path = append(c.path, y)
	}
}

// merge puts group x into group y.
func (c *chain) merge(x, y int) {
	all := c.w[x] + c.w[y]
	from, to := c.d.row(x), c.d.row(y)
	for j := range to {
		if c.live[j] && j != x && j != y {
			v := float32((c.w[x]*float64(from[j]) + c.w[y]*float64(to[j])) / all)
			to[j], c.d.row(j)[y] = v, v
		}
	}
	c.w[y], c.live[x] = all, false
}

// Vectors from words alone, for when no embedding model is set up, and the words that tell a topic from the others.

// wordPlaces is how many places a vector of words has. A word has its place by its letters, whatever other words there
// are, so that vectors made today and next month can be compared. Two words may share a place.
const wordPlaces = 1 << 14

// WordVectors makes a vector of each wording from its words, and tells how many places the vectors have. texts says how
// many texts have each wording. A word counts for more the more often the text has it and the fewer texts do. A word of
// one text only says nothing about others and is left out.
func WordVectors(wordings [][]int32, texts []int, words *Words) ([]Vector, int) {
	df, all := frequencies(wordings, texts, words)
	place := make([]int32, len(df))
	for w, n := range df {
		place[w] = -1
		if n > 1 && groupingTelling(words.list[w]) {
			place[w] = groupingPlaceOf(words.list[w])
		}
	}
	out := make([]Vector, len(wordings))
	each(len(wordings), func(i int) {
		v := Vector{At: []int32{}}
		ws := slices.Sorted(slices.Values(wordings[i]))
		for len(ws) > 0 {
			w, n := ws[0], 1
			for n < len(ws) && ws[n] == w {
				n++
			}
			ws = ws[n:]
			if place[w] >= 0 {
				v.At = append(v.At, place[w])
				v.Val = append(v.Val, float32((1+math.Log(float64(n)))*math.Log(all/df[w])))
			}
		}
		out[i] = v.unit()
	})
	return out, wordPlaces
}

// groupingPlaceOf is the place of a word.
func groupingPlaceOf(word string) int32 {
	h := uint64(len(word))
	for _, r := range word {
		h = mix(h ^ uint64(r)) //nolint:gosec // letters have positive numbers
	}
	return int32(h % wordPlaces) //nolint:gosec // it is below the number of places
}

// pull is how much a wording counts: one that a thousand texts have more than one of a single text, but not a thousand
// times.
func pull(texts int) float64 { return 1 + math.Log(float64(texts)) }

// frequencies count how many wordings have each word, by what they count, and what all of them count together.
func frequencies(wordings [][]int32, texts []int, words *Words) ([]float64, float64) {
	df, seen, all := make([]float64, words.Len()), make([]int, words.Len()), 0.0
	for i, ws := range wordings {
		n := pull(texts[i])
		all += n
		for _, w := range ws {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				df[w] += n
			}
		}
	}
	return df, all
}

// counts counts the words of a text.
func counts(words []int32) map[int32]int {
	out := make(map[int32]int, len(words))
	for _, w := range words {
		if w != Blank {
			out[w]++
		}
	}
	return out
}

// groupingTelling tells whether a word can say what a text is about. Latin words of one or two letters rarely do.
func groupingTelling(w string) bool {
	return utf8.RuneCountInString(w) > 2 || len(w) > utf8.RuneCountInString(w)
}

// TellingWords are up to most words for each group of wordings, those that its texts have and the others do not.
func TellingWords(wordings [][]int32, texts, of []int, groups, most int, words *Words) [][]string {
	df, all := frequencies(wordings, texts, words)
	in, size := make([]map[int32]float64, groups), make([]float64, groups)
	for g := range in {
		in[g] = map[int32]float64{}
	}
	seen := make([]int, words.Len())
	for i, ws := range wordings {
		if of[i] < 0 {
			continue
		}
		n := pull(texts[i])
		size[of[i]] += n
		for _, w := range ws {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				in[of[i]][w] += n
			}
		}
	}
	out := make([][]string, groups)
	for g := range out {
		for _, w := range best(in[g], df, size[g], all, most, words) {
			out[g] = append(out[g], w.Text)
		}
	}
	return out
}

// readInGroup is how many words of a text say what it is about when texts are grouped on the spot.
const readInGroup = 300

// GroupTexts puts texts into a number of groups on the spot and keeps nothing. It goes by the vectors, or by the words
// when one of the texts has none. It gives the group of every text, and up to most words that tell each group from the
// others. There may be fewer groups than asked for.
func GroupTexts(by Topicer, texts []string, vectors [][]float32, groups, most int) ([]int, [][]string) {
	words := newWords()
	wordings := make([][]int32, len(texts))
	p := Points{Texts: make([]int, len(texts)), Vectors: make([]Vector, len(texts))}
	for i, text := range texts {
		p.Texts[i] = 1
		for _, t := range textutil.FormTokens(text, readInGroup) {
			if !t.Varies {
				wordings[i] = append(wordings[i], words.add(t.Key))
			}
		}
	}
	if sameLength(vectors, len(texts)) {
		p.Dims = len(vectors[0])
		for i, v := range vectors {
			p.Vectors[i] = Dense(v)
		}
	} else {
		p.Vectors, p.Dims = WordVectors(wordings, p.Texts, words)
	}
	of, n := renumbered(p.Assign(by.Centres(p, groups)))
	return of, TellingWords(wordings, p.Texts, of, n, most, words)
}

// sameLength tells whether there are n vectors, all with the same number of values and none without.
func sameLength(vs [][]float32, n int) bool {
	return n > 0 && len(vs) == n && len(vs[0]) > 0 &&
		!slices.ContainsFunc(vs, func(v []float32) bool { return len(v) != len(vs[0]) })
}

// renumbered gives groups new numbers in the order in which they turn up, so that none is empty, and counts them.
func renumbered(of []int) ([]int, int) {
	now := map[int]int{}
	out := make([]int, len(of))
	for i, g := range of {
		if _, ok := now[g]; !ok {
			now[g] = len(now)
		}
		out[i] = now[g]
	}
	return out, len(now)
}

// Word is a word that tells a group from the others, with the weight of the texts that have it, here and in all.
type Word struct {
	Text    string
	In, All float64
}

// Telling are the words that tell some leaves of a forest from the others, counted in texts. df is in how many texts
// each word is, and all how many texts there are.
func (f *Forest) Telling(leaves []int, df []int, all, most int) []Word {
	in, size, seen := map[int32]float64{}, 0.0, make([]int, f.Words.Len())
	for i, l := range leaves {
		n := float64(f.Leaves[l].Texts)
		size += n
		for _, w := range f.Leaves[l].Words {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				in[w] += n
			}
		}
	}
	everywhere := make([]float64, len(df))
	for w, n := range df {
		everywhere[w] = float64(n)
	}
	return best(in, everywhere, size, float64(all), most, f.Words)
}

// best are the words with the highest share in a group, set against their share in all wordings.
func best(in map[int32]float64, df []float64, size, all float64, most int, words *Words) []Word {
	type scored struct {
		Word
		score float64
	}
	var ws []scored
	for w, n := range in {
		if n < min(size, 2) || !groupingTelling(words.Word(w)) {
			continue
		}
		here, there := n/size, df[w]/all
		ws = append(ws, scored{Word{words.Word(w), n, df[w]}, here * (math.Log(here/there) + 0.1*math.Log(1/there))})
	}
	slices.SortFunc(ws, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.Text, b.Text))
	})
	out := make([]Word, 0, most)
	for _, w := range ws[:min(len(ws), most)] {
		out = append(out, w.Word)
	}
	return out
}
