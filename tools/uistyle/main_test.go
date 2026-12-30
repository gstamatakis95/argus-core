// Tests of the UI style check: what it refuses, and what it leaves alone.

package main

import (
	"testing"
)

// TestFaults looks at one line at a time.
func TestFaults(t *testing.T) {
	for line, bad := range map[string]bool{
		`if (confirm("Sure?")) go()`:                  true,
		`if (await askFirst("Sure?")) go()`:           false,
		`x.prompt(1)`:                                 false,
		`// confirm("in a comment")`:                  false,
		`<h1>Facts</h1>`:                              true,
		`<div class="modal">`:                         true,
		`<p style="margin:0">`:                        true,
		`<th style="width:44%">`:                      false,
		"<i style=\"left:${x}%\">":                    false,
		`<${PageHead} title="Facts"/>`:                false,
		`document.head.append(createElement("link"))`: true,
	} {
		if got := faults("facts.js", line); (len(got) > 0) != bad {
			t.Errorf("%s: %v", line, got)
		}
	}
	for line, bad := range map[string]bool{
		`.a { color: #fff; }`:                                    true,
		`.a { background: rgba(0,0,0,.4); }`:                     true,
		`.a { color: var(--ink); }`:                              false,
		`  --ink: #13262c; --line: #cbd4d1;`:                     false,
		`#root { margin: 0; }`:                                   false,
		`.a { font-size: .875rem; }`:                             true,
		`.a { font: var(--t-md)/1.4 var(--ui); padding: 1rem; }`: false,
		`.a text { font-size: 12px; }`:                           false,
	} {
		if got := faults("app.css", line); (len(got) > 0) != bad {
			t.Errorf("%s: %v", line, got)
		}
	}
	if got := faults("parts.js", `<h1>${title}</h1>`); len(got) > 0 {
		t.Errorf("parts.js is where the title is made: %v", got)
	}
}

// TestMissing finds a screen that the guide leaves out.
func TestMissing(t *testing.T) {
	list := `["", [["overview", "Overview"], ["ask", "Ask"]]]`
	if got := missing(list, "Start at <code>#/overview</code>."); len(got) != 1 || got[0] != "ask" {
		t.Errorf("only ask is missing, not %v", got)
	}
}
