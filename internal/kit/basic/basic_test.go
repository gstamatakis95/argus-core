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

// Tests of loosely typed values.

// TestPresent checks what says something and what does not.
func TestPresent(t *testing.T) {
	for _, v := range []any{nil, false, "", 0.0, 0, int64(0), []any{}, []string{}, map[string]any{}} {
		if Present(v) || OrNil(v) != nil {
			t.Errorf("%#v is present", v)
		}
	}
	for _, v := range []any{true, "x", 0.5, -1, int64(2), []any{nil}, []string{""}, map[string]any{"a": nil}, 'x'} {
		if !Present(v) {
			t.Errorf("%#v is not present", v)
		}
	}
}

// TestShow checks how values read.
func TestShow(t *testing.T) {
	for want, v := range map[string]any{"None": nil, "True": true, "False": false, "1000000": 1e6, "0.25": 0.25,
		"it's": "it's", "1e+17": 1e17, "3": 3} {
		if got := Show(v); got != want {
			t.Errorf("Show(%#v) = %q, want %q", v, got, want)
		}
	}
	for want, v := range map[string]any{`"it's"`: "it's", `'say "it\'s"'`: `say "it's"`, `'a\nb\x01'`: "a\nb\x01",
		"2": 2.0} {
		if got := Literal(v); got != want {
			t.Errorf("Literal(%#v) = %q, want %q", v, got, want)
		}
	}
	if got := QuoteList([]string{"a", "b"}); got != "['a', 'b']" {
		t.Errorf("QuoteList = %s", got)
	}
}

// TestByOrdersObjects sorts objects by a field that one of them lacks.
func TestByOrdersObjects(t *testing.T) {
	rows := []map[string]any{{"at": "2"}, {"at": "1"}, {}}
	slices.SortStableFunc(rows, By("at"))
	if rows[0]["at"] != nil || rows[1]["at"] != "1" || rows[2]["at"] != "2" {
		t.Error(rows)
	}
}
