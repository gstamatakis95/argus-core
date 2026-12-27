// The little linear algebra the learner needs: sparse rows of the design matrix, and the solve and inverse of a
// symmetric positive definite matrix (the penalised Hessian), by Cholesky.

package review

import (
	"math"
	"slices"
)

// sparse is one row of the design matrix: column indices and their values.
type sparse struct {
	idx []int
	val []float64
}

// has tells whether the row holds a column.
func (s *sparse) has(j int) bool {
	return slices.Contains(s.idx, j)
}

// set sets one column of the row, dropping it when the value is zero.
func (s *sparse) set(j int, v float64) {
	for k, i := range s.idx {
		if i == j {
			if v == 0 {
				s.idx = append(s.idx[:k], s.idx[k+1:]...)
				s.val = append(s.val[:k], s.val[k+1:]...)
				return
			}
			s.val[k] = v
			return
		}
	}
	if v != 0 {
		s.idx, s.val = append(s.idx, j), append(s.val, v)
	}
}

// dot is the row times a vector.
func (s sparse) dot(w []float64) float64 {
	out := 0.0
	for k, j := range s.idx {
		out += s.val[k] * w[j]
	}
	return out
}

// axpy adds a times the row to y.
func (s sparse) axpy(a float64, y []float64) {
	for k, j := range s.idx {
		y[j] += a * s.val[k]
	}
}

// quad is the row times a matrix times another row.
func (s sparse) quad(m [][]float64, t sparse) float64 {
	out := 0.0
	for a, i := range s.idx {
		for b, j := range t.idx {
			out += s.val[a] * m[i][j] * t.val[b]
		}
	}
	return out
}

// times is the matrix times the row (a dense vector).
func (s sparse) times(m [][]float64) []float64 {
	out := make([]float64, len(m))
	for i := range m {
		v := 0.0
		for k, j := range s.idx {
			v += m[i][j] * s.val[k]
		}
		out[i] = v
	}
	return out
}

// dotAll is the product of two dense vectors.
func dotAll(a, b []float64) float64 {
	out := 0.0
	for i, v := range a {
		out += v * b[i]
	}
	return out
}

// zeros is a square matrix of zeros.
func zeros(n int) [][]float64 {
	m := make([][]float64, n)
	for i := range m {
		m[i] = make([]float64, n)
	}
	return m
}

// times is the product of two square matrices. It skips the zeros of the second, which most of its entries are.
func times(a, b [][]float64) [][]float64 {
	out := zeros(len(a))
	for k, row := range b {
		for j, v := range row {
			if v == 0 {
				continue
			}
			for i := range out {
				out[i][j] += a[i][k] * v
			}
		}
	}
	return out
}

// diag is the diagonal matrix of a vector.
func diag(v []float64) [][]float64 {
	m := zeros(len(v))
	for i := range v {
		m[i][i] = v[i]
	}
	return m
}

// cholesky returns the lower triangular L with L Lᵀ = a. A pivot that is not positive is floored, so a matrix
// that is only just positive definite still factors.
func cholesky(a [][]float64) [][]float64 {
	n := len(a)
	l := zeros(n)
	for j := range n {
		s := a[j][j]
		for k := range j {
			s -= l[j][k] * l[j][k]
		}
		l[j][j] = math.Sqrt(math.Max(s, 1e-300))
		for i := j + 1; i < n; i++ {
			t := a[i][j]
			for k := range j {
				t -= l[i][k] * l[j][k]
			}
			l[i][j] = t / l[j][j]
		}
	}
	return l
}

// cholSolve solves L Lᵀ x = b.
func cholSolve(l [][]float64, b []float64) []float64 {
	n := len(b)
	y := make([]float64, n)
	for i := range n {
		s := b[i]
		for k := range i {
			s -= l[i][k] * y[k]
		}
		y[i] = s / l[i][i]
	}
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		s := y[i]
		for k := i + 1; k < n; k++ {
			s -= l[k][i] * x[k]
		}
		x[i] = s / l[i][i]
	}
	return x
}

// solve solves a x = b for a symmetric positive definite a.
func solve(a [][]float64, b []float64) []float64 {
	return cholSolve(cholesky(a), b)
}

// inverse inverts a symmetric positive definite matrix.
func inverse(a [][]float64) [][]float64 {
	n := len(a)
	l := cholesky(a)
	out := zeros(n)
	e := make([]float64, n)
	for j := range n {
		e[j] = 1
		col := cholSolve(l, e)
		e[j] = 0
		for i := range n {
			out[i][j] = col[i]
		}
	}
	return out
}
