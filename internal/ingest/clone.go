// What cloning a namespace asks of the document store: which documents it knew at a moment, and that uploads which were
// still being read are not taken over as they were.

package ingest

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// CloseClonedRuns ends the uploads that were under way at the moment of the clone: the file is read in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, Runs, expr.In("status", "queued", "running"), "", store.Row{"status": "failed",
		"error":       "This namespace was cloned while the file was being read. Drop the file again to add it here.",
		"finished_at": store.Now()})
	return err
}

// DocumentsAt returns the ids of the documents a scope knew at a moment.
func (g *Ingest) DocumentsAt(ctx context.Context, sc scope.Scope, asOf string) (map[string]bool, error) {
	st, err := g.st.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	vs, err := st.Snapshot(ctx, Documents.Name, "", asOf, false)
	have := make(map[string]bool, len(vs))
	for _, v := range vs {
		have[store.Str(v, "id")] = true
	}
	return have, err
}
