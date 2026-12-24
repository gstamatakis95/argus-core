// Tests of who may undo what an agent changed.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-core/internal/core"
)

// TestUndoNeedsTheRoleOfTheChange asks for the least role that could have made the change.
func TestUndoNeedsTheRoleOfTheChange(t *testing.T) {
	for _, c := range []struct {
		kinds []string
		role  string
		who   string
		may   bool
	}{
		{[]string{"assertions", "evidence"}, "viewer", "Hermes", false},
		{[]string{"assertions", "evidence"}, "curator", "Ann", true},
		{[]string{"class", "change_sets", "entities"}, "curator", "Hermes", false},
		{[]string{"class", "change_sets", "entities"}, "steward", "Stu", true},
		{[]string{"team_members"}, "steward", "Stu", false},
		{[]string{"team_members"}, "admin", "Ada", true},
		{[]string{"team_comments"}, "viewer", "Hermes", true},
		{[]string{"team_comments"}, "viewer", "Vera", false},
		{[]string{"something_new"}, "viewer", "Hermes", false},
		{[]string{"class"}, "", "Hermes", true},
	} {
		err := mayUndo(&core.AgentChange{By: "Hermes", Kinds: c.kinds}, c.role, c.who)
		if (err == nil) != c.may {
			t.Errorf("%s as %q undoes %v: %v", c.who, c.role, c.kinds, err)
		}
	}
}
