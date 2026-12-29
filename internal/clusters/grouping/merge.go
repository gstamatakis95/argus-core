// Merging: k-means that starts with several small groups for each topic, and then makes the two that are the closest
// one, until as many are left as there are topics. A few centres that begin at a bad place spoil a topic, while a small
// group is nearly always right, and one topic may be made of several small groups that lie side by side.

package grouping

import "math"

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
