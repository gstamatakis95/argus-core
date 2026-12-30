// Command gostyle enforces the house rules golangci-lint cannot: every Go file starts with a comment, every function
// and method has a doc comment, no comment sits inside a function body, and no line is longer than 120 characters. It
// also refuses LISTEN/NOTIFY and triggers in any file with SQL, prompts in Go code, domains that give their errors a
// code by themselves, and features without telemetry. Generated code (gen/) is skipped. It prints one line per problem and exits 1 when there are
// any.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// maxLine is the longest line allowed, in characters.
const maxLine = 120

// main checks the trees named on the command line, or the current directory.
func main() {
	roots := os.Args[1:]
	if len(roots) == 0 {
		roots = []string{"."}
	}
	var problems []string
	for _, root := range roots {
		problems = append(problems, walk(root)...)
		problems = append(problems, checkTelemetry(root, telemetry.Metrics)...)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

// walk checks every file under root except generated and vendored code.
func walk(root string) []string {
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && skipDir(path, d.Name()) {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			out = append(out, Check(path)...)
		}
		if !d.IsDir() {
			out = append(out, checkPostgres(path)...)
		}
		return nil
	})
	if err != nil {
		out = append(out, err.Error())
	}
	return out
}

// skipDir reports directories that hold generated, vendored or hidden files.
func skipDir(path, name string) bool {
	if path == "." {
		return false
	}
	return name == "gen" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".")
}

// Check returns the problems of one file.
func Check(path string) []string {
	src, err := os.ReadFile(path)
	if err != nil {
		return []string{err.Error()}
	}
	if bytes.Contains(src, []byte("// Code generated")) {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return []string{err.Error()}
	}
	out := lines(path, src)
	if !hasTopComment(f) {
		out = append(out, fmt.Sprintf("%s:1: file needs a top comment before the package clause", path))
	}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			out = append(out, checkFunc(fset, f, fn)...)
		}
	}
	_, err = os.Stat("internal/kit/fault")
	out = append(out, checkRefusals(path, fset, f, err == nil)...)
	return append(out, checkPrompts(path, fset, f)...)
}

// lines reports lines longer than maxLine.
func lines(path string, src []byte) []string {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(src))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if w := utf8.RuneCountInString(strings.ReplaceAll(sc.Text(), "\t", "    ")); w > maxLine {
			out = append(out, fmt.Sprintf("%s:%d: line is %d characters, the limit is %d", path, n, w, maxLine))
		}
	}
	return out
}

// hasTopComment reports whether a comment comes before the package clause.
func hasTopComment(f *ast.File) bool {
	return len(f.Comments) > 0 && f.Comments[0].Pos() < f.Package
}

// checkFunc reports a missing doc comment and any comment inside the body.
func checkFunc(fset *token.FileSet, f *ast.File, fn *ast.FuncDecl) []string {
	var out []string
	pos := fset.Position(fn.Pos())
	if fn.Doc == nil || strings.TrimSpace(fn.Doc.Text()) == "" {
		out = append(out, fmt.Sprintf("%s:%d: %s needs a doc comment", pos.Filename, pos.Line, fn.Name.Name))
	}
	if fn.Body == nil {
		return out
	}
	for _, c := range f.Comments {
		if c.Pos() > fn.Body.Lbrace && c.End() < fn.Body.Rbrace && !directive(c) {
			cp := fset.Position(c.Pos())
			out = append(out, fmt.Sprintf("%s:%d: comment inside the body of %s", cp.Filename, cp.Line,
				fn.Name.Name))
		}
	}
	return out
}

// directive reports tool directives such as //nolint or //go:, which are not comments for people.
func directive(c *ast.CommentGroup) bool {
	for _, l := range c.List {
		t := l.Text
		if !strings.HasPrefix(t, "//nolint") && !strings.HasPrefix(t, "//go:") {
			return false
		}
	}
	return true
}
