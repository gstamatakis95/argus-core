// The first moment a table of a scope knows of.

package db

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Earliest is the oldest value of a time column in a scope, zero when there is no row.
func Earliest(ctx context.Context, d DB, s scope.Scope, t *Table, col string) (time.Time, error) {
	var at time.Time
	err := d.InTx(ctx, s, func(ctx context.Context, tx Tx) error {
		got, err := tx.Aggregate(ctx, t, nil, nil, Agg{Fn: "min", Col: col})
		if err == nil && len(got) > 0 {
			at, _ = got[0].Aggs[0].(time.Time)
		}
		return err
	})
	return at, err
}
