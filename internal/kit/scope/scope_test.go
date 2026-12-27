// Tests for scope names and parsing.

package scope

import (
	"context"
	"testing"
)

// TestParse checks the accepted spellings and a refused name.
func TestParse(t *testing.T) {
	if s, _ := parse(""); s != Default {
		t.Fatal("empty is the default scope")
	}
	if s, _ := parse("acme"); s.Key() != "acme/default" || s.Slug() != "acme--default" {
		t.Fatal(s)
	}
	if _, err := parse("Acme/x"); err == nil {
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
