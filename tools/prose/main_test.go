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
