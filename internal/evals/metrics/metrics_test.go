// The assignment checked against scipy on small matrices with ties, and the rounding against Python's.

package metrics

import (
	"encoding/json"
	"reflect"
	"testing"
)

// lsapCases are matrices and the pairs scipy's linear_sum_assignment(-m) returned.
const lsapCases = `[{"m": [[0.0, 0.25, 0.75], [0.5, 0.0, 0.5], [0.5, 0.25, 0.75]], "pairs": [[0, 2], [1, 0], [2, 1]]}, {"m": [[0.0, 0.5, 0.5, 0.5, 0.5, 0.75], [1.0, 0.25, 0.75, 0.75, 0.25, 0.0], [1.0, 0.25, 0.25, 1.0, 0.5, 0.5], [0.75, 0.0, 0.75, 0.25, 0.0, 0.75]], "pairs": [[0, 5], [1, 0], [2, 3], [3, 2]]}, {"m": [[1.0, 0.25, 0.75, 0.25], [0.75, 0.75, 0.25, 0.75], [0.75, 0.75, 0.75, 0.5], [0.75, 1.0, 0.0, 0.75], [0.5, 0.5, 0.25, 0.75], [0.25, 0.75, 0.25, 0.5]], "pairs": [[0, 0], [1, 3], [2, 2], [3, 1]]}, {"m": [[0.5, 0.5, 0.25, 0.25, 0.75], [0.75, 0.5, 1.0, 0.25, 0.75], [0.25, 1.0, 0.5, 0.5, 1.0], [0.75, 0.75, 0.0, 0.25, 0.0], [0.25, 0.25, 0.75, 0.25, 0.25]], "pairs": [[0, 4], [1, 2], [2, 1], [3, 0], [4, 3]]}, {"m": [[0.5, 0.75, 1.0], [0.75, 0.25, 0.5], [0.75, 0.0, 0.75], [0.25, 0.5, 0.75], [0.75, 0.5, 0.5], [0.25, 0.5, 0.25], [0.5, 0.5, 0.75]], "pairs": [[0, 1], [1, 0], [2, 2]]}]`

// TestAssignMatchesScipy maximises each matrix and compares the pairs.
func TestAssignMatchesScipy(t *testing.T) {
	var cases []struct {
		M     [][]float64 `json:"m"`
		Pairs [][2]int    `json:"pairs"`
	}
	if err := json.Unmarshal([]byte(lsapCases), &cases); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		neg := make([][]float64, len(c.M))
		for r, row := range c.M {
			for _, x := range row {
				neg[r] = append(neg[r], -x)
			}
		}
		if got := Assign(neg); !reflect.DeepEqual(got, c.Pairs) {
			t.Errorf("case %d: got %v want %v", i, got, c.Pairs)
		}
	}
}

// TestRoundIsPythons checks values whose decimal expansion sits just off a tie.
func TestRoundIsPythons(t *testing.T) {
	cases := []struct {
		x    float64
		n    int
		want float64
	}{{2.675, 2, 2.67}, {0.125, 2, 0.12}, {0.375, 2, 0.38}, {1.0 / 3, 4, 0.3333}, {0.99995, 4, 1.0}}
	for _, c := range cases {
		if got := Round(c.x, c.n); got != c.want {
			t.Errorf("round(%v, %d) = %v, want %v", c.x, c.n, got, c.want)
		}
	}
}
