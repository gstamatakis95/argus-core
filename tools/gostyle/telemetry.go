// Telemetry that nobody can forget: a feature with tables of its own measures its work, a client that calls another
// service is measured, and the metrics of the code and of the catalogue are the same ones.

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// measured are the folders whose code runs in production.
var measured = []string{"cmd", "internal", "plugins", "ports", "server"}

// unmeasured are the features and files that need no telemetry of their own, each with the reason.
var unmeasured = map[string]string{
	"internal/kit":                 "tools for the features, which are measured where they are used",
	"internal/llmgateway":          "every model call is reported with telemetry.Call",
	"internal/settings":            "only reads and writes rows, which the request and the database report",
	"ports/llmgateway/httpx.go":    "every model call is reported with telemetry.Call",
	"ports/telemetry/client.go":    "is what measures the others",
	"ports/telemetry/otlp/send.go": "sends the telemetry, and would report itself without end",
}

// senders are the calls that send a metric by its name.
var senders = []string{"Count", "Gauge", "Histogram", "Timed"}

// direct are the names of net/http that call another service past telemetry.Client.
var direct = []string{"DefaultClient", "Get", "Head", "Post", "PostForm"}

// sight is what was seen of the telemetry in a tree.
type sight struct {
	root     string
	catalog  map[string]telemetry.Metric
	features map[string]bool // by folder, those that measure their work
	owners   []string        // the features with tables
	names    map[string]bool // every text that is the name of a metric
	problems []string
}

// checkTelemetry returns what a tree with internal packages does not measure.
func checkTelemetry(root string, catalog map[string]telemetry.Metric) []string {
	s := &sight{root: root, catalog: catalog, features: map[string]bool{}, names: map[string]bool{}}
	for _, dir := range measured {
		if err := filepath.WalkDir(filepath.Join(root, dir), s.visit); err != nil {
			return append(s.problems, err.Error())
		}
	}
	for _, dir := range s.owners {
		if !s.features[dir] && unmeasured[dir] == "" {
			s.problems = append(s.problems, dir+": has tables and measures nothing, wrap its steps in telemetry.Work")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if !s.names[name] {
			s.problems = append(s.problems, "ports/telemetry/catalogue.go: nothing sends "+name)
		}
	}
	return s.problems
}

// visit reads one file or folder. A tree without one of the folders is fine.
func (s *sight) visit(path string, d fs.DirEntry, err error) error {
	if d == nil {
		return nil
	}
	if err != nil {
		return err
	}
	at, err := filepath.Rel(s.root, path)
	if err != nil {
		return err
	}
	at = filepath.ToSlash(at)
	parts := strings.Split(at, "/")
	feature := strings.Join(parts[:min(2, len(parts))], "/")
	if d.IsDir() {
		if d.Name() == "migrations" && parts[0] == "internal" {
			s.owners = append(s.owners, feature)
		}
		return nil
	}
	if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") || at == "ports/telemetry/catalogue.go" {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	s.read(fset, f, at, feature)
	return nil
}

// read notes what one file measures.
func (s *sight) read(fset *token.FileSet, f *ast.File, at, feature string) {
	r := &reader{sight: s, feature: feature, free: unmeasured[at] != "", wrapped: map[ast.Node]bool{}}
	r.complain = func(n ast.Node, text string) {
		s.problems = append(s.problems, fmt.Sprintf("%s:%d: %s", at, fset.Position(n.Pos()).Line, text))
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			r.call(n)
		case *ast.BasicLit:
			s.names[text(n)] = true
		case *ast.CompositeLit:
			if member(n.Type, "http") == "Client" && !r.wrapped[n] && !r.free {
				r.complain(n, "a client that is not measured, wrap it in telemetry.Client")
			}
		case *ast.SelectorExpr:
			if slices.Contains(direct, member(n, "http")) && !r.free {
				r.complain(n, "a request that is not measured, send it with a client from telemetry.Client")
			}
		}
		return true
	})
}

// reader goes through one file.
type reader struct {
	*sight
	feature  string
	free     bool              // the file is one of those that need no telemetry
	wrapped  map[ast.Node]bool // what stands inside telemetry.Client
	complain func(ast.Node, string)
}

// call notes a call of the telemetry package.
func (r *reader) call(n *ast.CallExpr) {
	switch name := member(n.Fun, "telemetry"); {
	case name == "Work" || name == "Span":
		if strings.HasPrefix(r.feature, "internal/") {
			r.features[r.feature] = true
		}
	case name == "Client":
		ast.Inspect(n, func(in ast.Node) bool { r.wrapped[in] = true; return true })
	case slices.Contains(senders, name) && len(n.Args) > 0:
		if metric := text(n.Args[0]); metric != "" && r.catalog[metric].Kind == "" {
			r.complain(n, metric+" is not in ports/telemetry/catalogue.go")
		}
	}
}

// member is the name that an expression takes from a package, or nothing.
func member(e ast.Expr, pkg string) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if x, ok := sel.X.(*ast.Ident); !ok || x.Name != pkg {
		return ""
	}
	return sel.Sel.Name
}

// text is the value of a text in the code, or nothing.
func text(e ast.Expr) string {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return ""
	}
	return s
}
