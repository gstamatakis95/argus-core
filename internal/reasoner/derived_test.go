// Test of what follows about an individual without being stated.

package reasoner

import (
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// TestDerived finds what follows from the facts, with their ids, and leaves out what is stated.
func TestDerived(t *testing.T) {
	s := newService(t)
	assert(t, s, engine.KindOf("component of", "part_of"))
	sc := scope.Scope{Tenant: acme.GetTenant(), Namespace: acme.GetNamespace()}
	got, err := s.Derived(t.Context(), sc, "e_2", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, d := range got {
		texts = append(texts, d.Text)
		if len(d.FactIDs) == 0 || d.Reason == "" {
			t.Errorf("%s rests on nothing: %+v", d.Text, d)
		}
	}
	all := strings.Join(texts, " / ")
	if !strings.Contains(all, "Engine 42 is part of Red car") || strings.Contains(all, "component of") ||
		strings.Contains(all, "owned by") {
		t.Errorf("derived: %s", all)
	}
	ann, err := s.Derived(t.Context(), sc, "e_3", nil, 1)
	if err != nil || len(ann) != 1 || !strings.Contains(ann[0].Text, "Ann is a") || ann[0].FactIDs[0] != "f_2" {
		t.Errorf("Ann: %+v %v", ann, err)
	}
	if none, err := s.Derived(t.Context(), sc, "e_9", nil, 10); err != nil || len(none) != 0 {
		t.Errorf("nobody: %v %v", none, err)
	}
}
