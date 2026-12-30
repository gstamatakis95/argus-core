// Telemetry that nobody can forget: a feature with tables of its own measures its work, a client that calls another
// service is measured, and the metrics of the code and of the catalogue are the same ones. A host such as argus-
// platform checks its own code with it too: its metrics are those of core and the ones that it adds.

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
	"internal/kit":              "tools for the features, which are measured where they are used",
	"internal/llmgateway":       "every model call is reported with telemetry.Call",
	"internal/settings":         "only reads and writes rows, which the request and the database report",
	"ports/llmgateway/httpx.go": "every model call is reported with telemetry.Call",
	"ports/telemetry/client.go": "is what measures the others",
}

// senders are the calls that send a metric by its name.
var senders = []string{"Count", "Gauge", "Histogram", "Timed"}

// direct are the names of net/http that call another service past telemetry.Client.
var direct = []string{"DefaultClient", "Get", "Head", "Post", "PostForm"}

// catalogue is where core lists its metrics. A tree that has it has to send them all.
const catalogue = "ports/telemetry/catalogue.go"

// finding is a problem in a file.
type finding struct{ dir, metric, text string }

// sight is what was seen of the telemetry in a tree.
type sight struct {
	root     string
	catalog  map[string]telemetry.Metric
	features map[string]bool // by folder, those that measure their work
	owners   []string        // the features with tables
	names    map[string]bool // every text that is the name of a metric
	sinks    map[string]bool // the folders that send telemetry, and would report themselves without end
	found    []finding       // with the metric that is missing, or none
	owner    bool            // the tree has the catalogue
}

// checkTelemetry returns what a tree with internal packages does not measure.
func checkTelemetry(root string, catalog map[string]telemetry.Metric) []string {
	s := &sight{root: root, catalog: maps.Clone(catalog), features: map[string]bool{}, names: map[string]bool{},
		sinks: map[string]bool{}}
	for _, dir := range measured {
		if err := filepath.WalkDir(filepath.Join(root, dir), s.visit); err != nil {
			return []string{err.Error()}
		}
	}
	var out []string
	for _, f := range s.found {
		if f.metric != "" && s.catalog[f.metric].Kind == "" || f.metric == "" && !s.sinks[f.dir] {
			out = append(out, f.text)
		}
	}
	for _, dir := range s.owners {
		if !s.features[dir] && unmeasured[dir] == "" {
			out = append(out, dir+": has tables and measures nothing, wrap its steps in telemetry.Work")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if s.owner && !s.names[name] {
			out = append(out, catalogue+": nothing sends "+name)
		}
	}
	return out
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
	if at == catalogue {
		s.owner = true
		return nil
	}
	if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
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
	r := &reader{sight: s, feature: feature, dir: filepath.Dir(at), free: unmeasured[at] != "",
		wrapped: map[ast.Node]bool{}}
	r.complain = func(n ast.Node, metric, text string) {
		s.found = append(s.found, finding{r.dir, metric,
			fmt.Sprintf("%s:%d: %s", at, fset.Position(n.Pos()).Line, text)})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			r.call(n)
		case *ast.BasicLit:
			s.names[text(n)] = true
		case *ast.CompositeLit:
			r.declare(n)
			if member(n.Type, "http") == "Client" && !r.wrapped[n] && !r.free {
				r.complain(n, "", "a client that is not measured, wrap it in telemetry.Client")
			}
		case *ast.SelectorExpr:
			if slices.Contains(direct, member(n, "http")) && !r.free {
				r.complain(n, "", "a request that is not measured, send it with a client from telemetry.Client")
			}
		}
		return true
	})
}

// reader goes through one file.
type reader struct {
	*sight
	feature  string
	dir      string
	free     bool              // the file is one of those that need no telemetry
	wrapped  map[ast.Node]bool // what stands inside telemetry.Client
	complain func(n ast.Node, metric, text string)
}

// call notes a call of the telemetry package.
func (r *reader) call(n *ast.CallExpr) {
	switch name := member(n.Fun, "telemetry"); {
	case name == "Work" || name == "Span":
		if strings.HasPrefix(r.feature, "internal/") {
			r.features[r.feature] = true
		}
	case name == "Register":
		r.sinks[r.dir] = true
	case name == "Client":
		ast.Inspect(n, func(in ast.Node) bool { r.wrapped[in] = true; return true })
	case slices.Contains(senders, name) && len(n.Args) > 0:
		if metric := text(n.Args[0]); metric != "" {
			r.complain(n, metric, metric+" is not in "+catalogue)
		}
	}
}

// declare takes in the metrics that a host adds to the catalogue.
func (r *reader) declare(n *ast.CompositeLit) {
	if m, ok := n.Type.(*ast.MapType); !ok || member(m.Value, "telemetry") != "Metric" {
		return
	}
	for _, e := range n.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			r.catalog[text(kv.Key)] = telemetry.Metric{Kind: "declared"}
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
