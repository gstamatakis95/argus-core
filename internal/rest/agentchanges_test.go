// Tests of who may undo what an agent changed.

package rest

import (
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// TestUndoNeedsTheRightsOfTheChange asks for the rights that making the change took.
func TestUndoNeedsTheRightsOfTheChange(t *testing.T) {
	for _, c := range []struct {
		kinds []string
		who   string
		needs []string
	}{
		{[]string{"assertions", "evidence"}, "Hermes", []string{access.ReviewDecide}},
		{[]string{"class", "change_sets", "entities"}, "Ann", []string{access.OntologyEdit, access.ReviewDecide}},
		{[]string{"team_comments"}, "Hermes", []string{access.OntologyRead}},
		{[]string{"team_comments"}, "Vera", []string{access.ReviewDecide}},
		{[]string{"something_new"}, "Hermes", []string{access.ReviewDecide}},
	} {
		if got := undoNeeds(&core.AgentChange{By: "Hermes", Kinds: c.kinds}, c.who); !slices.Equal(got, c.needs) {
			t.Errorf("%s undoes %v with %v, not %v", c.who, c.kinds, got, c.needs)
		}
	}
}
