// Tests of what makes an entry: the shapes it is read from, what is refused, and the document it becomes.

package entries

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// read collects the entries and the errors of a text.
func read(t *testing.T, text, mapping string) ([]Entry, []string) {
	t.Helper()
	l, err := NewLines("s", strings.NewReader(text), mapping)
	if err != nil {
		t.Fatal(err)
	}
	var out []Entry
	var bad []string
	for e, err := range l.Entries(context.Background(), "") {
		if err != nil {
			bad = append(bad, e.ID)
			continue
		}
		out = append(out, e)
	}
	return out, bad
}

// TestLines reads both ways of writing a cancellation and goes on after a line that is broken.
func TestLines(t *testing.T) {
	got, bad := read(t, `{"id":"b","text":"x","cancels":["a",{"id":"c","from":"2026-02-01"},{"id":"d","void":true}]}

{broken
{"id":"e","text":"last line"}`, "")
	want := []Cancel{{ID: "a"}, {ID: "c", From: "2026-02-01"}, {ID: "d", Void: true}}
	if len(got) != 2 || !reflect.DeepEqual(got[0].Cancels, want) || !reflect.DeepEqual(bad, []string{"line 3"}) {
		t.Fatalf("%+v %v", got, bad)
	}
}

// TestMapping makes entries out of records of another shape: several from one line, none from another.
func TestMapping(t *testing.T) {
	got, bad := read(t, `{"key":1,"msgs":["one","two"]}
{"key":2,"msgs":[]}
{"key":3,"msgs":7}`, `.key as $k | .msgs | to_entries[] | {id: "\($k)-\(.key)", text: .value}`)
	if len(got) != 2 || got[1].ID != "1-1" || got[1].Text != "two" || len(bad) != 1 {
		t.Fatalf("%+v %v", got, bad)
	}
	if _, err := NewLines("s", nil, "{"); err == nil {
		t.Fatal("a broken mapping is taken")
	}
}

// TestCheck refuses what cannot be stored as it is meant.
func TestCheck(t *testing.T) {
	for want, e := range map[string]Entry{
		"no id":           {Text: "x"},
		"no text":         {ID: "a"},
		"happened_at":     {ID: "a", Text: "x", HappenedAt: "last week"},
		"not after":       {ID: "a", Text: "x", HappenedAt: "2026-02-01", ValidTo: "2026-02-01"},
		"cancels[0].from": {ID: "a", Text: "x", Cancels: []Cancel{{ID: "b", From: "soon"}}},
		"cancels[0] has":  {ID: "a", Text: "x", Cancels: []Cancel{{}}},
	} {
		if err := e.Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	ok := Entry{ID: "a", Text: "x", ValidFrom: "2026-01-01", ValidTo: "2026-01-02T08:00:00Z"}
	if err := ok.Check(); err != nil {
		t.Error(err)
	}
}

// TestDocument keeps the times out of the text and names what is cancelled as the store names it.
func TestDocument(t *testing.T) {
	e := Entry{ID: "b", Text: " It broke. ", People: []string{"Ann", "Bo"}, Tags: []string{"db"},
		RecordedAt: "2026-01-02", ValidTo: "2026-02-01", Cancels: []Cancel{{ID: "a"}}}
	if got := e.Body(); got != "People: Ann, Bo\nTags: db\n\nIt broke.\n" {
		t.Errorf("%q", got)
	}
	m := e.Meta("s")
	if m[documents.MetaDate] != "2026-01-02" || m[documents.MetaTo] != "2026-02-01" || m[documents.MetaFrom] != nil {
		t.Errorf("%v", m)
	}
	if c := m[documents.MetaCancels].([]any)[0].(map[string]any); c[documents.CancelRef] != "s/a" {
		t.Errorf("%v", c)
	}
}

// TestLongNumbersKeepTheirDigits maps ids that differ only behind the digits that a float holds, and refuses a line
// with two values.
func TestLongNumbersKeepTheirDigits(t *testing.T) {
	in := `{"n":1234567890123456789,"t":"one"}` + "\n" + `{"n":1234567890123456780,"t":"two"}` + "\n" +
		`{"n":1.5,"t":"three"}` + "\n" + `{"n":4,"t":"four"} {}` + "\n"
	l, err := NewLines("x", strings.NewReader(in), `{id: (.n|tostring), text: .t}`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for e, err := range l.Entries(t.Context(), "") {
		got = append(got, fmt.Sprint(e.ID, " ", e.Text, " ", err != nil))
	}
	want := "1234567890123456789 one false, 1234567890123456780 two false, 1.5 three false, line 4  true"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("got %s, want %s", s, want)
	}
}
