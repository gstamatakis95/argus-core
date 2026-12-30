// What a cloned namespace must not take over from its source as it was: how far the work on the taxonomies is.

package taxonomies

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// CloseCloned lets go of the jobs that held a taxonomy in the source, and has the documents of the clone filed. The
// trees and what people decided are those of its moment, the filings those of today.
func CloseCloned(ctx context.Context, _, to *store.Store) error {
	if _, err := to.Update(ctx, progress, expr.NotNull("id"), "", store.Row{"held_until": nil, "version": ""}); err !=
		nil {
		return err
	}
	if _, err := to.Update(ctx, progress, expr.Eq("state", ready), "", store.Row{"state": filing}); err != nil {
		return err
	}
	return to.KVSet(ctx, versionKey, "")
}
