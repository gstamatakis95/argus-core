// Writes of workspaces, members, handles, teams and roles.

package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Enter binds the rest of the transaction to another tenant.
func (t *tx) Enter(ctx context.Context, tenant string) error {
	_, err := t.tx.Exec(ctx, `SELECT set_config('argus.tenant', $1, true)`, tenant)
	return err
}

// Act binds the rest of the transaction to another person.
func (t *tx) Act(ctx context.Context, user string) error {
	_, err := t.tx.Exec(ctx, `SELECT set_config('argus.user', $1, true)`, user)
	return err
}

// CreateWorkspace stores a new workspace.
func (t *tx) CreateWorkspace(ctx context.Context, tenant, name, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO workspaces (tenant, name, created_by) VALUES ($1, $2, $3)`, tenant, name, by)
	return err
}

// RenameWorkspace changes a workspace's name.
func (t *tx) RenameWorkspace(ctx context.Context, tenant, name string) error {
	return t.changed(ctx, `UPDATE workspaces SET name = $2 WHERE tenant = $1`, tenant, name)
}

// CountMembers counts those with a role, or all when role is empty.
func (t *tx) CountMembers(ctx context.Context, tenant, role string) (int, error) {
	var n int
	err := t.tx.QueryRow(ctx, `SELECT count(*) FROM members WHERE tenant = $1 AND ($2 = '' OR role = $2)`, tenant,
		role).Scan(&n)
	return n, err
}

// AddMember puts a person in a workspace.
func (t *tx) AddMember(ctx context.Context, tenant, user, role, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO members (tenant, user_id, role, invited_by) VALUES ($1, $2, $3, $4)`,
		tenant, user, role, by)
	return err
}

// SetMemberRole changes a member's role.
func (t *tx) SetMemberRole(ctx context.Context, tenant, user, role string) error {
	return t.changed(ctx, `UPDATE members SET role = $3 WHERE tenant = $1 AND user_id = $2`, tenant, user, role)
}

// RemoveMember takes a person out of a workspace and, by the foreign key, out of its teams.
func (t *tx) RemoveMember(ctx context.Context, tenant, user string) error {
	return t.changed(ctx, `DELETE FROM members WHERE tenant = $1 AND user_id = $2`, tenant, user)
}

// SetWorkspaceState changes a workspace's state.
func (t *tx) SetWorkspaceState(ctx context.Context, tenant, state string) error {
	return t.changed(ctx, `UPDATE workspaces SET state = $2 WHERE tenant = $1`, tenant, state)
}

// DeleteWorkspace deletes a workspace and, by the foreign keys, everything kept of it.
func (t *tx) DeleteWorkspace(ctx context.Context, tenant string) error {
	if _, err := t.deleteGrants(ctx, tenant, `true`); err != nil {
		return err
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM tokens WHERE tenant = $1`, tenant); err != nil {
		return err
	}
	return t.changed(ctx, `DELETE FROM workspaces WHERE tenant = $1`, tenant)
}

// Handle is the name somebody goes by in a workspace, or "".
func (t *tx) Handle(ctx context.Context, tenant, user string) (string, error) {
	return t.text(ctx, `SELECT handle FROM handles WHERE tenant = $1 AND user_id = $2`, tenant, user)
}

// HandleOwner is the id of whoever goes or went by a name, or "".
func (t *tx) HandleOwner(ctx context.Context, tenant, handle string) (string, error) {
	return t.text(ctx, `SELECT user_id FROM handles WHERE tenant = $1 AND key = $2`, tenant, textutil.NameKey(handle))
}

// TakeHandle gives a free name to somebody who has none.
func (t *tx) TakeHandle(ctx context.Context, tenant, user, handle string) (bool, error) {
	_, err := t.tx.Exec(ctx, `INSERT INTO handles (tenant, key, user_id, handle) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, tenant, textutil.NameKey(handle), user, handle)
	if err != nil {
		return false, err
	}
	who, err := t.HandleOwner(ctx, tenant, handle)
	return who == user, err
}

// text reads one text, "" when there is none.
func (t *tx) text(ctx context.Context, sql string, args ...any) (string, error) {
	var out string
	err := t.tx.QueryRow(ctx, sql, args...).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return out, err
}

// CreateTeam stores a new team without members.
func (t *tx) CreateTeam(ctx context.Context, tenant string, m store.Team) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO teams (tenant, id, name, description, follows)
		VALUES ($1, $2, $3, $4, $5)`, tenant, m.ID,
		m.Name, m.Description, m.Group)
	return err
}

// UpdateTeam changes a team's name, description and group.
func (t *tx) UpdateTeam(ctx context.Context, tenant string, m store.Team) error {
	return t.changed(ctx, `UPDATE teams SET name = $3, description = $4, follows = $5 WHERE tenant = $1 AND id = $2`,
		tenant, m.ID, m.Name, m.Description, m.Group)
}

// DeleteTeam deletes a team and, by the foreign key, who was in it.
func (t *tx) DeleteTeam(ctx context.Context, tenant, id string) error {
	return t.changed(ctx, `DELETE FROM teams WHERE tenant = $1 AND id = $2`, tenant, id)
}

// AddToTeam adds members to a team.
func (t *tx) AddToTeam(ctx context.Context, tenant, id string, users []string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO team_members (tenant, team_id, user_id) SELECT $1, $2, u
		FROM unnest($3::text[]) u
		ON CONFLICT DO NOTHING`, tenant, id, users)
	return err
}

// RemoveFromTeam takes members out of a team.
func (t *tx) RemoveFromTeam(ctx context.Context, tenant, id string, users []string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM team_members WHERE tenant = $1 AND team_id = $2 AND user_id = ANY($3)`,
		tenant, id, users)
	return err
}

// CreateRole stores a new custom role.
func (t *tx) CreateRole(ctx context.Context, tenant string, r store.Role) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO roles (tenant, id, name, description, actions) VALUES ($1, $2, $3, $4, $5)`,
		tenant, r.ID, r.Name, r.Description, r.Actions)
	return err
}

// UpdateRole changes a custom role.
func (t *tx) UpdateRole(ctx context.Context, tenant string, r store.Role) error {
	return t.changed(ctx, `UPDATE roles SET name = $3, description = $4, actions = $5 WHERE tenant = $1 AND id = $2`,
		tenant, r.ID, r.Name, r.Description, r.Actions)
}

// DeleteRole deletes a custom role.
func (t *tx) DeleteRole(ctx context.Context, tenant, id string) error {
	return t.changed(ctx, `DELETE FROM roles WHERE tenant = $1 AND id = $2`, tenant, id)
}
