// Tests of the way from a document to its facts.

package core

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// TestLearnFromTwice queues the reading of one document twice.
func TestLearnFromTwice(t *testing.T) {
	t.Setenv("ARGUS_READ_NEW", "all")
	ctx := scope.With(context.Background(), scope.Default)
	d, err := Open(ctx, Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	g, err := d.IngestIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := g.Content(ctx, "Dana: Acme is on the Pro plan.", "transcript_text", "call-1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if ps, err := d.Extraction.Progress(ctx, []string{id}); err != nil || !ps[id].Unread() {
			t.Errorf("the document is %v %v", ps[id], err)
		}
		if err := d.learnFrom(ctx, id, ""); err != nil {
			t.Error(err)
		}
	}
}
