// What a cloned namespace must not take over from its source as it was: uploads that were still being read.

package ingest

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// CloseClonedRuns ends the uploads that were under way at the moment of the clone: the file is read in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, runTable, expr.In("status", "queued", "running"), "", store.Row{"status": "failed",
		"error":       "This namespace was cloned while the file was being read. Drop the file again to add it here.",
		"finished_at": store.Now()})
	return err
}
