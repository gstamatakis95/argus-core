// Tests of the header rows given to the later parts of a long table.

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	head  = "| Account | Plan |"
	table = "Pläne\n\n" + head + "\n| --- | --- |\n| Acme | Summit |\n| Beta | Apex |\n\nThe end | of it.\n"
)

// place is where words stand in the table, in code points.
func place(words string) int {
	before, _, _ := strings.Cut(table, words)
	return len([]rune(before))
}

// TestHeaderAbove finds the header of the table that a position lies in, and none where a table starts or ended.
func TestHeaderAbove(t *testing.T) {
	for words, want := range map[string]string{head: "", "| ---": head, "| Beta": head, "Apex": head, "The end": "",
		"Pläne": ""} {
		if got := HeaderAbove(table, place(words)); got != want {
			t.Errorf("at %q: %q", words, got)
		}
	}
	if got := HeaderAbove("", 0) + HeaderAbove(table, 1000); got != "" {
		t.Errorf("outside the text: %q", got)
	}
}

// unplaced is a store that does not say where a passage lies.
type unplaced struct{ *documents.Memory }

// Capabilities leaves the offsets out.
func (u unplaced) Capabilities() documents.Capabilities {
	c := u.Memory.Capabilities()
	c.Offsets = false
	return c
}

// TestPassagesKnowTheirTable gives the header to the passages that go on with a table, in a list and in a search, for a
// store with offsets and for one without.
func TestPassagesKnowTheirTable(t *testing.T) {
	ctx, m := context.Background(), documents.NewMemory()
	var parts []documents.Passage
	for i, text := range []string{"Pläne\n\n" + head + "\n", "| Acme | Summit |\n", "| Beta | Apex |\n",
		"The end | of it.\n"} {
		at := place(text)
		parts = append(parts, documents.Passage{ID: text, DocID: "d", Idx: i, Start: at, End: at + len([]rune(text)),
			Text: text})
	}
	m.Load(scope.Default, []documents.Document{{ID: "d", Body: table}}, parts)
	want := []string{"", head, head, ""}
	for _, st := range []documents.Store{m, unplaced{m}} {
		got, err := Reader{Store: st}.Passages(ctx, []string{"d"}, false)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%d passages, %v", len(got), err)
		}
		for i, p := range got {
			if p.TableHeader != want[i] || p.Text != parts[i].Text {
				t.Errorf("%T: %q goes on with %q, want %q", st, p.Text, p.TableHeader, want[i])
			}
		}
	}
}

// TestHeaderOfTheNearerTable gives the rows of a table that follows another one at once the header of their own.
func TestHeaderOfTheNearerTable(t *testing.T) {
	body := "| Customer | Seats |\n|---|---|\n| Northwind | 320 |\n" +
		"| Employee | Salary |\n|---|---|\n| Ann | 90000 |\n| Bob | 80000 |\n"
	for words, want := range map[string]string{"| Northwind": "| Customer | Seats |", "| Employee": "",
		"| Ann": "| Employee | Salary |", "| Bob": "| Employee | Salary |"} {
		before, _, _ := strings.Cut(body, words)
		if got := HeaderAbove(body, len([]rune(before))); got != want {
			t.Errorf("at %q: %q", words, got)
		}
	}
}
