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
	// Separation compares, for each text, the group it is in with the next best one (the silhouette): 1 is clearly
	// apart, 0 is on the border, below 0 is closer to the other group.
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
	var all []Group
	for _, t := range f.trees {
		before := len(all)
		for _, g := range f.cut(t, float32(distance)) {
			if g.Nearest >= 0 {
				g.Nearest += before
			}
			all = append(all, g)
		}
	}
	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(all[b].Texts, all[a].Texts),
			cmp.Compare(f.Leaves[all[a].Medoid].Texts[0], f.Leaves[all[b].Medoid].Texts[0]))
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

// cut groups the leaves of one tree. Nearest counts within the tree.
func (f *Forest) cut(t *tree, distance float32) []Group {
	s := newSets(len(t.leaves))
	for _, j := range t.joints {
		if j.at > distance {
			break
		}
		s.join(j.a, j.b)
	}
	in := s.groups()
	m := &measuring{f: f, t: t, groups: in, of: make([]int, len(t.leaves))}
	for g, ls := range in {
		for _, l := range ls {
			m.of[l] = g
		}
	}
	return m.all()
}

// measuring works out the measures of the groups of a tree.
type measuring struct {
	f      *Forest
	t      *tree
	groups [][]int // places in the tree
	of     []int
}

// weight is how many texts a leaf stands for.
func (m *measuring) weight(at int) float64 {
	return float64(len(m.f.Leaves[m.t.leaves[at]].Texts))
}

// all measures every group.
func (m *measuring) all() []Group {
	out := make([]Group, len(m.groups))
	mid := make([]int, len(m.groups))
	for g, ls := range m.groups {
		x := Group{Nearest: -1}
		best := math.Inf(1)
		for _, a := range ls {
			sum := 0.0
			for _, b := range ls {
				sum += m.weight(b) * float64(m.t.d.row(a)[b])
			}
			if sum < best {
				best, mid[g] = sum, a
			}
			x.Leaves = append(x.Leaves, m.t.leaves[a])
			x.Texts += len(m.f.Leaves[m.t.leaves[a]].Texts)
		}
		x.Medoid, x.Spread = m.t.leaves[mid[g]], best/float64(x.Texts)
		out[g] = x
	}
	for g := range out {
		out[g].Gap = 1
		for h := range out {
			if d := float64(m.t.d.row(mid[g])[mid[h]]); h != g && d < out[g].Gap {
				out[g].Gap, out[g].Nearest = d, h
			}
		}
	}
	for a := range m.t.leaves {
		g := &out[m.of[a]]
		g.Separation += m.weight(a) / float64(g.Texts) * m.separation(a, out)
	}
	return out
}

// separation is the silhouette of the texts of a leaf. A text on its own has none.
func (m *measuring) separation(a int, groups []Group) float64 {
	own := m.of[a]
	if groups[own].Texts < 2 {
		return 0
	}
	sum := make([]float64, len(groups))
	for b, d := range m.t.d.row(a) {
		sum[m.of[b]] += m.weight(b) * float64(d)
	}
	other := 1.0
	for g := range groups {
		if g != own {
			other = min(other, sum[g]/float64(groups[g].Texts))
		}
	}
	return silhouette(sum[own]/float64(groups[own].Texts-1), other)
}

// silhouette compares the mean distance to the own group with that to the next best.
func silhouette(own, other float64) float64 {
	if m := max(own, other); m > 0 {
		return (other - own) / m
	}
	return 0
}
