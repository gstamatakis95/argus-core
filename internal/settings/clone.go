// Copying a namespace's settings, with their history, into another namespace, and erasing those of one.

package settings

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Clone replaces the settings of a scope by the versions another scope had saved by asOf.
func (s *Store) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	cols := []string{"body", "author_kind", "author", "created_at"}
	var rows []db.Row
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, saved, db.Query{Where: expr.Le("created_at", asOf),
			Order: []expr.Order{expr.Asc("seq")}, Cols: cols})
		return err
	})
	if err != nil {
		return 0, err
	}
	return len(rows), s.DB.InTx(ctx, to, func(ctx context.Context, tx db.Tx) error {
		if err := alone(ctx, tx, to); err != nil {
			return err
		}
		if _, err := tx.Delete(ctx, saved, nil); err != nil {
			return err
		}
		_, err := tx.Insert(ctx, saved, cols, rows)
		return err
	})
}

// Erase deletes the settings of a scope with their history.
func (s *Store) Erase(ctx context.Context, sc scope.Scope) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := alone(ctx, tx, sc); err != nil {
			return err
		}
		_, err := tx.Delete(ctx, saved, nil)
		return err
	})
}

// First is when the settings of a scope were first saved, zero when never.
func (s *Store) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	return db.Earliest(ctx, s.DB, sc, saved, "created_at")
}
