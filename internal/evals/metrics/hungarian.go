// The linear sum assignment of scipy.optimize.linear_sum_assignment: the shortest augmenting path algorithm of
// scipy's rectangular_lsap.cpp, step for step, so that ties are broken the way the Python reference breaks them.

package metrics

import "math"

// lsap holds the state of one solve over an nr x nc cost matrix with nr <= nc.
type lsap struct {
	nr, nc    int
	cost      []float64
	u, v      []float64
	spc       []float64
	path      []int
	col4row   []int
	row4col   []int
	sr, sc    []bool
	remaining []int
}

// Assign returns the minimum cost assignment of a rectangular matrix as (row, column) pairs, rows ascending.
func Assign(cost [][]float64) [][2]int {
	nr := len(cost)
	if nr == 0 || len(cost[0]) == 0 {
		return nil
	}
	nc := len(cost[0])
	transpose := nc < nr
	flat := make([]float64, 0, nr*nc)
	if transpose {
		for j := range nc {
			for i := range nr {
				flat = append(flat, cost[i][j])
			}
		}
		nr, nc = nc, nr
	} else {
		for _, row := range cost {
			flat = append(flat, row...)
		}
	}
	s := newLsap(nr, nc, flat)
	for cur := range nr {
		s.row(cur)
	}
	out := make([][2]int, nr)
	for i := range nr {
		out[i] = [2]int{i, s.col4row[i]}
		if transpose {
			out[i] = [2]int{s.col4row[i], i}
		}
	}
	if transpose {
		sortPairs(out)
	}
	return out
}

// sortPairs sorts pairs by row.
func sortPairs(p [][2]int) {
	for i := 1; i < len(p); i++ {
		for j := i; j > 0 && p[j][0] < p[j-1][0]; j-- {
			p[j], p[j-1] = p[j-1], p[j]
		}
	}
}

// newLsap allocates the state.
func newLsap(nr, nc int, cost []float64) *lsap {
	s := &lsap{nr: nr, nc: nc, cost: cost, u: make([]float64, nr), v: make([]float64, nc),
		spc: make([]float64, nc), path: make([]int, nc), col4row: make([]int, nr), row4col: make([]int, nc),
		sr: make([]bool, nr), sc: make([]bool, nc), remaining: make([]int, nc)}
	for j := range nc {
		s.path[j], s.row4col[j] = -1, -1
	}
	for i := range nr {
		s.col4row[i] = -1
	}
	return s
}

// row assigns one more row and updates the duals.
func (s *lsap) row(cur int) {
	sink, minVal := s.augment(cur)
	if sink < 0 {
		return
	}
	s.u[cur] += minVal
	for i := range s.nr {
		if s.sr[i] && i != cur {
			s.u[i] += minVal - s.spc[s.col4row[i]]
		}
	}
	for j := range s.nc {
		if s.sc[j] {
			s.v[j] -= minVal - s.spc[j]
		}
	}
	j := sink
	for {
		i := s.path[j]
		s.row4col[j] = i
		s.col4row[i], j = j, s.col4row[i]
		if i == cur {
			break
		}
	}
}

// augment finds the shortest augmenting path from row i and returns its sink and length.
func (s *lsap) augment(i int) (int, float64) {
	minVal := 0.0
	left := s.nc
	for it := range s.nc {
		s.remaining[it] = s.nc - it - 1
		s.sc[it], s.spc[it] = false, math.Inf(1)
	}
	for k := range s.nr {
		s.sr[k] = false
	}
	sink := -1
	for sink == -1 {
		index, lowest := -1, math.Inf(1)
		s.sr[i] = true
		for it := range left {
			j := s.remaining[it]
			r := minVal + s.cost[i*s.nc+j] - s.u[i] - s.v[j]
			if r < s.spc[j] {
				s.path[j], s.spc[j] = i, r
			}
			if s.spc[j] < lowest || (s.spc[j] == lowest && s.row4col[j] == -1) {
				lowest, index = s.spc[j], it
			}
		}
		minVal = lowest
		if math.IsInf(minVal, 1) {
			return -1, 0
		}
		j := s.remaining[index]
		if s.row4col[j] == -1 {
			sink = j
		} else {
			i = s.row4col[j]
		}
		s.sc[j] = true
		left--
		s.remaining[index] = s.remaining[left]
	}
	return sink, minVal
}
