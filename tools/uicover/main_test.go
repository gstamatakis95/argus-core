// Tests of finding the controls of the workbench, of the copy that reports them, and of the list of unused ones.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// script has a control of every kind, with the brackets and commas in them that are easy to take for their end.
const script = "// <a href=\"nowhere\">\n" +
	"useKeys([[[\"j\", \"ArrowDown\"], \"Next\", () => move(1, 2)], [[\"o\"], `Open ${name}`, open]])\n" +
	"addEventListener(\"pointerdown\", close, true)\n" +
	"html`<a class=\"x\" href=${to}>go</a><button onClick=${() => act(\"},`\", /[)}]/, `${a}, ${{ b }}`)}>" +
	"</button><${Pick} onPick=${pick}/>`\n"

// TestScan checks each control is found once, where it is, with the whole of its code.
func TestScan(t *testing.T) {
	want := []struct{ what, code string }{
		{`key ["j", "ArrowDown"]`, "() => move(1, 2)"},
		{`key ["o"]`, "open"},
		{"pointerdown", "close"},
		{"link", ""},
		{"onClick", "() => act(\"},`\", /[)}]/, `${a}, ${{ b }}`)"},
		{"onPick", "pick"},
	}
	got := scan("x.js", script)
	if len(got) != len(want) {
		t.Fatalf("found %d controls, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if c := got[i]; c.what != w.what || script[c.from:c.to] != w.code {
			t.Errorf("control %d is %s %q, want %s %q", i, c.what, script[c.from:c.to], w.what, w.code)
		}
	}
	if got[2].line != 3 || got[4].line != 4 {
		t.Errorf("lines %d and %d, want 3 and 4", got[2].line, got[4].line)
	}
}

// TestWrap checks the copy reports a handler and marks a link, and leaves the rest as it was.
func TestWrap(t *testing.T) {
	out := wrap(script, scan("x.js", script))
	for _, part := range []string{`<a data-control="x.js:4:`, `, close), true)`, `, pick)}/>`, `, () => move(1, 2))]`} {
		if !strings.Contains(out, part) {
			t.Errorf("no %s in\n%s", part, out)
		}
	}
	if !strings.HasPrefix(out, "// <a href=\"nowhere\">\n") {
		t.Error("a comment was changed")
	}
}

// TestUnused checks a control counts as used only when its own name was noted.
func TestUnused(t *testing.T) {
	all := scan("x.js", script)
	left := unused(all, all[0].id()+"\n"+all[4].id()+"0\n")
	if len(left) != len(all)-1 {
		t.Errorf("%d of %d are unused, want all but one", len(left), len(all))
	}
	var out strings.Builder
	if !report(&out, all, left) || !strings.Contains(out.String(), "workbench/app/js/x.js:4: ") {
		t.Errorf("the report is\n%s", out.String())
	}
	if report(&out, all, nil) {
		t.Error("nothing is left, and the report fails")
	}
}

// TestCopyOfTheWorkbench checks the real workbench can be copied, with the reporter in its page.
func TestCopyOfTheWorkbench(t *testing.T) {
	t.Chdir("../..")
	dir := filepath.Join(t.TempDir(), "app")
	if err := write(app, dir, "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"index.html": "/app/js/report.js", "js/report.js": "http://127.0.0.1:1"} {
		text, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), want) {
			t.Errorf("%s does not name %s", file, want)
		}
	}
	if all, err := controls(app); err != nil || len(all) < 1000 {
		t.Errorf("%d controls in the workbench, %v", len(all), err)
	}
}
