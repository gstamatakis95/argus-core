// The domain as a document store, against the contract of the port.

package ingest

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents/documentstest"
)

// TestLibrary runs the contract, and checks that every write tells whoever follows the feed.
func TestLibrary(t *testing.T) {
	documentstest.Run(t, func(t *testing.T) documentstest.Harness {
		e := open(t)
		told, wrote := 0, 0
		e.g.o.Changed = func(context.Context, documents.Scope) { told++ }
		t.Cleanup(func() {
			if told != wrote {
				t.Errorf("%d writes, %d notices", wrote, told)
			}
		})
		in := func(ctx context.Context, s documents.Scope) *Ingest {
			return must(e.g.For(ctx, s))
		}
		return documentstest.Harness{Store: e.g.Library(),
			Put: func(ctx context.Context, s documents.Scope, ref, title, date, body string) (string, error) {
				wrote++
				return in(ctx, s).Ingest(ctx, parse.RawDoc{SourceRef: ref, SourceType: "page", Title: title, Body: body,
					Meta:     map[string]any{"date": date},
					Segments: []parse.Segment{{Kind: "section", Start: 0, End: len([]rune(body))}}})
			},
			Delete: func(ctx context.Context, s documents.Scope, id string, purge bool) error {
				wrote++
				_, err := in(ctx, s).DeleteDocument(ctx, id, "George", "", purge)
				return err
			}}
	})
}
