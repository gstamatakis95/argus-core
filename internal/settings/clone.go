// Copying a namespace's settings, with their history, into another namespace.

package settings

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// saved is one row of namespace_settings, whatever its scope.
type saved struct {
	Body      string
	Kind, Who *string
	At        time.Time
}

// Clone replaces the settings of a scope by the versions another scope had saved by asOf.
func (s *Store) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	var rows []saved
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx pgx.Tx) error {
		got, err := tx.Query(ctx, `SELECT body::text, author_kind, author, created_at FROM namespace_settings
			WHERE tenant = $1 AND namespace = $2 AND created_at <= $3 ORDER BY seq`, from.Tenant, from.Namespace, asOf)
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(got, pgx.RowToStructByPos[saved])
		return err
	})
	if err != nil {
		return 0, err
	}
	return len(rows), s.DB.InTx(ctx, to, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM namespace_settings WHERE tenant = $1 AND namespace = $2", to.Tenant,
			to.Namespace); err != nil {
			return err
		}
		for _, r := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO namespace_settings (tenant, namespace, body, author_kind, author,
				created_at) VALUES ($1, $2, $3::jsonb, $4, $5, $6)`, to.Tenant, to.Namespace, r.Body, r.Kind, r.Who,
				r.At); err != nil {
				return err
			}
		}
		return nil
	})
}

// First is when the settings of a scope were first saved, zero when never.
func (s *Store) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	var at *time.Time
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT min(created_at) FROM namespace_settings WHERE tenant = $1 AND namespace = $2",
			sc.Tenant, sc.Namespace).Scan(&at)
	})
	if at == nil {
		return time.Time{}, err
	}
	return *at, err
}
