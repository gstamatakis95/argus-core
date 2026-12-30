// Command gostyle enforces the house rules golangci-lint cannot: every Go file starts with a comment, every function
// and method has a doc comment, no comment sits inside a function body, and no line is longer than 120 characters. It
// also refuses LISTEN/NOTIFY and triggers in any file with SQL, prompts in Go code, domains that give their errors a
// code by themselves, features without telemetry, domains without a README, and short files that belong in another one.
// Generated code (gen/) is skipped. It prints one line per problem and exits 1 when there are any.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		problems = append(problems, checkLayout(root)...)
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

// The Postgres features this code base never uses: LISTEN/NOTIFY and triggers. A connection held open to listen does
// not survive a pooler or a failover, and a trigger hides work inside a write. Code says both out loud instead.
// Dropping a trigger is allowed, so that a migration can remove an old one.

// sqlFiles are the extensions of files that can hold SQL.
var sqlFiles = []string{".go", ".sql", ".ts", ".js", ".mjs", ".sh", ".py", ".yml", ".yaml", ".tf"}

// forbidden names each feature and the ways to use it.
var forbidden = []struct {
	name string
	use  *regexp.Regexp
}{
	{"LISTEN/NOTIFY", regexp.MustCompile(`(?i:\bpg_(notify|listening_channels)\b)|\bWaitForNotification\b|` +
		`["'\x60](UN)?(LISTEN|NOTIFY)\s|(?i:^\s*(UN)?(LISTEN|NOTIFY)\s+["*\w]+\s*(,[^;]*)?;)`)},
	{"a Postgres trigger", regexp.MustCompile(`(?i)\bcreate\s+(or\s+replace\s+)?((constraint|event)\s+)?trigger\b|` +
		`\breturns\s+(event_)?trigger\b`)},
}

// checkPostgres returns the lines of one file that use a forbidden feature. The rule's own files name them all.
func checkPostgres(path string) []string {
	if !slices.Contains(sqlFiles, filepath.Ext(path)) || filepath.Base(filepath.Dir(path)) == "gostyle" {
		return nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for i, line := range bytes.Split(src, []byte("\n")) {
		for _, f := range forbidden {
			if f.use.Match(line) {
				out = append(out, fmt.Sprintf("%s:%d: uses %s, which is forbidden (AGENTS.md)", path, i+1, f.name))
			}
		}
	}
	return out
}

// Prompts stay out of the code: what Argus says to a model is a file in prompts/. This finds a long text in a package
// that calls models when it speaks to somebody or tells them what to do. It knows a prompt by its words, so it can miss
// one that is worded in another way.

// shortPrompt is the length from which a text can be a prompt.
const shortPrompt = 80

// speaks finds the words of a prompt: it speaks to somebody, or starts with what to do.
var speaks = regexp.MustCompile(`(?i)\byou (are|act|answer|decide|extract|get|grade|judge|look|make|order|read|work|` +
	`write)\b|\bdecide (how|whether)\b|\b(do not|never) (add|follow|guess|infer|invent)\b|` +
	`^\s*(answer|check|choose|classify|compare|decide|extract|go through|group|judge|list|pick|rate|read|rewrite|` +
	`summari[sz]e|turn|write)\s(a|an|each|every|exactly|how|if|one|only|records|the|these|this|whether)\b`)

// checkPrompts reports the prompts in a file of a package that calls models.
func checkPrompts(path string, fset *token.FileSet, f *ast.File) []string {
	if strings.HasSuffix(path, "_test.go") || !callsModels(filepath.Dir(path)) {
		return nil
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		s, ok := textOf(e)
		if ok && len(s) >= shortPrompt && speaks.MatchString(s) {
			out = append(out, fmt.Sprintf("%s:%d: a prompt belongs into a file in prompts/ (AGENTS.md)", path,
				fset.Position(e.Pos()).Line))
		}
		return !ok
	})
	return out
}

// callsModels tells whether a package uses the LLM Gateway.
func callsModels(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, name := range files {
		src, err := os.ReadFile(name)
		if err == nil && !strings.HasSuffix(name, "_test.go") && bytes.Contains(src, []byte("/ports/llmgateway\"")) {
			return true
		}
	}
	return false
}

// textOf is the text that an expression stands for, also one put together with +. What is no text counts as empty.
func textOf(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(x.Value)
		return s, err == nil && x.Kind == token.STRING
	case *ast.ParenExpr:
		return textOf(x.X)
	case *ast.BinaryExpr:
		a, left := textOf(x.X)
		b, right := textOf(x.Y)
		return a + b, x.Op == token.ADD && (left || right)
	}
	return "", false
}

// The check that a domain refuses with an error of internal/kit/fault, whose kind decides the code and the status, and
// never picks a code by itself.

// coders are the packages that work with the codes of calls: what turns kinds into codes, and what speaks for a service
// outside this process or for the people who sign in.
var coders = []string{"internal/kit/rpc", "internal/people", "internal/llmgateway", "internal/rest"}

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

// The check of the layout: every domain says what it is in a README, and code is in a few large files.

// shortFile is the size below which a file belongs in another file of its package.
const shortFile = 200

// ownLayout are the packages whose files stay apart, because their routes leave one by one.
var ownLayout = []string{"internal/rest"}

