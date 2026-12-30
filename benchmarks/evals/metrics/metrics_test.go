// The assignment checked against scipy on small matrices with ties, and the rounding against the first version's.

package metrics

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// TestAssignMatchesScipy maximises each matrix and compares the pairs.
func TestAssignMatchesScipy(t *testing.T) {
	var cases []struct {
		M     [][]float64 `json:"m"`
		Pairs [][2]int    `json:"pairs"`
	}
	b, err := os.ReadFile("testdata/lsap.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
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

// TestRoundHalfEven checks values whose decimal expansion sits just off a tie.
func TestRoundHalfEven(t *testing.T) {
	cases := []struct {
		x    float64
		n    int
		want float64
	}{{2.675, 2, 2.67}, {0.125, 2, 0.12}, {0.375, 2, 0.38}, {1.0 / 3, 4, 0.3333}, {0.99995, 4, 1.0}}
	for _, c := range cases {
		if got := basic.Round(c.x, c.n); got != c.want {
			t.Errorf("round(%v, %d) = %v, want %v", c.x, c.n, got, c.want)
		}
	}
}
