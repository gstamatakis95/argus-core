// Names that are none, and type words around a name.

package extraction

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// TestNamesAndTypeWords keeps names, drops type words around them, and knows a word that names nothing.
func TestNamesAndTypeWords(t *testing.T) {
	policy := "policy"
	o := &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"policy": {ID: "policy", Label: "policy", Status: "active"},
		"auto":   {ID: "auto", Label: "auto policy", Parent: &policy, Status: "active"},
		"org":    {ID: "org", Label: "organization", Status: "active"}}}
	pp := &population{o: o, clsIx: map[string]string{"policy": "policy", "auto policy": "auto", "organization": "org"}}
	for _, c := range []struct {
		name, cls, bare string
		nameless        bool
	}{
		{"auto policy AP-6377", "auto", "AP-6377", false},
		{"motor policy AP-1001", "auto", "AP-1001", false},
		{"Dell policy AP-1001", "auto", "Dell policy AP-1001", false},
		{"policy HP-3422", "org", "policy HP-3422", false},
		{"policy Winter Cover", "auto", "Winter Cover", false},
		{"AP-450", "auto", "AP-450", false},
		{"policy", "auto", "policy", true},
		{"Organizations", "org", "Organizations", true},
		{"Ann's policy", "auto", "Ann's policy", false},
		{"They", "org", "They", true},
		{"IT", "org", "IT", false},
		{"Policy", "org", "Policy", false},
	} {
		if got := pp.bareName(c.name, c.cls); got != c.bare {
			t.Errorf("%s: %q, want %q", c.name, got, c.bare)
		}
		if got := pp.nameless(c.name, c.cls); got != c.nameless {
			t.Errorf("%s names nothing: %v", c.name, got)
		}
	}
}

// TestTypeWordsTellNamesApart keeps things apart that share a name only once their type words are gone, and still finds
// a thing by its name without the type word.
func TestTypeWordsTellNamesApart(t *testing.T) {
	o := &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"rights": {ID: "rights", Label: "rights", Status: "active"},
		"group":  {ID: "group", Label: "support group", Status: "active"},
		"plan":   {ID: "plan", Label: "plan", Status: "active"}}}
	pp := &population{o: o, clsIx: map[string]string{"right": "rights", "support group": "group", "plan": "plan"},
		stats: map[string]int{}, ents: map[string]*pent{}, entIx: map[string][]*pent{}, refIx: map[string][]*pent{}}
	ids := map[string]string{}
	for _, c := range []struct {
		name, cls, shown string
		created          bool
	}{
		{"LGBTQ rights", "rights", "LGBTQ rights", true},
		{"LGBTQ support group", "group", "LGBTQ support group", true},
		{"the Apex plan", "plan", "Apex plan", true},
		{"Apex", "plan", "Apex plan", false},
		{"our Apex plan", "plan", "Apex plan", false},
		{"Basic", "plan", "Basic", true},
		{"Basic plan", "plan", "Basic", false},
		{"T-20417 plan", "plan", "T-20417", true},
		{"tasty and easy plan", "plan", "tasty and easy plan", true},
		{"This plan", "plan", "This plan", true},
		{"Ann's family plan", "plan", "Ann's family plan", true},
	} {
		id, created, err := pp.resolve(context.Background(), c.name, c.cls, true)
		if err != nil || created != c.created || id == "" {
			t.Fatalf("%s: %q created %v, %v", c.name, id, created, err)
		}
		if got := pp.ents[id].name; got != c.shown {
			t.Errorf("%s is called %q, want %q", c.name, got, c.shown)
		}
		ids[c.name] = id
	}
	for name, others := range map[string]int{"the Apex plan": 1, "tasty and easy plan": 0, "This plan": 0,
		"Ann's family plan": 0, "LGBTQ support group": 0} {
		if e := pp.ents[ids[name]]; len(e.aliases) != others {
			t.Errorf("%s is also called %q", name, e.aliases)
		}
	}
	if ids["LGBTQ rights"] == ids["LGBTQ support group"] || ids["Apex"] != ids["the Apex plan"] {
		t.Errorf("wrong things are one: %v", ids)
	}
}
