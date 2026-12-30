// Tests of the wall around documents with a list of readers.

package docs

import (
	"context"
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

// Tests of the header rows given to the later parts of a long table.

// The in-process index against the contract of the index port.

// TestLocalIndexKeepsTheContract runs the port's tests on core's index.
func TestLocalIndexKeepsTheContract(t *testing.T) {
	porttest.Search(t, NewLocalIndex())
}
