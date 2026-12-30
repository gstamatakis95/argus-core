// Tests of gostyle on small files written to a temporary folder.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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

// TestTelemetry finds a feature that measures nothing, clients nobody measures, and metrics that do not match.
func TestTelemetry(t *testing.T) {
	root := t.TempDir()
	for path, body := range map[string]string{
		"internal/quiet/migrations/00001_first.go": "",
		"internal/quiet/quiet.go": "var c = &http.Client{}\n\nvar r, _ = http.Get(\"x\")\n\n" +
			"func f() { telemetry.Count(\"argus.made.up\", 1, nil) }",
		"internal/loud/migrations/00001_first.go": "",
		catalogue: "",
		"internal/own/own.go": "var m = map[string]telemetry.Metric{\"argus.own\": {Kind: \"count\"}}\n\n" +
			"func f() { telemetry.Count(\"argus.own\", 1, nil) }",
		"internal/sink/sink.go": "var c = &http.Client{}\n\nfunc f() { telemetry.Register(\"mine\", nil) }",
		"internal/loud/loud.go": "var c = telemetry.Client(\"x\", &http.Client{})\n\n" +
			"func f() { telemetry.Work(nil, \"loud\", \"x\"); telemetry.Count(\"argus.sent\", 1, nil) }",
	} {
		file := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("package x\n\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := checkTelemetry(root, map[string]telemetry.Metric{"argus.sent": {Kind: "count"},
		"argus.silent": {Kind: "count"}})
	want := []string{"internal/quiet/quiet.go:3: a client", "internal/quiet/quiet.go:5: a request",
		"internal/quiet/quiet.go:7: argus.made.up", "internal/quiet: has tables", "nothing sends argus.silent"}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("problem %d is %q, want %q", i, got[i], want[i])
		}
	}
}
