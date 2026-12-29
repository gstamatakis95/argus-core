// Tests of the words of a text, of learning a form and of reading texts by it.

package form

import (
	"reflect"
	"strings"
	"testing"
)

// TestTokens finds words of any script and tells what varies.
func TestTokens(t *testing.T) {
	var got []string
	for _, x := range Tokens("User-7 read S3 at 12:30 in Αθήνα, 東京 7f9c4a2 v2", 100) {
		k := x.Key
		if x.Varies {
			k = "#"
		}
		got = append(got, k)
	}
	if want := "user # read s3 at # # in αθηνα 東 京 # v2"; strings.Join(got, " ") != want {
		t.Errorf("%q, want %q", strings.Join(got, " "), want)
	}
	if n := len(Tokens("a b c d", 2)); n != 2 {
		t.Errorf("%d words, want 2", n)
	}
}

// TestDifferences finds the places where texts differ, with what stands there.
func TestDifferences(t *testing.T) {
	got := Differences([]string{"User alice signed in from Athens today", "User bob signed in from Athens today",
		"User bob signed in from New York today", "User carol signed in from Athens today"}, 5)
	if len(got) != 2 || got[0].Before != "User" || got[0].After != "signed in from" || got[0].Different != 3 ||
		got[0].Values[0] != (Value{"bob", 2}) || got[1].Values[1] != (Value{"New York", 1}) {
		t.Errorf("%+v", got)
	}
	if got := Differences([]string{"one"}, 5); got != nil {
		t.Errorf("one text differs from itself: %v", got)
	}
	if got := Differences([]string{"", "a b"}, 5); len(got) != 1 {
		t.Errorf("an empty text and another: %v", got)
	}
}

// notices are texts of one wording.
var notices = []string{
	"Login failed for user bob from 10.0.0.7 on host web-1 after 3 attempts at 2026-12-03T10:00:05Z, path /srv/a",
	"Login failed for user alice from 10.0.0.9 on host web-2 after 5 attempts at 2026-12-03T10:04:15Z, path /srv/b/c",
	"Login failed for user carol from 10.0.1.2 on host web-3 after 4 attempts at 2026-12-04T11:00:00Z, path /srv/a",
}

// TestForm learns a form and reads a text by it that it was not learned from.
func TestForm(t *testing.T) {
	f, ds := Learn(notices)
	if len(f.Gaps) != 6 || len(ds) != 6 || ds[2].Values[0].Text != "web-1" || ds[0].Before != "failed for user" {
		t.Fatalf("form %+v, differences %+v", f, ds)
	}
	for i, n := range strings.Fields("user ip host attempts time path") {
		f.Gaps[i].Name = n
	}
	text := "Έγινε:\nLogin failed for user Zoë Lee from 192.168.7.1 on host db.eu-9 after 12 attempts at 2027-01-01, " +
		"path /x/"
	got, ok := f.Read(text)
	if !ok || len(got) != 6 {
		t.Fatalf("%v %+v", ok, got)
	}
	said, runes := map[string]string{}, []rune(text)
	for _, v := range got {
		said[v.Name] = v.Text
		if string(runes[v.Start:v.End]) != v.Text || string(runes[v.QuoteStart:v.QuoteEnd]) != v.Quote ||
			!strings.HasPrefix(v.Quote, "Login") {
			t.Errorf("place of %+v", v)
		}
	}
	want := map[string]string{"user": "Zoë Lee", "ip": "192.168.7.1", "host": "db.eu-9", "attempts": "12",
		"time": "2027-01-01", "path": "/x/"}
	if !reflect.DeepEqual(said, want) {
		t.Errorf("%v, want %v", said, want)
	}
}

// TestOtherTexts reads texts that do not follow a form, and one with empty places.
func TestOtherTexts(t *testing.T) {
	f, _ := Learn(notices)
	for _, other := range []string{"", "The coffee machine on floor 3 is broken"} {
		if _, ok := f.Read(other); ok {
			t.Errorf("%q follows the form", other)
		}
	}
	if got, ok := f.Read("Login failed for user from 10.0.0.7 on host web-1 after attempts at 2, path /srv/a"); !ok ||
		len(got) != 4 {
		t.Errorf("empty gaps: %v %+v", ok, got)
	}
}

// TestLongLines quotes a part of a line that is long.
func TestLongLines(t *testing.T) {
	long := strings.Repeat("the same words again and ", 20)
	f, _ := Learn([]string{long + "a1 is here " + long, long + "b2 is here " + long})
	got, ok := f.Read(long + "c3 is here " + long)
	if !ok || len(got) != 1 || got[0].Text != "c3" || len(got[0].Quote) > quoteLong ||
		!strings.Contains(got[0].Quote, "c3") {
		t.Errorf("%v %+v", ok, got)
	}
}
