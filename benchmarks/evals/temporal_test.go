// The size of the temporal world. `make bench-full` scores it against benchmarks/results/temporal-heuristic.json.

package evals

import "testing"

// TestTemporalWorldMatchesPython checks the calls and the knowable timeline against the Python world's sizes.
func TestTemporalWorldMatchesPython(t *testing.T) {
	calls, accs, err := BuildTemporalWorld(11, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 80 || len(accs) != 8 || calls[0].Text == "" {
		t.Fatalf("%d calls, %d accounts", len(calls), len(accs))
	}
	n := 0
	for _, xs := range Knowable(calls) {
		n += len(xs)
	}
	if n != 54 {
		t.Errorf("%d gold intervals, want 54", n)
	}
}
