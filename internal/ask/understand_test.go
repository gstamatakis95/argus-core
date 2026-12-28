// Which entity a name in a question means.

package ask

import (
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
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
	lx.ents["family"] = factview.Entity{Name: "Ann's family"}
	lx.ents["trip"] = factview.Entity{Name: "Ann's family trip"}
	name := strings.Join(key("Ann's family"), " ")
	if got := lx.called([]string{"trip", "family"}, name); !slices.Equal(got, []string{"family"}) {
		t.Errorf("another name of the trip counts as much as the family's own: %v", got)
	}
}

// TestOneNameForSeveral asks back only when the names differ, because a choice between equal names says nothing.
func TestOneNameForSeveral(t *testing.T) {
	twins := []factview.Entity{{ID: "a", Name: "Ann's family"}, {ID: "b", Name: "Ann's Family"}}
	u := &understood{}
	u.several("Ann's family", twins)
	if len(u.Ambiguous) != 0 || len(u.Entities) != 2 || len(u.Notes) != 1 {
		t.Errorf("twins: %+v", u)
	}
	u = &understood{}
	u.several("Ann", []factview.Entity{{ID: "a", Name: "Ann Lee"}, {ID: "b", Name: "Ann Moe"}})
	if len(u.Ambiguous) != 1 || len(u.Entities) != 0 {
		t.Errorf("two people: %+v", u)
	}
}
