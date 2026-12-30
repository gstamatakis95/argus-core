// Tests for scopes in a context, and for their names.

package scope

import (
	"context"
	"testing"
)

// TestNew checks the default namespace and a refused name.
func TestNew(t *testing.T) {
	if s, _ := New("acme", ""); s.Key() != "acme/default" || s.Slug() != "acme--default" {
		t.Fatal(s)
	}
	if _, err := New("Acme", "x"); err == nil {
		t.Fatal("upper case is refused")
	}
}

// TestAVisitIsOfOneScope checks that a context stops visiting once it goes to another scope.
func TestAVisitIsOfOneScope(t *testing.T) {
	ctx := With(context.Background(), Scope{Tenant: "acme", Namespace: "nowhere"})
	if Visiting(ctx) || !Visiting(Visit(ctx)) || Visiting(With(Visit(ctx), Default)) {
		t.Error("visiting is not told apart")
	}
}
