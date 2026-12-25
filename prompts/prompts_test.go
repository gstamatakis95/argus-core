// Tests of the prompts: the folder of an operator, what is refused, and that code, files and README.md agree.

package prompts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// folder makes a folder with one file in it.
func folder(t *testing.T, name, text string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestFolder uses a prompt of an operator, keeps the others, and goes back to the shipped ones.
func TestFolder(t *testing.T) {
	was, other := Text("knowledge/contradict_message"), Text("ask/answer")
	dir := folder(t, "knowledge/contradict_message.txt", "New: {newer}\r\nOld: {older}\n")
	names, err := UseFolder(dir)
	if err != nil || !slices.Equal(names, []string{"knowledge/contradict_message"}) {
		t.Fatalf("%v %v", names, err)
	}
	if got := Fill("knowledge/contradict_message", "newer", "{older}", "older", "x"); got != "New: {older}\nOld: x" {
		t.Errorf("filled in as %q", got)
	}
	if Text("ask/answer") != other {
		t.Error("a prompt that is not in the folder changed")
	}
	if _, err := UseFolder(""); err != nil || Text("knowledge/contradict_message") != was {
		t.Errorf("without a folder: %v", err)
	}
}

// TestChats reads the prompts that LoCoMo brings for private chats, which must still fit the shipped ones.
func TestChats(t *testing.T) {
	names, err := UseFolder(filepath.Join("..", "benchmarks", "locomo", "chats", "prompts"))
	if err != nil || !slices.Equal(names, []string{"ask/answer", "extraction/open"}) {
		t.Errorf("%v %v", names, err)
	}
	if _, err := UseFolder(""); err != nil {
		t.Error(err)
	}
}

// TestRefused names what is wrong with a folder.
func TestRefused(t *testing.T) {
	for _, c := range [][3]string{
		{"ask/anser.txt", "x", "no prompt has this name"},
		{"ask/answer.txt", " \n", "is empty"},
		{"ask/answer_message.txt", "{question}", "needs the placeholders"},
		{"ask/answer.txt", "Say {this}", "needs the placeholders"},
	} {
		if _, err := UseFolder(folder(t, c[0], c[1])); err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%s: %v, want %q", c[0], err, c[2])
		}
	}
	if _, err := UseFolder("no-such-folder"); err == nil {
		t.Error("a folder that is missing was ignored")
	}
}

// uses lists the prompts that the code asks for, with the placeholders it fills.
func uses(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != ".." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"gen", "prompts",
			"node_modules"}, d.Name())) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && reads(c) {
				out[literal(t, p, c.Args[0])] = filled(t, p, c.Args[1:])
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// reads tells whether a call asks for a prompt.
func reads(c *ast.CallExpr) bool {
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != "Text" && s.Sel.Name != "Fill" {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "prompts"
}

// filled lists the placeholders that a call fills.
func filled(t *testing.T, file string, args []ast.Expr) []string {
	t.Helper()
	var out []string
	for i := 0; i < len(args); i += 2 {
		out = append(out, "{"+literal(t, file, args[i])+"}")
	}
	slices.Sort(out)
	return out
}

// literal is the value of a text in the code.
func literal(t *testing.T, file string, e ast.Expr) string {
	t.Helper()
	l, ok := e.(*ast.BasicLit)
	if !ok {
		t.Fatalf("%s: write the name of a prompt and of a placeholder as a text, so that it can be found", file)
	}
	s, err := strconv.Unquote(l.Value)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestCodeFilesAndGuideAgree finds a prompt that is missing, one that nobody uses, one with other placeholders than
// the code fills, and one that README.md does not list.
func TestCodeFilesAndGuideAgree(t *testing.T) {
	guide, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	used, all := uses(t), shipped()
	for name, fills := range used {
		if text, ok := all[name]; !ok {
			t.Errorf("the code asks for %s, which has no file", name)
		} else if has := places(text); !slices.Equal(has, fills) {
			t.Errorf("%s has the placeholders %v and the code fills %v", name, has, fills)
		}
	}
	for name := range all {
		if _, ok := used[name]; !ok {
			t.Errorf("nothing uses %s", name)
		}
		if !strings.Contains(string(guide), "]("+name+ending+")") {
			t.Errorf("README.md does not list %s", name)
		}
	}
}
