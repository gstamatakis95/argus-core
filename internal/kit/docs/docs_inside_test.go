// Tests of the wall around documents with a list of readers.

package docs

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/porttest"
)

// TestReadersWall checks that a document with readers is left out of the list, the count and the passages alike.
func TestReadersWall(t *testing.T) {
	ctx, m := context.Background(), documents.NewMemory()
	m.Load(scope.Default, []documents.Document{{ID: "open"}, {ID: "closed", Readers: []string{"ana"}}},
		[]documents.Passage{{ID: "p1", DocID: "open", Text: "for all"}, {ID: "p2", DocID: "closed", Text: "for ana"}})
	r := Reader{Store: m}
	listed, err := r.List(ctx, documents.Query{})
	if err != nil {
		t.Fatal(err)
	}
	n, err := r.Count(ctx, documents.Query{Limit: 1})
	if err != nil || n != 1 || len(listed) != 1 {
		t.Errorf("counted %d and listed %d documents, want 1 (%v)", n, len(listed), err)
	}
	for _, ids := range [][]string{nil, {"open", "closed"}, {"closed"}} {
		ps, err := r.Passages(ctx, ids, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.DocID != "open" {
				t.Errorf("passages of %v show %q", ids, p.Text)
			}
		}
		if want := map[bool]int{true: 0, false: 1}[len(ids) == 1]; len(ps) != want {
			t.Errorf("%d passages of %v, want %d", len(ps), ids, want)
		}
	}
}

// lists counts how often documents are listed.
type lists struct {
	*documents.Memory
	n int
}

// List counts.
func (l *lists) List(ctx context.Context, s documents.Scope, q documents.Query) ([]documents.Document, error) {
	l.n++
	return l.Memory.List(ctx, s, q)
}

// TestCountLetsTheStoreCount counts without listing again while no document has readers, and notices the first
// one that has.
func TestCountLetsTheStoreCount(t *testing.T) {
	ctx, m := context.Background(), &lists{Memory: documents.NewMemory()}
	r := Reader{Store: m}
	check := func(ctx context.Context, want, listed int) {
		t.Helper()
		before := m.n
		n, err := r.Count(ctx, documents.Query{})
		if err != nil || n != want || m.n-before != listed {
			t.Errorf("counted %d with %d lists, want %d with %d (%v)", n, m.n-before, want, listed, err)
		}
	}
	m.Put(scope.Default, documents.Input{SourceRef: "a", Body: "a"})
	check(ctx, 1, 1)
	check(ctx, 1, 0)
	m.Put(scope.Default, documents.Input{SourceRef: "b", Body: "b"})
	check(ctx, 2, 1)
	check(ctx, 2, 0)
	m.Put(scope.Default, documents.Input{SourceRef: "c", Body: "c", Readers: []string{"ana"}})
	check(ctx, 2, 2)
	check(ctx, 2, 1)
	check(scope.With(ctx, scope.Scope{Tenant: "other", Namespace: "one"}), 0, 1)
}

// Tests of the header rows given to the later parts of a long table.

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

// The in-process index against the contract of the index port.

// TestLocalIndexKeepsTheContract runs the port's tests on core's index.
func TestLocalIndexKeepsTheContract(t *testing.T) {
	porttest.Search(t, NewLocalIndex())
}

// TestSpan checks the ends of intervals, above all that one which ends where it begins is not an open one.
func TestSpan(t *testing.T) {
	at, soon := "2024-01-01T10:00:00.000100+00:00", "2024-01-01T10:00:00.000900+00:00"
	for name, c := range map[string]struct {
		from, to any
		end      string
		value    any
	}{
		"open":            {at, nil, "", nil},
		"a day":           {"2024-01-01", "2024-01-02", "lt", "2024-01-02"},
		"no start":        {nil, "2024-01-02", "lt", "2024-01-02"},
		"empty":           {at, at, "lte", at},
		"one millisecond": {at, soon, "lte", at},
		"inverted":        {"2024-01-02", "2024-01-01", "lte", "2024-01-02"},
		"later by its zone": {"2024-01-01T10:00:00+02:00", "2024-01-01T09:00:00+00:00", "lt",
			"2024-01-01T09:00:00+00:00"},
	} {
		got := Span(c.from, c.to)
		want := map[string]any{"gte": got["gte"]}
		if c.end != "" {
			want[c.end] = c.value
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
