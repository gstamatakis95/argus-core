// Tests of gostyle on small files written to a temporary folder.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheck finds each kind of problem once and passes a clean file.
func TestCheck(t *testing.T) {
	dir := t.TempDir()
	bad := "package x\n\nfunc a() {\n\t// inside\n}\n\n// B is fine.\nfunc B() {}\n\nvar s = \"" +
		strings.Repeat("x", 120) + "\"\n"
	good := "// Package x is fine.\npackage x\n\n// A does nothing.\nfunc A() {\n\t_ = 1 //nolint:gosec\n}\n"
	for name, src := range map[string]string{"bad.go": bad, "good.go": good} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := strings.Join(Check(filepath.Join(dir, "bad.go")), "\n")
	for _, want := range []string{"top comment", "a needs a doc comment", "comment inside the body", "characters"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "B needs") {
		t.Errorf("B has a doc comment:\n%s", got)
	}
	if p := Check(filepath.Join(dir, "good.go")); len(p) != 0 {
		t.Errorf("clean file flagged: %v", p)
	}
}

// TestPrompts finds a prompt in a package that calls models, and leaves other long texts and other packages alone.
func TestPrompts(t *testing.T) {
	ask := "\"You answer one question about a graph. \" +\n\t" +
		"\"Use only the data that you are given, and say so when it is not enough.\""
	note := "\"The model gave no usable answer for a part of this file. What it did answer is stored, for later.\""
	gateway := "import _ \"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway\"\n\n"
	for _, c := range []struct {
		imports, text string
		found         bool
	}{{gateway, ask, true}, {gateway, note, false}, {"", ask, false}} {
		file := filepath.Join(t.TempDir(), "x.go")
		src := "// Package x is fine.\npackage x\n\n" + c.imports + "const s = " + c.text + "\n"
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(Check(file), "\n"); strings.Contains(got, "a prompt belongs") != c.found {
			t.Errorf("found %q in\n%s", got, src)
		}
	}
}
