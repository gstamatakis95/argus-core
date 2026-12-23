// Tests of the generic helpers.

package basic

import (
	"math"
	"slices"
	"testing"
)

// TestRound checks ties, which go by the exact binary value, and values that are no numbers.
func TestRound(t *testing.T) {
	if Round(2.675, 2) != 2.67 || Round(0.5, 0) != 0 || Round(1.2345, 3) != 1.234 {
		t.Errorf("Round: %v %v %v", Round(2.675, 2), Round(0.5, 0), Round(1.2345, 3))
	}
	if !math.IsInf(Round(math.Inf(1), 2), 1) {
		t.Error("infinity is kept")
	}
}

// TestCollections checks sets, sorted keys and optional values.
func TestCollections(t *testing.T) {
	s := SetOf([]string{"b", "a", "b"})
	if len(s) != 2 || !slices.Equal(SortedKeys(s), []string{"a", "b"}) {
		t.Errorf("set %v", s)
	}
	if got := SortedKeys(map[string]int(nil)); got == nil || len(got) != 0 {
		t.Errorf("the keys of nothing are %#v", got)
	}
	x := 3
	if Deref(&x) != 3 || Deref[string](nil) != "" {
		t.Error("Deref")
	}
}
