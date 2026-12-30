// Tests of the place in the page that belongs to the host.

package workbench

import (
	"io/fs"
	"strings"
	"testing"
)

// TestWithHead checks that a host's HTML ends the head of the real page, and that nothing else changes.
func TestWithHead(t *testing.T) {
	page, err := fs.ReadFile(App(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(WithHead(page, "")); got != string(page) {
		t.Error("nothing to add changed the page")
	}
	const tag = `<script src="https://example.org/monitor.js"></script>`
	got := string(WithHead(page, tag))
	if strings.Replace(got, tag, "", 1) != string(page) || !strings.Contains(got, tag+"</head>") {
		t.Errorf("the page is %s", got)
	}
}
