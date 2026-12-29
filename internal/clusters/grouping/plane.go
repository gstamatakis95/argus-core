// Places on a plane: things of which only the distances are known are drawn so that close ones are close together. A
// plane cannot show all distances as they are, so the picture is the best that two directions can do.

package grouping

import (
	"cmp"
	"math"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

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
