// What a cloned namespace must not take over from its source as it was: the work of a language model that was under
// way.

package clusters

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// CloseCloned stops the labellings that ran in the source, so that a clone spends nothing until somebody asks for it,
// and forgets which model was reading.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	if _, err := to.Delete(ctx, readings, expr.NotNull("id")); err != nil {
		return err
	}
	_, err := to.Update(ctx, labellings, expr.Eq("state", running), "",
		store.Row{"state": stopped, "note": "It was running when the namespace was cloned"})
	return err
}
