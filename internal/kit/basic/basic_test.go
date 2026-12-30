// Tests of the generic helpers.

package basic

import (
	"testing"
)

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
