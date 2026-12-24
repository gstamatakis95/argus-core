// Which entity a name in a question means.

package ask

import (
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/knowledge/factview"
)

// TestAnExactNameWins picks the entity called as the question says, before others that only share its words.
func TestAnExactNameWins(t *testing.T) {
	lx := &lexicon{ents: map[string]factview.Entity{"a": {Name: "Melanie"}, "b": {Name: "Melanie's"},
		"c": {Name: "Mel"}, "d": {Name: "melanie"}}}
	for _, c := range []struct{ ids, want []string }{
		{[]string{"b", "a", "c"}, []string{"a"}},
		{[]string{"a", "d"}, []string{"a", "d"}},
		{[]string{"b", "c"}, []string{"b", "c"}},
	} {
		if got := lx.called(c.ids, "melanie"); !slices.Equal(got, c.want) {
			t.Errorf("of %v: %v, want %v", c.ids, got, c.want)
		}
	}
}
