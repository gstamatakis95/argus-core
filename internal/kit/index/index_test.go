// The in-process index against the contract of the index port.

package index

import (
	"maps"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/search/searchtest"
)

// TestLocalIndexKeepsTheContract runs the port's tests on core's index.
func TestLocalIndexKeepsTheContract(t *testing.T) {
	searchtest.Run(t, NewLocal())
}

// TestSpan checks the ends of intervals, above all that one which ends where it begins is not an open one.
func TestSpan(t *testing.T) {
	at, soon := "2024-01-01T10:00:00.000100+00:00", "2024-01-01T10:00:00.000900+00:00"
	for name, c := range map[string]struct {
		from, to any
		end      string
		value    any
	}{
		"open":            {at, nil, "", nil},
		"a day":           {"2024-01-01", "2024-01-02", "lt", "2024-01-02"},
		"no start":        {nil, "2024-01-02", "lt", "2024-01-02"},
		"empty":           {at, at, "lte", at},
		"one millisecond": {at, soon, "lte", at},
		"inverted":        {"2024-01-02", "2024-01-01", "lte", "2024-01-02"},
		"later by its zone": {"2024-01-01T10:00:00+02:00", "2024-01-01T09:00:00+00:00", "lt",
			"2024-01-01T09:00:00+00:00"},
	} {
		got := Span(c.from, c.to)
		want := map[string]any{"gte": got["gte"]}
		if c.end != "" {
			want[c.end] = c.value
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
