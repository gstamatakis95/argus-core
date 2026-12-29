// Cutting the trees at a distance, and what is said about each group that comes out: how alike its texts are, how far
// the nearest other group is, and how clearly it stands apart.

package grouping

import (
	"cmp"
	"math"
	"slices"
)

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
