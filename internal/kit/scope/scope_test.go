// Tests for scope names and parsing.

package scope

import "testing"

// TestParse checks the accepted spellings and a refused name.
func TestParse(t *testing.T) {
	if s, _ := Parse(""); s != Default {
		t.Fatal("empty is the default scope")
	}
	if s, _ := Parse("acme"); s.Key() != "acme/default" || s.Slug() != "acme--default" {
		t.Fatal(s)
	}
	if _, err := Parse("Acme/x"); err == nil {
		t.Fatal("upper case is refused")
	}
}
