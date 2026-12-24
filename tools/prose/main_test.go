// Tests of what counts as prose.
package main

import "testing"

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

// TestDead checks that a missing file is reported and that addresses and anchors are left alone.
func TestDead(t *testing.T) {
	got := dead("main.go", "[a](main_test.go) [b](gone.md#x) [c](https://x.org) [d](#top)")
	if len(got) != 1 || got[0] != "gone.md" {
		t.Errorf("got %v, want gone.md", got)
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
