// Copying statements into another namespace, as they were recorded up to a moment.

package reasoner

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// recorded is one row of statements, whatever its scope.
type recorded struct {
	ID, Body             string
	ValidFrom, ValidTo   *time.Time
	RecordedAt           time.Time
	RetractedAt          *time.Time
	Kind, Who, Retracted *string
}

// Clone replaces the statements of a scope by those another scope had recorded by asOf. One retracted later is live in
// the clone.
func (s *Store) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	var rows []recorded
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx pgx.Tx) error {
		got, err := tx.Query(ctx, `SELECT id, body::text, valid_from, valid_to, recorded_at,
			CASE WHEN retracted_at <= $3 THEN retracted_at END, author_kind, author,
			CASE WHEN retracted_at <= $3 THEN retracted_by END
			FROM statements WHERE tenant = $1 AND namespace = $2 AND recorded_at <= $3 ORDER BY seq`,
			from.Tenant, from.Namespace, asOf)
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(got, pgx.RowToStructByPos[recorded])
		return err
	})
	if err != nil {
		return 0, err
	}
	return len(rows), s.Change(ctx, to, func(ctx context.Context) error { return s.replace(ctx, to, rows) })
}

// replace puts rows in the place of every statement of a scope.
func (s *Store) replace(ctx context.Context, to scope.Scope, rows []recorded) error {
	return s.DB.InTx(ctx, to, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM statements WHERE tenant = $1 AND namespace = $2", to.Tenant,
			to.Namespace); err != nil {
			return err
		}
		for _, r := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO statements (tenant, namespace, id, body, valid_from, valid_to,
				recorded_at, retracted_at, author_kind, author, retracted_by)
				VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, $9, $10, $11)`, to.Tenant, to.Namespace, r.ID, r.Body,
				r.ValidFrom, r.ValidTo, r.RecordedAt, r.RetractedAt, r.Kind, r.Who, r.Retracted); err != nil {
				return err
			}
		}
		return nil
	})
}

// First is when the first statement of a scope was recorded, zero when there is none.
func (s *Store) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	var at *time.Time
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT min(recorded_at) FROM statements WHERE tenant = $1 AND namespace = $2",
			sc.Tenant, sc.Namespace).Scan(&at)
	})
	if at == nil {
		return time.Time{}, err
	}
	return *at, err
}
