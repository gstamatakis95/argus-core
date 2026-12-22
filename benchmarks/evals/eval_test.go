// How the tests of this package compare a result with a committed one. The gold sets and the temporal world are scored
// against their committed results by the benchmarks themselves (`make bench-full`), so no test here repeats them.

package evals

import (
	"math"
	"strings"
	"testing"
)

// checkSame compares two decoded JSON values, numbers within float tolerance.
func checkSame(t *testing.T, where string, got, want any) {
	t.Helper()
	switch w := want.(type) {
	case M:
		g, ok := got.(M)
		if !ok {
			t.Errorf("%s: got %T, want an object", where, got)
			return
		}
		for k, v := range w {
			checkSame(t, where+"."+k, g[k], v)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: got %v, want %v", where, got, want)
			return
		}
		for i := range w {
			checkSame(t, where, g[i], w[i])
		}
	case float64:
		if g, ok := got.(float64); !ok || math.Abs(g-w) > 1e-9 {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	default:
		if got != want && !strings.HasSuffix(where, "_id") {
			t.Errorf("%s = %v, baseline %v", where, got, want)
		}
	}
}
