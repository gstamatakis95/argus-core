// Writes that keep grants and the outbox of their changes in step, and the invite queries.

package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// PutGrant creates or replaces the grant of a subject on a scope and queues the change.
func (t *tx) PutGrant(ctx context.Context, tenant string, g store.Grant) (store.Grant, error) {
	if g.ID == "" {
		g.ID = store.NewID()
	}
	err := t.tx.QueryRow(ctx, `INSERT INTO grants (tenant, id, subject_kind, subject_id, role, namespace, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant, subject_kind, subject_id, namespace) DO UPDATE
		SET role = EXCLUDED.role, created_by = EXCLUDED.created_by, created_at = now()
		RETURNING id, created_at`, tenant, g.ID, g.SubjectKind, g.SubjectID, g.Role, g.Namespace,
		g.CreatedBy).Scan(&g.ID, &g.CreatedAt)
	if err != nil {
		return g, err
	}
	return g, t.enqueue(ctx, tenant, "put", g.Grant)
}

// deleteGrants deletes the grants a where clause picks (with tenant as $1) and queues their removal.
func (t *tx) deleteGrants(ctx context.Context, tenant, where string, args ...any) (int, error) {
	rows, err := t.tx.Query(ctx, `DELETE FROM grants WHERE tenant = $1 AND `+where+` RETURNING id`,
		append([]any{tenant}, args...)...)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := t.enqueue(ctx, tenant, "delete", access.Grant{ID: id}); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// DeleteNamespaceGrant deletes one grant on a namespace.
func (t *tx) DeleteNamespaceGrant(ctx context.Context, tenant, id string) error {
	n, err := t.deleteGrants(ctx, tenant, `id = $2 AND namespace <> ''`, id)
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// DeleteGrantsOf deletes every grant of a person or a team.
func (t *tx) DeleteGrantsOf(ctx context.Context, tenant, kind, subject string) error {
	_, err := t.deleteGrants(ctx, tenant, `subject_kind = $2 AND subject_id = $3`, kind, subject)
	return err
}

// enqueue records a grant's change when somebody follows them.
func (t *tx) enqueue(ctx context.Context, tenant, op string, g access.Grant) error {
	if !t.follow {
		return nil
	}
	_, err := t.tx.Exec(ctx, `INSERT INTO grant_changes (tenant, grant_id, op, record) VALUES ($1, $2, $3, $4)`,
		tenant, g.ID, op, g)
	return err
}

// inviteCols are the columns scanInvite reads, with the workspace name.
const inviteCols = `i.tenant, i.id, i.email, i.role, i.message, i.state, i.invited_by, i.decided_by, w.name,
	i.team_ids, i.grants, i.created_at, i.expires_at, i.decided_at, i.role_name, i.team_names`

// scanInvite reads one invite row. A pending invite past its expiry reads as expired.
func scanInvite(row pgx.Row) (store.Invite, error) {
	var in store.Invite
	var grants []byte
	err := row.Scan(&in.Tenant, &in.ID, &in.Email, &in.Role, &in.Message, &in.State, &in.InvitedBy, &in.DecidedBy,
		&in.WorkspaceName, &in.Teams, &grants, &in.CreatedAt, &in.ExpiresAt, &in.DecidedAt, &in.RoleName,
		&in.TeamNames)
	if err != nil {
		return in, err
	}
	if in.State == "pending" && time.Now().After(in.ExpiresAt) {
		in.State = "expired"
	}
	return in, json.Unmarshal(grants, &in.Grants)
}

// invites runs an invite query.
func (t *tx) invites(ctx context.Context, where string, args ...any) ([]store.Invite, error) {
	rows, err := t.tx.Query(ctx, `SELECT `+inviteCols+` FROM invites i JOIN workspaces w USING (tenant) WHERE `+where+
		` ORDER BY i.created_at DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Invite, error) { return scanInvite(row) })
}

// SentInvites lists a workspace's invites.
func (t *tx) SentInvites(ctx context.Context, tenant string) ([]store.Invite, error) {
	return t.invites(ctx, `i.tenant = $1`, tenant)
}

// InboxInvites lists the invites addressed to an address, over every workspace.
func (t *tx) InboxInvites(ctx context.Context, email string) ([]store.Invite, error) {
	return t.invites(ctx, `i.email = $1`, email)
}

// InviteByID reads one invite, locking it.
func (t *tx) InviteByID(ctx context.Context, tenant, id string) (store.Invite, error) {
	in, err := scanInvite(t.tx.QueryRow(ctx, `SELECT `+inviteCols+` FROM invites i JOIN workspaces w USING (tenant)
		WHERE i.tenant = $1 AND i.id = $2 FOR UPDATE OF i`, tenant, id))
	return in, one(err)
}

// ExpirePending marks a workspace's pending invites to an address that have run out as expired.
func (t *tx) ExpirePending(ctx context.Context, tenant, email string) error {
	_, err := t.tx.Exec(ctx, `UPDATE invites SET state = 'expired', decided_at = expires_at
		WHERE tenant = $1 AND email = $2 AND state = 'pending' AND expires_at < now()`, tenant, email)
	return err
}

// InsertInvite stores a new pending invite.
func (t *tx) InsertInvite(ctx context.Context, in store.Invite) error {
	if in.Grants == nil {
		in.Grants = []store.NamespaceGrant{}
	}
	grants, err := json.Marshal(in.Grants)
	if err != nil {
		return err
	}
	if in.Teams == nil {
		in.Teams, in.TeamNames = []string{}, []string{}
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO invites (tenant, id, email, role, team_ids, grants, message, invited_by,
		created_at, expires_at, role_name, team_names) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		in.Tenant, in.ID, in.Email, in.Role, in.Teams, grants, in.Message, in.InvitedBy, in.CreatedAt, in.ExpiresAt,
		in.RoleName, in.TeamNames)
	return err
}

// DecideInvite moves an invite out of pending.
func (t *tx) DecideInvite(ctx context.Context, tenant, id, state, by string) error {
	return t.changed(ctx, `UPDATE invites SET state = $3, decided_at = now(), decided_by = $4
		WHERE tenant = $1 AND id = $2`, tenant, id, state, by)
}

// MemberByEmail returns the id of the workspace member with an address, or "".
func (t *tx) MemberByEmail(ctx context.Context, tenant, email string) (string, error) {
	var id string
	err := t.tx.QueryRow(ctx, `SELECT m.user_id FROM members m JOIN users u ON u.id = m.user_id
		WHERE m.tenant = $1 AND lower(u.email) = $2 AND $2 <> '' LIMIT 1`, tenant, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// LockWorkspace holds the row of the bound workspace until the transaction ends.
func (t *tx) LockWorkspace(ctx context.Context, tenant string) error {
	return t.changed(ctx, `SELECT 1 FROM workspaces WHERE tenant = $1 FOR UPDATE`, tenant)
}