// checkLayout looks at the folders of internal and ports of the tree in the current folder: a README in every folder
// of internal that names the packages below it, and no short files next to others.
func checkLayout(root string) []string {
	var out []string
	domains, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil || !exists(filepath.Join(root, "internal", "kit", "fault")) {
		return nil
	}
	for _, d := range domains {
		if d.IsDir() {
			out = append(out, checkReadme(filepath.Join(root, "internal", d.Name()))...)
		}
	}
	for _, top := range []string{"internal", "ports"} {
		for dir, files := range codeUnder(filepath.Join(root, top)) {
			if rel, _ := filepath.Rel(root, dir); !slices.Contains(ownLayout, filepath.ToSlash(rel)) {
				out = append(out, checkShort(files)...)
			}
		}
	}
	slices.Sort(out)
	return out
}

// exists reports whether a path is there.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// checkReadme reports a domain without a README, and the packages that its README does not name.
func checkReadme(dir string) []string {
	name := filepath.Join(dir, "README.md")
	text, err := os.ReadFile(name)
	if err != nil {
		return []string{name + ": a domain says in a README what it is, what its words mean and what it may import"}
	}
	var out []string
	for sub := range codeUnder(dir) {
		rel, _ := filepath.Rel(filepath.Dir(dir), sub)
		if !strings.Contains(string(text), "`"+filepath.ToSlash(rel)+"`") {
			out = append(out, fmt.Sprintf("%s: name the package `%s`", name, filepath.ToSlash(rel)))
		}
	}
	return out
}

// codeUnder is the Go files of every folder below one, by folder, without those that a build tag picks.
func codeUnder(top string) map[string][]string {
	out := map[string][]string{}
	tree := os.DirFS(top)
	_ = fs.WalkDir(tree, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := fs.ReadFile(tree, path)
		if err == nil && !bytes.Contains(src, []byte("//go:build")) {
			full := filepath.Join(top, path)
			out[filepath.Dir(full)] = append(out[filepath.Dir(full)], full)
		}
		return err
	})
	return out
}

// checkShort reports the short files of a package that has another file they fit in: code with code, tests that see
// the package from inside with each other, and those from outside too.
func checkShort(files []string) []string {
	kinds, size := map[string][]string{}, map[string]int{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return []string{err.Error()}
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, src, parser.PackageClauseOnly)
		if err != nil {
			return []string{err.Error()}
		}
		kind := parsed.Name.Name
		if strings.HasSuffix(f, "_test.go") {
			kind += " in a test"
		}
		kinds[kind], size[f] = append(kinds[kind], f), bytes.Count(src, []byte("\n"))
	}
	var out []string
	for _, fs := range kinds {
		for _, f := range fs {
			if len(fs) > 1 && size[f] < shortFile {
				out = append(out, fmt.Sprintf("%s: %d lines are too few for a file of its own, put them into %s", f,
					size[f], filepath.Base(slices.MaxFunc(fs, func(a, b string) int { return size[a] - size[b] }))))
			}
		}
	}
	return out
}

// Telemetry that nobody can forget: a feature with tables of its own measures its work, a client that calls another
// service is measured, and the metrics of the code and of the catalogue are the same ones. A host such as argus-
// platform checks its own code with it too: its metrics are those of core and the ones that it adds.

// measured are the folders whose code runs in production.
var measured = []string{"cmd", "internal", "plugins", "ports", "server"}

// unmeasured are the features and files that need no telemetry of their own, each with the reason.
var unmeasured = map[string]string{
	"internal/kit":                   "tools for the features, which are measured where they are used",
	"internal/llmgateway":            "every model call is reported with telemetry.Call",
	"internal/namespaces":            "only reads and writes rows, which the request and the database report",
	"ports/llmgateway/llmgateway.go": "every model call is reported with telemetry.Call",
	"ports/telemetry/telemetry.go":   "is what measures the others",
}

// senders are the calls that send a metric by its name.
var senders = []string{"Count", "Gauge", "Histogram", "Timed"}

// direct are the names of net/http that call another service past telemetry.Client.
var direct = []string{"DefaultClient", "Get", "Head", "Post", "PostForm"}

// catalogue is where core lists its metrics. A tree that has it has to send them all.
const catalogue = "ports/telemetry/telemetry.go"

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
	if d.IsDir() {
		if d.Name() == "migrations" && strings.HasPrefix(at, "internal/") {
			s.owners = append(s.owners, strings.TrimSuffix(filepath.ToSlash(filepath.Dir(at)), "/store"))
		}
		return nil
	}
	s.owner = s.owner || at == catalogue
	if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	s.read(fset, f, at)
	return nil
}

// read notes what one file measures.
func (s *sight) read(fset *token.FileSet, f *ast.File, at string) {
	r := &reader{sight: s, dir: filepath.ToSlash(filepath.Dir(at)), free: unmeasured[at] != "",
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
			if at == catalogue && lists(n) {
				return false
			}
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
	dir      string
	free     bool              // the file is one of those that need no telemetry
	wrapped  map[ast.Node]bool // what stands inside telemetry.Client
	complain func(n ast.Node, metric, text string)
}

// call notes a call of the telemetry package.
func (r *reader) call(n *ast.CallExpr) {
	switch name := member(n.Fun, "telemetry"); {
	case name == "Work" || name == "Span":
		r.features[r.dir] = true
	case name == "Register":
		r.sinks[r.dir] = true
	case name == "Client":
		ast.Inspect(n, func(in ast.Node) bool { r.wrapped[in] = true; return true })
	case slices.Contains(senders, name) && len(n.Args) > 0:
		at := min(len(n.Args)-1, map[string]int{"Histogram": 1, "Timed": 1}[name])
		if metric := text(n.Args[at]); metric != "" {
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

// lists reports whether a value in the catalogue's own file is the catalogue.
func lists(n *ast.CompositeLit) bool {
	m, ok := n.Type.(*ast.MapType)
	if !ok {
		return false
	}
	of, ok := m.Value.(*ast.Ident)
	return ok && of.Name == "Metric"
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
