// Copying statements into another namespace, as they were recorded up to a moment, and erasing those of one.

package reasoner

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Clone replaces the statements of a scope by those another scope had recorded by asOf. One retracted later is live in
// the clone.
func (s *Store) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	var rows []db.Row
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, statements, db.Query{Where: expr.Le("recorded_at", asOf),
			Order: []expr.Order{expr.Asc("seq")}})
		return err
	})
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if at, ok := r["retracted_at"].(time.Time); ok && at.After(asOf) {
			r["retracted_at"], r["retracted_by"] = nil, nil
		}
	}
	return len(rows), s.Change(ctx, to, func(ctx context.Context) error {
		return s.DB.InTx(ctx, to, func(ctx context.Context, tx db.Tx) error {
			if _, err := tx.Delete(ctx, statements, nil); err != nil {
				return err
			}
			_, err := tx.Insert(ctx, statements, statements.Names(), rows)
			return err
		})
	})
}

// Erase deletes every statement of a scope, retracted ones included.
func (s *Store) Erase(ctx context.Context, sc scope.Scope) error {
	return s.Change(ctx, sc, func(ctx context.Context) error {
		return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Delete(ctx, statements, nil)
			return err
		})
	})
}

// First is when the first statement of a scope was recorded, zero when there is none.
func (s *Store) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	return db.Earliest(ctx, s.DB, sc, statements, "recorded_at")
}
