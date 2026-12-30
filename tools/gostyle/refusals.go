// The check that a domain refuses with an error of internal/kit/fault, whose kind decides the code and the status, and
// never picks a code by itself.

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
)

// coders are the packages that work with the codes of calls: what turns kinds into codes, and what speaks for a service
// outside this process or for the people who sign in.
var coders = []string{"internal/kit/rpc", "internal/access", "internal/llmgateway", "internal/rest"}

// checkRefusals reports the codes that a domain gives its errors. It looks at the packages in internal of a tree that
// has the kinds.
func checkRefusals(path string, fset *token.FileSet, f *ast.File, hasKinds bool) []string {
	path = filepath.ToSlash(filepath.Clean(path))
	if !hasKinds || !strings.HasPrefix(path, "internal/") || strings.HasSuffix(path, "_test.go") ||
		slices.ContainsFunc(coders, func(c string) bool { return strings.HasPrefix(path, c+"/") }) {
		return nil
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		s, ok := n.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != "NewError" {
			return true
		}
		if x, ok := s.X.(*ast.Ident); ok && x.Name == "connect" {
			at := fset.Position(s.Pos())
			out = append(out, fmt.Sprintf("%s:%d: refuse with an error of internal/kit/fault, its kind decides the "+
				"code", at.Filename, at.Line))
		}
		return true
	})
	return out
}
