// What a cloned namespace must not take over from its source as it was: how far the records were written.

package records

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// CloseCloned has every record of a clone written again. The rows say what is in the graph of today, and that of a
// clone may be an earlier one. The next job compares the rows with the documents of the clone, and writing what is
// there already changes nothing.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	if _, err := to.Update(ctx, rows, expr.Ne("applied", ""), "", store.Row{"applied": ""}); err != nil {
		return err
	}
	return to.KVSet(ctx, versionKey, "")
}
