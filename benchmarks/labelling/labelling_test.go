// Tests of how topics are compared with the groups of people.

package labelling

import (
	"testing"
)

// TestMatched pairs each topic with one group: a topic that is split off or left out does not count.
func TestMatched(t *testing.T) {
	want := map[string]string{"a": "x", "b": "x", "c": "x", "d": "y", "e": "y"}
	p := &place{order: []string{"a", "b", "c", "d", "e"}}
	for _, x := range []struct {
		name string
		got  map[string]string
		is   float64
	}{
		{"the same", map[string]string{"a": "1", "b": "1", "c": "1", "d": "2", "e": "2"}, 1},
		{"one split off", map[string]string{"a": "1", "b": "1", "c": "3", "d": "2", "e": "2"}, 0.8},
		{"all together", map[string]string{"a": "1", "b": "1", "c": "1", "d": "1", "e": "1"}, 0.6},
		{"one left out", map[string]string{"a": "1", "b": "1", "d": "2", "e": "2"}, 0.8},
	} {
		if got := p.matched(x.got, want); got != x.is {
			t.Errorf("%s: %v, want %v", x.name, got, x.is)
		}
	}
}
