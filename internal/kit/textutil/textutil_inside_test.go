// Tests of which spellings name one person.

package textutil

import (
	"strings"
	"testing"
)

// Tests of the names that number or code a thing.

// Tests for text normalisation and seeded ids. The expected values come from the first version.

// Tests of when two spellings are one value.

// Tests of the words of a text, of learning a form and of reading texts by it.

// TestTokens finds words of any script and tells what varies.
func TestTokens(t *testing.T) {
	var got []string
	for _, x := range FormTokens("User-7 read S3 at 12:30 in Αθήνα, 東京 7f9c4a2 v2", 100) {
		k := x.Key
		if x.Varies {
			k = "#"
		}
		got = append(got, k)
	}
	if want := "user # read s3 at # # in αθηνα 東 京 # v2"; strings.Join(got, " ") != want {
		t.Errorf("%q, want %q", strings.Join(got, " "), want)
	}
	if n := len(FormTokens("a b c d", 2)); n != 2 {
		t.Errorf("%d words, want 2", n)
	}
}

// TestLongLines quotes a part of a line that is long.
func TestLongLines(t *testing.T) {
	long := strings.Repeat("the same words again and ", 20)
	f, _ := LearnForm([]string{long + "a1 is here " + long, long + "b2 is here " + long})
	got, ok := f.Read(long + "c3 is here " + long)
	if !ok || len(got) != 1 || got[0].Text != "c3" || len(got[0].Quote) > quoteLong ||
		!strings.Contains(got[0].Quote, "c3") {
		t.Errorf("%v %+v", ok, got)
	}
}
