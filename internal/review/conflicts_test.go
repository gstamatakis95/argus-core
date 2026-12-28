// Tests of what counts as a disagreement between facts.

package review

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestValuesInTurnDoNotDisagree tells a value that follows another from one that holds beside it.
func TestValuesInTurnDoNotDisagree(t *testing.T) {
	row := func(value, from, to string) store.Row {
		return store.Row{"value_norm": value, "valid_from": from, "valid_to": to}
	}
	deputy := row("deputy", "2026-12-03", "2027-01-01")
	for name, c := range map[string]struct {
		next store.Row
		want int
	}{"in turn": {row("head", "2027-01-01", ""), 0}, "at once": {row("head", "2026-12-20", ""), 1}} {
		var g groups
		g.add("position", deputy)
		g.add("position", c.next)
		if got := g.differing(valueKey); len(got) != c.want {
			t.Errorf("%s: %d disagreements", name, len(got))
		}
	}
}
