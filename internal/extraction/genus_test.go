// Tests of the parent that a definition names.

package extraction

import "testing"

// TestGenus finds the kind a definition starts with, and nothing where the phrase only mentions a candidate.
func TestGenus(t *testing.T) {
	cands := []ConceptCard{{Label: "organization"}, {Label: "vendor"}, {Label: "policy"}, {Label: "home policy"}}
	for def, want := range map[string]int{
		"A vendor that repairs vehicles":                       1,
		"An approved vendor who builds roofs":                  1,
		"A type of policy for cars":                            2,
		"A home policy with flood cover":                       3,
		"A policy document that lists what is covered":         -1,
		"Repairs vehicles for a vendor that has no shop":       -1,
		"A person who handles claims for a vendor or a policy": -1,
		"": -1,
	} {
		if got := genus(def, cands); got != want {
			t.Errorf("%q: %d, want %d", def, got, want)
		}
	}
}
