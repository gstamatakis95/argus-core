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

// Cut groups the leaves whose mean distance is at most a value. The largest group comes first.
func (f *Forest) Cut(distance float64) []Group {
	m := &measuring{f: f, of: make([]int, len(f.Leaves)), next: make([]float64, len(f.Leaves))}
	s := newSets(len(f.b.families))
	for _, j := range f.joints {
		if j.at <= float32(distance) {
			s.join(j.a, j.b)
		}
	}
	at := make([]int, len(s))
	for i, x := range f.b.families {
		if len(x.leaves) == 0 {
			continue
		}
		if r := s.of(i); r != i {
			m.put(at[r], f.first[i], len(x.leaves))
			continue
		}
		at[i] = len(m.groups)
		m.split(x, f.first[i], float32(distance))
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

// put adds leaves that follow each other to a group.
func (m *measuring) put(group, first, n int) {
	for l := first; l < first+n; l++ {
		m.of[l] = group
		m.groups[group].Leaves = append(m.groups[group].Leaves, l)
	}
}

// split adds the groups that the tree of a family falls into at a distance.
func (m *measuring) split(x *family, first int, distance float32) {
	s := newSets(len(x.leaves))
	for _, j := range x.joints {
		if j.at > distance {
			break
		}
		s.join(j.a, j.b)
	}
	for _, in := range s.groups() {
		g := len(m.groups)
		m.groups = append(m.groups, Group{Leaves: make([]int, 0, len(in))})
		for _, l := range in {
			m.put(g, first+l, 1)
		}
	}
}

// all measures every group.
func (m *measuring) all() {
	each(len(m.groups), func(i int) { m.middle(&m.groups[i]) })
	m.across()
	each(len(m.f.b.families), m.within)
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

// within compares the groups that a family falls into. After it, next holds for each leaf how much farther the nearest
// other group is, as a silhouette.
func (m *measuring) within(i int) {
	x, first := m.f.b.families[i], m.f.first[i]
	var gs []int
	if len(x.leaves) == 0 {
		return
	}
	outside := m.groups[m.of[first]].Gap
	for l := range x.leaves {
		if g := m.of[first+l]; m.groups[g].Medoid == first+l {
			gs = append(gs, g)
		}
	}
	for l := range x.leaves {
		own, other := m.of[first+l], outside
		for _, g := range gs {
			if g == own {
				continue
			}
			d := float64(x.between(l, m.groups[g].Medoid-first))
			other = min(other, d)
			if o := &m.groups[own]; o.Medoid == first+l && d < o.Gap {
				o.Gap, o.Nearest = d, g
			}
		}
		m.next[first+l] = silhouette(m.next[first+l], other)
	}
}

// across compares groups of families that are related.
func (m *measuring) across() {
	for i, x := range m.f.b.families {
		if len(x.leaves) == 0 {
			continue
		}
		for _, r := range x.by {
			if len(m.f.b.families[r.to].leaves) == 0 {
				continue
			}
			a, b, d := m.of[m.f.first[i]], m.of[m.f.first[r.to]], float64(r.at)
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
