// Who is on the team of a cloned namespace.

package review

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// TeamOfToday gives a clone the team its source has today, whatever moment it is a clone of. A clone of last month must
// not give back the role or the access token of someone who has lost it since.
func TeamOfToday(ctx context.Context, from, to *store.Store) error {
	team, err := from.RawRows(ctx, Members, store.Query{})
	if err != nil {
		return err
	}
	return to.InTx(ctx, func(ctx context.Context) error {
		if _, err := to.Delete(ctx, Members, nil); err != nil {
			return err
		}
		return to.InsertMany(ctx, Members, team)
	})
}
