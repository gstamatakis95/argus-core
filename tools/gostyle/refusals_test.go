// Tests of the check of refusals.

package main

import (
	"go/parser"
	"go/token"
	"testing"
)

// TestRefusals looks for codes in a domain, in a package that may have them, and in a tree without kinds.
func TestRefusals(t *testing.T) {
	src := "package x\n\nvar err = connect.NewError(connect.CodeNotFound, nil)\n"
	for _, c := range []struct {
		path     string
		hasKinds bool
		want     int
	}{{"internal/review/x.go", true, 1}, {"./internal/review/x.go", true, 1}, {"internal/kit/rpc/x.go", true, 0},
		{"internal/review/x_test.go", true, 0}, {"internal/app/x.go", false, 0}, {"server/x.go", true, 0}} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, c.path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := checkRefusals(c.path, fset, f, c.hasKinds); len(got) != c.want {
			t.Errorf("%s: %v", c.path, got)
		}
	}
}
