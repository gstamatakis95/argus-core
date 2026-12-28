// The tree of the texts of one neighbourhood: which two groups are the closest, then the next two, up to one group.
// The distance of two groups is the mean distance of their documents (average linkage). The tree is built once and can
// be cut at any distance at no cost, which is what the detail control does.

package grouping

import (
	"math"
	"slices"
)

// joint is one step of a tree: two leaves whose groups become one at a distance.
type joint struct {
	a, b int
	at   float32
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
