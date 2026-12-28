// Rows of the live tables.

package store

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// liveRows reads rows from the live table.
func (s *Store) liveRows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	var out []Row
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		var err error
		out, err = tx.Select(ctx, t.Spec(), q)
		return err
	})
	return out, err
}
