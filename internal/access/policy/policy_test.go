// Tests of what the built-in roles hold.

package policy

import (
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// TestEachRoleHoldsTheOneBelow checks that a higher built-in role can do all that a lower one can.
func TestEachRoleHoldsTheOneBelow(t *testing.T) {
	all := Builtins()
	for i, r := range all[1:] {
		above := all[i]
		if above.Rank != r.Rank+1 {
			t.Errorf("%s has rank %d and %s has %d", above.ID, above.Rank, r.ID, r.Rank)
		}
		for _, a := range r.Actions {
			if !slices.Contains(above.Actions, a) {
				t.Errorf("%s lacks %s, which %s has", above.ID, a, r.ID)
			}
		}
	}
}

// TestContributorChangesNothing checks that the role an agent starts with suggests and cannot decide or edit.
func TestContributorChangesNothing(t *testing.T) {
	r, ok := Builtin(RoleContributor)
	if !ok || !slices.Contains(ScopedActions(r.Actions, true), access.FactsSuggest) {
		t.Fatalf("a contributor suggests facts on a namespace: %v", r)
	}
	for _, a := range []string{access.ReviewDecide, access.OntologyEdit, access.SourcesUpload, access.MembersManage} {
		if slices.Contains(r.Actions, a) {
			t.Errorf("a contributor has %s", a)
		}
	}
}
