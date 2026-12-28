// Tests of the wall around documents with a list of readers.

package docs

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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
