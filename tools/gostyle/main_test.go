// Tests of gostyle on small files written to a temporary folder.

package main

import (
	"go/parser"
	"go/token"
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

// Tests of the rule against LISTEN/NOTIFY and triggers.

// TestCheckPostgres finds every way to use a forbidden feature and passes what only looks like one.
func TestCheckPostgres(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.sql")
	for line, want := range map[string]int{
		"SELECT pg_notify('c', 'x');":                        1,
		"LISTEN jobs;":                                       1,
		"listen jobs;":                                       1,
		"NOTIFY jobs, 'x';":                                  1,
		`conn.Exec(ctx, "LISTEN "+channel)`:                  1,
		"conn.WaitForNotification(ctx)":                      1,
		"CREATE TRIGGER t AFTER INSERT ON jobs":              1,
		"create or replace constraint trigger t":             1,
		"CREATE EVENT TRIGGER t":                             1,
		"CREATE FUNCTION f() RETURNS trigger":                1,
		"DROP TRIGGER IF EXISTS t ON jobs;":                  0,
		"-- LISTEN/NOTIFY is forbidden":                      0,
		"address to listen on":                               0,
		`net.Listen("tcp", addr)`:                            0,
		"signal.NotifyContext(ctx)":                          0,
		"The cron trigger creates a run":                     0,
		"CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql;": 0,
	} {
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := checkPostgres(path); len(got) != want {
			t.Errorf("%q: %v, want %d problems", line, got, want)
		}
	}
}

// Tests of the check of refusals.

// TestRefusals looks for codes in a domain, in a package that may have them, and in a tree without kinds.
func TestRefusals(t *testing.T) {
	src := "package x\n\nvar err = connect.NewError(connect.CodeNotFound, nil)\n"
	for _, c := range []struct {
		path     string
		hasKinds bool
		want     int
	}{{"internal/knowledge/review/x.go", true, 1}, {"./internal/knowledge/review/x.go", true, 1},
		{"internal/kit/rpc/x.go", true, 0},
		{"internal/knowledge/review/x_test.go", true, 0}, {"internal/app/x.go", false, 0}, {"server/x.go", true, 0}} {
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

// TestLayout looks at a tree with a README that names one of two packages, and with a short file beside a long one.
func TestLayout(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		at := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := "package a\n" + strings.Repeat("\n", shortFile)
	put("internal/kit/README.md", "`kit/fault`")
	put("internal/kit/fault/fault.go", "package fault\n")
	put("internal/a/README.md", "`a`")
	put("internal/a/a.go", long)
	put("internal/a/b.go", "package a\n")
	put("internal/a/a_test.go", "package a_test\n")
	put("internal/a/a_inside_test.go", "package a\n")
	put("internal/a/below/below.go", "package below\n")
	put("internal/b/b.go", "package b\n")
	got := strings.Join(checkLayout(root), "\n")
	for _, want := range []string{"name the package `a/below`", "b.go: 1 lines are too few", "in a README what it is"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("%q is not there once:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n") + 1; n != 3 {
		t.Errorf("%d problems:\n%s", n, got)
	}
}
