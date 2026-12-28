// What a cloned namespace must not take over from its source as it was: runs that were still under way,
// and the reading of documents.

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// clonedNote is on what was under way at the moment of a clone.
const clonedNote = "this namespace was cloned while the run was under way"

// CloseClonedRuns cancels the runs that were under way at the moment of the clone, and the
// reading of documents that had not been done: they go on in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, Runs, expr.In("status", "queued", "running"), "", store.Row{"status": "cancelled",
		"error": clonedNote, "finished_at": store.Now()})
	if err != nil {
		return err
	}
	_, err = to.Update(ctx, docReads, expr.In("state", stateWaiting, stateReading), "", store.Row{
		"state": stateFailed, "stage": nil, "error": clonedNote})
	return err
}
