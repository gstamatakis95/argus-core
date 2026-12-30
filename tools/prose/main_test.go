// Tests of what counts as prose.

package main

import (
	"testing"
)

// TestBad checks that prose is caught and code is left alone.
func TestBad(t *testing.T) {
	for text, want := range map[string]bool{
		"One thing; another.":           true,
		"One thing — another.":          true,
		"Set `a=1;b=2` and go on.":      false,
		"See [this](https://x.org/a;b)": false,
		"Fish &amp; chips":              false,
	} {
		if Bad(text) != want {
			t.Errorf("Bad(%q) = %v", text, !want)
		}
	}
}

// TestMarkdown checks that fenced blocks are skipped.
func TestMarkdown(t *testing.T) {
	if got := markdown("a\n```\nx; y\n```\nb"); len(got) != 2 {
		t.Errorf("got %d lines, want 2", len(got))
	}
}

// TestPage checks that the code of a guide is skipped, and that its lines keep their numbers.
func TestPage(t *testing.T) {
	got := page("<p>a</p>\n<pre><code>x; y\nz;</code></pre>\n<p>b; c</p>")
	if len(got) != 4 || Bad(got[1].text) || Bad(got[2].text) || !Bad(got[3].text) || got[3].number != 4 {
		t.Errorf("got %v", got)
	}
}

// TestFaults checks what is found wrong in the HTML of a guide.
func TestFaults(t *testing.T) {
	if got := faults("<h1>A</h1>\n<h2 id=\"b\">B</h2>\n<p><strong>C</strong></p>\n"); len(got) != 0 {
		t.Errorf("a good guide has %q", got)
	}
	bad := `<h1>A</h1><h2>no id</h2><div>x</div><h3 id="a">A</h3><h3 id="a">A</h3><p><strong>open</p>`
	if got := faults(bad); len(got) != 4 {
		t.Errorf("four faults read as %q", got)
	}
	named := `<h2 id="why">Why <em>it</em> is</h2><h3 id="what-is-x">What is <code>X</code>?</h3>`
	if got := misnamed(named); len(got) != 1 {
		t.Errorf("one wrong address read as %q", got)
	}
	if !isGuide("docs/pages/time.html") || isGuide("workbench/app/index.html") {
		t.Error("only docs/pages holds guides")
	}
}

// TestDead checks that a missing file is reported and that addresses and anchors are left alone.
func TestDead(t *testing.T) {
	got := dead("main.go", "[a](main_test.go) [b](gone.md#x) [c](https://x.org) [d](#top) "+
		`<a href="lost.html#x"><img src="main.go"></a>`)
	if len(got) != 2 || got[0] != "gone.md" || got[1] != "lost.html" {
		t.Errorf("got %v, want gone.md and lost.html", got)
	}
}

// TestScript checks what counts as a semicolon to drop in JavaScript, and what is prose there.
func TestScript(t *testing.T) {
	for text, want := range map[string]int{
		"const a = 1;":                               1,
		"const a = 1":                                0,
		"for (let i = 0; i < 3; i++) go(i)":          0,
		"for (let i = 0; i < 3; i++) { go(i); }":     1,
		"const a = \"x;\" + 'y;' + `z;${b(\";\")}`":  0,
		"const a = `${() => { go(); }}`":             1,
		"const re = /[/;]\\/;/g, half = a / b;":      1,
		"type A = { b: string; c: number }":          1,
		"const s = html`<b style=\"a:b;c:d\">x</b>`": 0,
	} {
		if code, _ := script(text); len(code) != want {
			t.Errorf("script(%q) has %d, want %d", text, len(code), want)
		}
	}
	for text, want := range map[string]bool{
		"go() // first; then":                     true,
		"/* first;\n * then */":                   true,
		"html`<b>One; ${two}</b>`":                true,
		"html`<b title=\"a;b\">${a} &amp; b</b>`": false,
		"`path=/; SameSite=Lax`":                  false,
	} {
		_, prose := script(text)
		bad := false
		for _, l := range prose {
			bad = bad || Bad(l.text)
		}
		if bad != want {
			t.Errorf("the prose of %q is bad: %v, want %v", text, bad, want)
		}
	}
}

// TestShell checks what counts as a semicolon to drop in a shell script.
func TestShell(t *testing.T) {
	for text, want := range map[string]int{
		"if a; then":                        1,
		"if a\nthen b\nfi":                  0,
		"case $a in\n  x) b ;;\nesac":       0,
		"echo 'a; b' \"c; d\" \\; # e; f":   0,
		"psql <<SQL\nSELECT 1;\nSQL\na; b":  1,
		"python3 -c 'import json\nx; y'\na": 0,
	} {
		if got := shell(text); len(got) != want {
			t.Errorf("shell(%q) has %d, want %d", text, len(got), want)
		}
	}
}
