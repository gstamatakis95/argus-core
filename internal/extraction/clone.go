// What a cloned namespace must not take over from its source as it was: runs that were still under way.

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// CloseClonedRuns cancels the runs that were under way at the moment of the clone: they go on in the source only.
func CloseClonedRuns(ctx context.Context, _, to *store.Store) error {
	_, err := to.Update(ctx, Runs, expr.In("status", "queued", "running"), "", store.Row{"status": "cancelled",
		"error": "this namespace was cloned while the run was under way", "finished_at": store.Now()})
	return err
}
