// The outbox of grant changes, over every tenant.

package pg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
)

// outbox is a transaction over the grant changes.
type outbox struct{ tx pgx.Tx }

// Outbox runs fn in a transaction that is bound to no tenant.
func (d *DB) Outbox(ctx context.Context, fn func(store.Outbox) error) error {
	return d.begin(ctx, store.Bind{}, func(p pgx.Tx) error { return fn(&outbox{p}) })
}

// Waiting counts the changes that wait and gives the age in seconds of the oldest.
func (d *DB) Waiting(ctx context.Context) (n int, age float64, err error) {
	err = d.begin(ctx, store.Bind{}, func(p pgx.Tx) error {
		return p.QueryRow(ctx, `SELECT count(*), COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8
			FROM grant_changes`).Scan(&n, &age)
	})
	return n, age, err
}

// Due returns the changes that are due, none while another process sends some. The lock is taken in a statement of its
// own, so that the second one sees all that its last holder did.
func (o *outbox) Due(ctx context.Context, limit int) ([]store.Change, error) {
	var mine bool
	err := o.tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('argus.grant_changes'),
		hashtext(current_schema()))`).Scan(&mine)
	if err != nil || !mine {
		return nil, err
	}
	return list(ctx, o.tx, func(c *store.Change) []any {
		return []any{&c.ID, &c.Tenant, &c.Op, &c.Grant, &c.Attempts}
	}, `SELECT id, tenant, op, record, attempts FROM grant_changes o WHERE next_at <= now()
		AND NOT EXISTS (SELECT 1 FROM grant_changes n WHERE n.tenant = o.tenant AND n.grant_id = o.grant_id
		AND n.id > o.id) ORDER BY id LIMIT $1`, limit)
}

// FollowedAs is the id the other side gave a grant, or "".
func (o *outbox) FollowedAs(ctx context.Context, tenant, grant string) (string, error) {
	var id string
	err := o.tx.QueryRow(ctx, `SELECT followed_id FROM followed_grants WHERE tenant = $1 AND grant_id = $2`, tenant,
		grant).
		Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Applied remembers that id and drops the change with the older ones of its grant.
func (o *outbox) Applied(ctx context.Context, c store.Change, followed string) error {
	sql, args := `DELETE FROM followed_grants WHERE tenant = $1 AND grant_id = $2`, []any{c.Tenant, c.Grant.ID}
	if followed != "" {
		sql, args = `INSERT INTO followed_grants (tenant, grant_id, followed_id) VALUES ($1, $2, $3)
			ON CONFLICT (tenant, grant_id) DO UPDATE SET followed_id = EXCLUDED.followed_id`, append(args, followed)
	}
	if _, err := o.tx.Exec(ctx, sql, args...); err != nil {
		return err
	}
	_, err := o.tx.Exec(ctx, `DELETE FROM grant_changes WHERE tenant = $1 AND grant_id = $2 AND id <= $3`, c.Tenant,
		c.Grant.ID, c.ID)
	return err
}

// Failed notes a failure and makes the change due again after wait.
func (o *outbox) Failed(ctx context.Context, c store.Change, wait time.Duration, cause string) error {
	_, err := o.tx.Exec(ctx, `UPDATE grant_changes SET attempts = attempts + 1,
		next_at = now() + make_interval(secs => $2), last_error = $3 WHERE id = $1`, c.ID, wait.Seconds(), cause)
	return err
}
