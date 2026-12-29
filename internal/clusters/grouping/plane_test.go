// Tests of the places on the plane.

package grouping

import (
	"math"
	"testing"
)

// TestStress draws a rectangle from the distances between its corners.
func TestStress(t *testing.T) {
	corners := []At{{0, 0}, {0.6, 0}, {0.6, 0.3}, {0, 0.3}, {0.3, 0.15}}
	apart := make([][]float64, len(corners))
	for i, a := range corners {
		for _, b := range corners {
			apart[i] = append(apart[i], math.Hypot(a.X-b.X, a.Y-b.Y))
		}
	}
	at := Stress{Rounds: 60}.Place(apart)
	for i := range at {
		for j := range at {
			if got := math.Hypot(at[i].X-at[j].X, at[i].Y-at[j].Y); math.Abs(got-apart[i][j]) > 1e-3 {
				t.Errorf("%d and %d are %.3f apart, not %.3f", i, j, got, apart[i][j])
			}
		}
	}
	for _, few := range [][][]float64{{}, {{0}}, {{0, 0}, {0, 0}}} {
		for _, p := range (Stress{Rounds: 3}).Place(few) {
			if math.IsNaN(p.X) || p.X != 0 || p.Y != 0 {
				t.Errorf("%v is placed at %v", few, p)
			}
		}
	}
}
