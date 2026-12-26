// Times said in a text, and the days they stand for.

package knowledge

import (
	"strings"
	"testing"
)

// TestSpokenDays reads a text of Wednesday 3 May 2023, and leaves out what has no fixed meaning.
func TestSpokenDays(t *testing.T) {
	for _, x := range []struct{ text, want string }{
		{"Last week I hiked, and last week I ran.", "Last week: 2023-04-24 to 2023-04-30"},
		{"We met yesterday, not last Friday.", "yesterday: 2023-05-02, last Friday: 2023-04-28"},
		{"Last weekend was fun.", "Last weekend: 2023-04-29 to 2023-04-30"},
		{"two weeks ago or 3 days ago", "two weeks ago: 2023-04-17 to 2023-04-23, 3 days ago: 2023-04-30"},
		{"a month ago, five years ago", "a month ago: 2023-04, five years ago: 2018"},
		{"next month we move", "next month: 2023-06"},
		{"a few weeks ago, this Friday, next Friday, today, on Monday, in May", ""},
	} {
		var got []string
		for _, y := range SpokenDays(x.text, "2023-05-03T10:00:00Z") {
			got = append(got, y.Phrase+": "+y.Days)
		}
		if strings.Join(got, ", ") != x.want {
			t.Errorf("%q: %v, want %v", x.text, got, x.want)
		}
	}
	if got := SpokenDays("yesterday", ""); got != nil {
		t.Errorf("without a day: %v", got)
	}
}

// TestSpokenStart gives the first day of a phrase that is only a time, and nothing for the others.
func TestSpokenStart(t *testing.T) {
	for phrase, want := range map[string]string{
		"last week": "2023-04-24", "Last weekend": "2023-04-29", "since last month": "2023-04-01",
		"last year": "2022-01-01", "yesterday": "2023-05-02", "two weeks ago": "2023-04-19",
		"last Friday": "2023-04-28", "the week before last": "2023-04-17", "until last week": "", "March": "",
		"last week's call": "", "a few weeks ago": "", "": "",
	} {
		if got := SpokenStart(phrase, "2023-05-03"); got != want {
			t.Errorf("%q: %q, want %q", phrase, got, want)
		}
	}
	if got := SpokenStart("yesterday", ""); got != "" {
		t.Errorf("without a day: %q", got)
	}
}
