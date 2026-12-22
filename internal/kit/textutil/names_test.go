// Tests of which spellings name one person.

package textutil

import (
	"strings"
	"testing"
)

// TestNameKey compares every two of a few names with strings.EqualFold.
func TestNameKey(t *testing.T) {
	names := []string{"Ilker", "İlker", "ılker", "ILKER", "ilker", "Kim", "\u212Aim", "Jonas", "Jona\u017F",
		"Σας", "σασ", "Straße", "STRASSE", ""}
	for _, a := range names {
		for _, b := range names {
			if got := SameName(" "+a+"\t", b); got != strings.EqualFold(a, b) {
				t.Errorf("%q and %q: %v", a, b, got)
			}
		}
	}
}
