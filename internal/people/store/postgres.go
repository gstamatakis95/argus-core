// Pg keeps the access domain in Postgres: one schema on the pool and the migrator of
// kit/db/pg, and transactions that bind the caller to the session settings the row-level security policies read.

package store

import (
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

//go:embed migrations/*.sql
var migrations embed.FS

// PgDB is the access schema.
type PgDB struct {
	*pg.DB
	follow bool
}

// init answers the postgres:// schemes.
func init() {
	open := func(ctx context.Context, url string) (Store, error) {
		d, err := PgOpen(ctx, url, Schema)
		if err != nil {
			return nil, err
		}
		if skips, err := d.SkipsRowSecurity(ctx); err == nil && skips {
			slog.InfoContext(ctx, "the database role skips row-level security, "+
				"a plain role adds a second wall between workspaces")
		}
		return d, nil
	}
	Register("postgres", open)
	Register("postgresql", open)
}

// PgOpen connects with search_path set to schema, creating the schema when it is missing.
func PgOpen(ctx context.Context, url, schema string) (*PgDB, error) {
	d, err := pg.Open(ctx, url, schema)
	if err != nil {
		return nil, err
	}
	return &PgDB{DB: d}, nil
}

// Follow keeps every later change of a grant in the outbox.
func (d *PgDB) Follow() { d.follow = true }

// Migrations are the files that make the tables.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Migrate applies the pending migrations.
func (d *PgDB) Migrate(ctx context.Context) error {
	return d.DB.Migrate(ctx, Migrations())
}

// pgTx is a transaction bound to a tenant and a person.
type pgTx struct {
	tx     pgx.Tx
	follow bool
}

// Tx runs fn in a transaction bound to b. Settings are local to the transaction, so a pooled connection never
// carries one caller's scope into the next.
func (d *PgDB) Tx(ctx context.Context, b Bind, fn func(Tx) error) error {
	return d.begin(ctx, b, func(p pgx.Tx) error { return fn(&pgTx{p, d.follow}) })
}

// begin runs fn in a bound transaction and gives the errors of Postgres the store's names.
func (d *PgDB) begin(ctx context.Context, b Bind, fn func(pgx.Tx) error) error {
	p, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = p.Rollback(ctx) }()
	_, err = p.Exec(ctx, `SELECT set_config('argus.tenant', $1, true), set_config('argus.user', $2, true),
		set_config('argus.email', $3, true), set_config('argus.token', $4, true)`, b.Tenant, b.User, b.Email, b.Token)
	if err != nil {
		return err
	}
	if err := fn(p); err != nil {
		return named(err)
	}
	return named(p.Commit(ctx))
}

// named adds the store's error to one of Postgres that the caller can put right.
func named(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Code {
	case "23505":
		return fmt.Errorf("%w: %w", ErrExists, err)
	case "23514", "23503", "42501":
		return fmt.Errorf("%w: %w", ErrNotAllowed, err)
	}
	return err
}

// SkipsRowSecurity tells whether the role is a superuser or has BYPASSRLS, which leaves the wall between tenants to
// the queries alone.
func (d *PgDB) SkipsRowSecurity(ctx context.Context) (bool, error) {
	var skips bool
	err := d.Pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).
		Scan(&skips)
	return skips, err
}

// changed runs a write that must find a row.
func (t *pgTx) changed(ctx context.Context, sql string, args ...any) error {
	tag, err := t.tx.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

var _ Store = (*PgDB)(nil)

// The outbox of grant changes, over every tenant.

// pgOutbox is a transaction over the grant changes.
type pgOutbox struct{ tx pgx.Tx }

// Outbox runs fn in a transaction that is bound to no tenant.
func (d *PgDB) Outbox(ctx context.Context, fn func(Outbox) error) error {
	return d.begin(ctx, Bind{}, func(p pgx.Tx) error { return fn(&pgOutbox{p}) })
}

// Waiting counts the changes that wait and gives the age in seconds of the oldest.
func (d *PgDB) Waiting(ctx context.Context) (n int, age float64, err error) {
	err = d.begin(ctx, Bind{}, func(p pgx.Tx) error {
		return p.QueryRow(ctx, `SELECT count(*), COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8
			FROM grant_changes`).Scan(&n, &age)
	})
	return n, age, err
}

// Due returns the changes that are due, none while another process sends some. The lock is taken in a statement of its
// own, so that the second one sees all that its last holder did.
func (o *pgOutbox) Due(ctx context.Context, limit int) ([]Change, error) {
	var mine bool
	err := o.tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('argus.grant_changes'),
		hashtext(current_schema()))`).Scan(&mine)
	if err != nil || !mine {
		return nil, err
	}
	return pgList(ctx, o.tx, func(c *Change) []any {
		return []any{&c.ID, &c.Tenant, &c.Op, &c.Grant, &c.Attempts}
	}, `SELECT id, tenant, op, record, attempts FROM grant_changes o WHERE next_at <= now()
		AND NOT EXISTS (SELECT 1 FROM grant_changes n WHERE n.tenant = o.tenant AND n.grant_id = o.grant_id
		AND n.id > o.id) ORDER BY id LIMIT $1`, limit)
}

// FollowedAs is the id the other side gave a grant, or "".
func (o *pgOutbox) FollowedAs(ctx context.Context, tenant, grant string) (string, error) {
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
func (o *pgOutbox) Applied(ctx context.Context, c Change, followed string) error {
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
func (o *pgOutbox) Failed(ctx context.Context, c Change, wait time.Duration, cause string) error {
	_, err := o.tx.Exec(ctx, `UPDATE grant_changes SET attempts = attempts + 1,
		next_at = now() + make_interval(secs => $2), last_error = $3 WHERE id = $1`, c.ID, wait.Seconds(), cause)
	return err
}

// Usernames and passwords.

// passwordFields are a password's fields in the order of the columns read below.
func passwordFields(p *Password) []any {
	return []any{&p.User, &p.Username, &p.Hash, &p.Standard, &p.ChangedAt}
}

// PasswordOf finds a password by its username.
func (t *pgTx) PasswordOf(ctx context.Context, username string) (Password, error) {
	var p Password
	err := t.tx.QueryRow(ctx, `SELECT user_id, username, hash, standard, changed_at FROM passwords
		WHERE username = $1`, username).Scan(passwordFields(&p)...)
	return p, one(err)
}

// Passwords are those of some people, by username.
func (t *pgTx) Passwords(ctx context.Context, users []string) ([]Password, error) {
	return pgList(ctx, t.tx, passwordFields, `SELECT user_id, username, hash, standard, changed_at FROM passwords
		WHERE user_id = ANY($1) ORDER BY username`, users)
}

// PutPassword stores the username and password of a person, in place of those they had.
func (t *pgTx) PutPassword(ctx context.Context, p Password) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO passwords (user_id, username, hash, standard) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id) DO UPDATE SET username = EXCLUDED.username, hash = EXCLUDED.hash,
		standard = EXCLUDED.standard, changed_at = now()`, p.User, p.Username, p.Hash, p.Standard)
	return err
}

// DeletePassword takes the username and password of a person away.
func (t *pgTx) DeletePassword(ctx context.Context, user string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM passwords WHERE user_id = $1`, user)
	return err
}

// Rows of the access schema and the queries that read and write them inside a bound transaction.

// one maps no rows to ErrNotFound.
func one(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// pgList reads every row of a query into a T, whose fields are given in the order of the columns.
func pgList[T any](ctx context.Context, tx pgx.Tx, fields func(*T) []any, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) {
		var out T
		err := row.Scan(fields(&out)...)
		return out, err
	})
}

// userCols are the columns userFields reads, of the table u.
const userCols = `u.id, u.email, u.name, u.picture, u.kind, u.verified, u.last_seen_at`

// userFields are a person's fields in the order of userCols.
func userFields(u *User) []any {
	return []any{&u.ID, &u.Email, &u.Name, &u.Picture, &u.Kind, &u.Verified, &u.LastSeen}
}

// UpsertUser stores somebody as seen now.
func (t *pgTx) UpsertUser(ctx context.Context, u User) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO users (id, email, name, picture, kind, verified)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name, picture = EXCLUDED.picture,
		verified = EXCLUDED.verified, last_seen_at = now()`, u.ID, u.Email, u.Name, u.Picture,
		cmp.Or(u.Kind, Person), u.Verified)
	return err
}

// Users reads people by id.
func (t *pgTx) Users(ctx context.Context, ids []string) (map[string]User, error) {
	users, err := pgList(ctx, t.tx, userFields, `SELECT `+userCols+` FROM users u WHERE u.id = ANY($1)`, ids)
	out := make(map[string]User, len(users))
	for _, u := range users {
		out[u.ID] = u
	}
	return out, err
}

// PeopleByEmail are the persons with an address.
func (t *pgTx) PeopleByEmail(ctx context.Context, email string) ([]User, error) {
	return pgList(ctx, t.tx, userFields, `SELECT `+userCols+` FROM users u
		WHERE lower(u.email) = $1 AND $1 <> '' AND u.kind = 'person' ORDER BY u.id`, email)
}

// MyWorkspaces lists the workspaces the bound person belongs to.
func (t *pgTx) MyWorkspaces(ctx context.Context, user string) ([]Workspace, error) {
	return pgList(ctx, t.tx, func(w *Workspace) []any {
		return []any{&w.Tenant, &w.Name, &w.MyRole, &w.State, &w.CreatedAt, &w.Members}
	}, `SELECT w.tenant, w.name, m.role, w.state, w.created_at,
		(SELECT count(*) FROM members x WHERE x.tenant = w.tenant)
		FROM members m JOIN workspaces w USING (tenant) WHERE m.user_id = $1 ORDER BY lower(w.name)`, user)
}

// WorkspaceByID reads the bound workspace.
func (t *pgTx) WorkspaceByID(ctx context.Context, tenant string) (Workspace, error) {
	var w Workspace
	err := t.tx.QueryRow(ctx,
		`SELECT tenant, name, state, created_at, (SELECT count(*) FROM members m WHERE m.tenant = $1)
		FROM workspaces WHERE tenant = $1`, tenant).Scan(&w.Tenant, &w.Name, &w.State, &w.CreatedAt, &w.Members)
	return w, one(err)
}

// WorkspaceExists reports whether a tenant key is taken, whoever owns it.
func (t *pgTx) WorkspaceExists(ctx context.Context, tenant string) (bool, error) {
	var n int
	err := t.tx.QueryRow(ctx, `SELECT count(*) FROM workspaces WHERE tenant = $1`, tenant).Scan(&n)
	return n > 0, err
}

// MembershipOf reads one person's role and teams in the bound workspace.
func (t *pgTx) MembershipOf(ctx context.Context, tenant, user string) (string, []string, error) {
	var role string
	err := t.tx.QueryRow(ctx, `SELECT role FROM members WHERE tenant = $1 AND user_id = $2`, tenant, user).Scan(&role)
	if err != nil {
		return "", nil, one(err)
	}
	var teams []string
	err = t.tx.QueryRow(ctx, `SELECT coalesce(array_agg(team_id ORDER BY team_id), '{}') FROM team_members
		WHERE tenant = $1 AND user_id = $2`, tenant, user).Scan(&teams)
	return role, teams, err
}

// Members lists the bound workspace's people.
func (t *pgTx) Members(ctx context.Context, tenant string) ([]Member, error) {
	return pgList(ctx, t.tx, func(m *Member) []any {
		return append(userFields(&m.User), &m.Role, &m.JoinedAt, &m.InvitedBy, &m.Handle, &m.Teams)
	}, `SELECT `+userCols+`, m.role, m.joined_at, m.invited_by,
		coalesce((SELECT h.handle FROM handles h WHERE h.tenant = m.tenant AND h.user_id = m.user_id), ''),
		coalesce((SELECT array_agg(t.team_id ORDER BY t.team_id) FROM team_members t
		WHERE t.tenant = m.tenant AND t.user_id = m.user_id), '{}')
		FROM members m JOIN users u ON u.id = m.user_id WHERE m.tenant = $1 ORDER BY lower(u.name), u.email`, tenant)
}

// Teams lists the bound workspace's teams with their members.
func (t *pgTx) Teams(ctx context.Context, tenant string) ([]Team, error) {
	return pgList(ctx, t.tx, func(t *Team) []any {
		return []any{&t.ID, &t.Name, &t.Description, &t.Group, &t.CreatedAt, &t.Members}
	}, `SELECT t.id, t.name, t.description, t.follows, t.created_at,
		coalesce((SELECT array_agg(m.user_id ORDER BY m.user_id) FROM team_members m
		WHERE m.tenant = t.tenant AND m.team_id = t.id), '{}')
		FROM teams t WHERE t.tenant = $1 ORDER BY lower(t.name)`, tenant)
}

// Roles lists the bound workspace's custom roles.
func (t *pgTx) Roles(ctx context.Context, tenant string) ([]Role, error) {
	return pgList(ctx, t.tx, func(r *Role) []any {
		return []any{&r.ID, &r.Name, &r.Description, &r.Actions}
	}, `SELECT id, name, description, actions FROM roles WHERE tenant = $1
		ORDER BY lower(name)`, tenant)
}

// RoleUsage counts the grants and pending invites per role of the bound workspace.
func (t *pgTx) RoleUsage(ctx context.Context, tenant string) (map[string]int, error) {
	rows, err := t.tx.Query(ctx, `SELECT role, count(*) FROM (
		SELECT role FROM grants WHERE tenant = $1
		UNION ALL SELECT role FROM invites WHERE tenant = $1 AND state = 'pending'
		UNION ALL SELECT g->>'role' FROM invites, jsonb_array_elements(grants) g WHERE tenant = $1 AND state = 'pending'
		) x GROUP BY role`, tenant)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	var role string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&role, &n}, func() error {
		out[role] = n
		return nil
	})
	return out, err
}

// grantFields are a grant's fields in the order of the columns read below.
func grantFields(g *Grant) []any {
	return []any{&g.ID, &g.SubjectKind, &g.SubjectID, &g.Role, &g.Namespace, &g.CreatedBy, &g.CreatedAt}
}

// Grants lists the bound workspace's grants.
func (t *pgTx) Grants(ctx context.Context, tenant string) ([]Grant, error) {
	return pgList(ctx, t.tx, grantFields, `SELECT id, subject_kind, subject_id, role, namespace, created_by, created_at
		FROM grants WHERE tenant = $1 ORDER BY namespace, subject_kind, subject_id`, tenant)
}

// GrantsOf are those of some people and teams. Naming both kinds lets the unique key find them.
func (t *pgTx) GrantsOf(ctx context.Context, tenant string, subjects []string) ([]Grant, error) {
	return pgList(ctx, t.tx, grantFields, `SELECT id, subject_kind, subject_id, role, namespace, created_by, created_at
		FROM grants WHERE tenant = $1 AND subject_kind IN ('user', 'team') AND subject_id = ANY($2)
		ORDER BY namespace, subject_kind, subject_id`, tenant, subjects)
}

// Synced tells whether every grant of the tenant has been followed, and every change of one.
func (t *pgTx) Synced(ctx context.Context, tenant string) (bool, error) {
	if !t.follow {
		return false, nil
	}
	var ok bool
	err := t.tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM grant_changes WHERE tenant = $1) AND NOT EXISTS (
		SELECT 1 FROM grants g WHERE g.tenant = $1 AND NOT EXISTS (
		SELECT 1 FROM followed_grants f WHERE f.tenant = $1 AND f.grant_id = g.id))`, tenant).Scan(&ok)
	return ok, err
}

// Audit appends one event.
func (t *pgTx) Audit(ctx context.Context, tenant string, e AuditEvent) error {
	if len(e.Details) == 0 {
		e.Details = json.RawMessage("{}")
	}
	_, err := t.tx.Exec(ctx, `INSERT INTO audit (tenant, actor_id, action, target_kind, target_id, summary, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, tenant, e.ActorID, e.Action, e.TargetKind, e.TargetID, e.Summary,
		e.Details)
	return err
}

// AuditPage reads up to limit events older than before (0: the newest), filtered by action prefix and actor.
func (t *pgTx) AuditPage(ctx context.Context, tenant string, before int64, limit int, prefix, actor string) (
	[]AuditEvent, error) {
	return pgList(ctx, t.tx, func(e *AuditEvent) []any {
		return []any{&e.ID, &e.At, &e.ActorID, &e.Action, &e.TargetKind, &e.TargetID, &e.Summary, &e.Details}
	}, `SELECT id, at, actor_id, action, target_kind, target_id, summary, details
		FROM audit WHERE tenant = $1 AND ($2 = 0 OR id < $2) AND action LIKE $3 || '%' AND ($4 = '' OR actor_id = $4)
		ORDER BY id DESC LIMIT $5`, tenant, before, prefix, actor, limit)
}

// Logins and access tokens.

// loginFields are a login's fields in the order of the columns read below.
func loginFields(l *Login) []any {
	return []any{&l.Provider, &l.Subject, &l.User, &l.Email, &l.Groups, &l.LastSeen}
}

// LoginOf finds a login by the provider's own id of the person.
func (t *pgTx) LoginOf(ctx context.Context, provider, subject string) (Login, error) {
	var l Login
	err := t.tx.QueryRow(ctx, `SELECT provider, subject, user_id, email, groups, last_seen_at FROM logins
		WHERE provider = $1 AND subject = $2`, provider, subject).Scan(loginFields(&l)...)
	return l, one(err)
}

// PutLogin stores a login as seen now.
func (t *pgTx) PutLogin(ctx context.Context, l Login) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO logins (provider, subject, user_id, email, groups) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider, subject) DO UPDATE SET user_id = EXCLUDED.user_id, email = EXCLUDED.email,
		groups = EXCLUDED.groups, last_seen_at = now()`, l.Provider, l.Subject, l.User, l.Email, l.Groups)
	return err
}

// Logins are those of some people, by provider.
func (t *pgTx) Logins(ctx context.Context, users []string) ([]Login, error) {
	return pgList(ctx, t.tx, loginFields, `SELECT provider, subject, user_id, email, groups, last_seen_at FROM logins
		WHERE user_id = ANY($1) ORDER BY provider, subject`, users)
}

// tokenCols are the columns tokenFields reads.
const tokenCols = `id, tenant, user_id, name, hash, created_by, created_at, expires_at, used_at` //nolint:gosec

// tokenFields are a token's fields in the order of tokenCols.
func tokenFields(k *Token) []any {
	return []any{&k.ID, &k.Tenant, &k.User, &k.Name, &k.Hash, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.UsedAt}
}

// TokenByID reads one token.
func (t *pgTx) TokenByID(ctx context.Context, id string) (Token, error) {
	var k Token
	err := t.tx.QueryRow(ctx, `SELECT `+tokenCols+` FROM tokens WHERE id = $1`, id).Scan(tokenFields(&k)...)
	return k, one(err)
}

// Tokens are those of a person that work in one tenant, or everywhere when tenant is empty.
func (t *pgTx) Tokens(ctx context.Context, tenant, user string) ([]Token, error) {
	return pgList(ctx, t.tx, tokenFields, `SELECT `+tokenCols+` FROM tokens WHERE tenant = $1 AND user_id = $2
		ORDER BY created_at DESC, id`, tenant, user)
}

// TokensMadeFor are the tokens of one tenant that a person made for others.
func (t *pgTx) TokensMadeFor(ctx context.Context, tenant, by string) ([]Token, error) {
	return pgList(ctx, t.tx, tokenFields, `SELECT `+tokenCols+` FROM tokens WHERE tenant = $1 AND created_by = $2
		AND user_id <> $2 ORDER BY created_at DESC, id`, tenant, by)
}

// InsertToken stores a new token.
func (t *pgTx) InsertToken(ctx context.Context, k Token) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO tokens (id, tenant, user_id, name, hash, created_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, k.ID, k.Tenant, k.User, k.Name, k.Hash, k.CreatedBy, k.ExpiresAt)
	return err
}

// UseToken notes that a token was used now.
func (t *pgTx) UseToken(ctx context.Context, id string) error {
	return t.changed(ctx, `UPDATE tokens SET used_at = now() WHERE id = $1`, id)
}

// DeleteToken deletes a token.
func (t *pgTx) DeleteToken(ctx context.Context, id string) error {
	return t.changed(ctx, `DELETE FROM tokens WHERE id = $1`, id)
}

// DeleteTokensOf deletes those of a person that work in one tenant.
func (t *pgTx) DeleteTokensOf(ctx context.Context, tenant, user string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM tokens WHERE tenant = $1 AND user_id = $2`, tenant, user)
	return err
}

// Writes of workspaces, members, handles, teams and roles.

// Enter binds the rest of the transaction to another tenant.
func (t *pgTx) Enter(ctx context.Context, tenant string) error {
	_, err := t.tx.Exec(ctx, `SELECT set_config('argus.tenant', $1, true)`, tenant)
	return err
}

// Act binds the rest of the transaction to another person.
func (t *pgTx) Act(ctx context.Context, user string) error {
	_, err := t.tx.Exec(ctx, `SELECT set_config('argus.user', $1, true)`, user)
	return err
}

// CreateWorkspace stores a new workspace.
func (t *pgTx) CreateWorkspace(ctx context.Context, tenant, name, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO workspaces (tenant, name, created_by) VALUES ($1, $2, $3)`, tenant, name, by)
	return err
}

// RenameWorkspace changes a workspace's name.
func (t *pgTx) RenameWorkspace(ctx context.Context, tenant, name string) error {
	return t.changed(ctx, `UPDATE workspaces SET name = $2 WHERE tenant = $1`, tenant, name)
}

// CountMembers counts those with a role, or all when role is empty.
func (t *pgTx) CountMembers(ctx context.Context, tenant, role string) (int, error) {
	var n int
	err := t.tx.QueryRow(ctx, `SELECT count(*) FROM members WHERE tenant = $1 AND ($2 = '' OR role = $2)`, tenant,
		role).Scan(&n)
	return n, err
}

// AddMember puts a person in a workspace.
func (t *pgTx) AddMember(ctx context.Context, tenant, user, role, by string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO members (tenant, user_id, role, invited_by) VALUES ($1, $2, $3, $4)`,
		tenant, user, role, by)
	return err
}

// SetMemberRole changes a member's role.
func (t *pgTx) SetMemberRole(ctx context.Context, tenant, user, role string) error {
	return t.changed(ctx, `UPDATE members SET role = $3 WHERE tenant = $1 AND user_id = $2`, tenant, user, role)
}

// RemoveMember takes a person out of a workspace and, by the foreign key, out of its teams.
func (t *pgTx) RemoveMember(ctx context.Context, tenant, user string) error {
	return t.changed(ctx, `DELETE FROM members WHERE tenant = $1 AND user_id = $2`, tenant, user)
}

// SetWorkspaceState changes a workspace's state.
func (t *pgTx) SetWorkspaceState(ctx context.Context, tenant, state string) error {
	return t.changed(ctx, `UPDATE workspaces SET state = $2 WHERE tenant = $1`, tenant, state)
}

// DeleteWorkspace deletes a workspace and, by the foreign keys, everything kept of it.
func (t *pgTx) DeleteWorkspace(ctx context.Context, tenant string) error {
	if _, err := t.deleteGrants(ctx, tenant, `true`); err != nil {
		return err
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM tokens WHERE tenant = $1`, tenant); err != nil {
		return err
	}
	return t.changed(ctx, `DELETE FROM workspaces WHERE tenant = $1`, tenant)
}

// Handle is the name somebody goes by in a workspace, or "".
func (t *pgTx) Handle(ctx context.Context, tenant, user string) (string, error) {
	return t.text(ctx, `SELECT handle FROM handles WHERE tenant = $1 AND user_id = $2`, tenant, user)
}

// HandleOwner is the id of whoever goes or went by a name, or "".
func (t *pgTx) HandleOwner(ctx context.Context, tenant, handle string) (string, error) {
	return t.text(ctx, `SELECT user_id FROM handles WHERE tenant = $1 AND key = $2`, tenant, textutil.NameKey(handle))
}

// TakeHandle gives a free name to somebody who has none.
func (t *pgTx) TakeHandle(ctx context.Context, tenant, user, handle string) (bool, error) {
	_, err := t.tx.Exec(ctx, `INSERT INTO handles (tenant, key, user_id, handle) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, tenant, textutil.NameKey(handle), user, handle)
	if err != nil {
		return false, err
	}
	who, err := t.HandleOwner(ctx, tenant, handle)
	return who == user, err
}

// text reads one text, "" when there is none.
func (t *pgTx) text(ctx context.Context, sql string, args ...any) (string, error) {
	var out string
	err := t.tx.QueryRow(ctx, sql, args...).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return out, err
}

// CreateTeam stores a new team without members.
func (t *pgTx) CreateTeam(ctx context.Context, tenant string, m Team) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO teams (tenant, id, name, description, follows)
		VALUES ($1, $2, $3, $4, $5)`, tenant, m.ID,
		m.Name, m.Description, m.Group)
	return err
}

// UpdateTeam changes a team's name, description and group.
func (t *pgTx) UpdateTeam(ctx context.Context, tenant string, m Team) error {
	return t.changed(ctx, `UPDATE teams SET name = $3, description = $4, follows = $5 WHERE tenant = $1 AND id = $2`,
		tenant, m.ID, m.Name, m.Description, m.Group)
}

// DeleteTeam deletes a team and, by the foreign key, who was in it.
func (t *pgTx) DeleteTeam(ctx context.Context, tenant, id string) error {
	return t.changed(ctx, `DELETE FROM teams WHERE tenant = $1 AND id = $2`, tenant, id)
}

// AddToTeam adds members to a team.
func (t *pgTx) AddToTeam(ctx context.Context, tenant, id string, users []string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO team_members (tenant, team_id, user_id) SELECT $1, $2, u
		FROM unnest($3::text[]) u
		ON CONFLICT DO NOTHING`, tenant, id, users)
	return err
}

// RemoveFromTeam takes members out of a team.
func (t *pgTx) RemoveFromTeam(ctx context.Context, tenant, id string, users []string) error {
	_, err := t.tx.Exec(ctx, `DELETE FROM team_members WHERE tenant = $1 AND team_id = $2 AND user_id = ANY($3)`,
		tenant, id, users)
	return err
}

// CreateRole stores a new custom role.
func (t *pgTx) CreateRole(ctx context.Context, tenant string, r Role) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO roles (tenant, id, name, description, actions) VALUES ($1, $2, $3, $4, $5)`,
		tenant, r.ID, r.Name, r.Description, r.Actions)
	return err
}

// UpdateRole changes a custom role.
func (t *pgTx) UpdateRole(ctx context.Context, tenant string, r Role) error {
	return t.changed(ctx, `UPDATE roles SET name = $3, description = $4, actions = $5 WHERE tenant = $1 AND id = $2`,
		tenant, r.ID, r.Name, r.Description, r.Actions)
}

// DeleteRole deletes a custom role.
func (t *pgTx) DeleteRole(ctx context.Context, tenant, id string) error {
	return t.changed(ctx, `DELETE FROM roles WHERE tenant = $1 AND id = $2`, tenant, id)
}

// Writes that keep grants and the outbox of their changes in step, and the invite queries.

// PutGrant creates or replaces the grant of a subject on a scope and queues the change.
func (t *pgTx) PutGrant(ctx context.Context, tenant string, g Grant) (Grant, error) {
	if g.ID == "" {
		g.ID = NewID()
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
func (t *pgTx) deleteGrants(ctx context.Context, tenant, where string, args ...any) (int, error) {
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
func (t *pgTx) DeleteNamespaceGrant(ctx context.Context, tenant, id string) error {
	n, err := t.deleteGrants(ctx, tenant, `id = $2 AND namespace <> ''`, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteGrantsOf deletes every grant of a person or a team.
func (t *pgTx) DeleteGrantsOf(ctx context.Context, tenant, kind, subject string) error {
	_, err := t.deleteGrants(ctx, tenant, `subject_kind = $2 AND subject_id = $3`, kind, subject)
	return err
}

// enqueue records a grant's change when somebody follows them.
func (t *pgTx) enqueue(ctx context.Context, tenant, op string, g access.Grant) error {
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
func scanInvite(row pgx.Row) (Invite, error) {
	var in Invite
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
func (t *pgTx) invites(ctx context.Context, where string, args ...any) ([]Invite, error) {
	rows, err := t.tx.Query(ctx, `SELECT `+inviteCols+` FROM invites i JOIN workspaces w USING (tenant) WHERE `+where+
		` ORDER BY i.created_at DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Invite, error) { return scanInvite(row) })
}

// SentInvites lists a workspace's invites.
func (t *pgTx) SentInvites(ctx context.Context, tenant string) ([]Invite, error) {
	return t.invites(ctx, `i.tenant = $1`, tenant)
}

// InboxInvites lists the invites addressed to an address, over every workspace.
func (t *pgTx) InboxInvites(ctx context.Context, email string) ([]Invite, error) {
	return t.invites(ctx, `i.email = $1`, email)
}

// InviteByID reads one invite, locking it.
func (t *pgTx) InviteByID(ctx context.Context, tenant, id string) (Invite, error) {
	in, err := scanInvite(t.tx.QueryRow(ctx, `SELECT `+inviteCols+` FROM invites i JOIN workspaces w USING (tenant)
		WHERE i.tenant = $1 AND i.id = $2 FOR UPDATE OF i`, tenant, id))
	return in, one(err)
}

// ExpirePending marks a workspace's pending invites to an address that have run out as expired.
func (t *pgTx) ExpirePending(ctx context.Context, tenant, email string) error {
	_, err := t.tx.Exec(ctx, `UPDATE invites SET state = 'expired', decided_at = expires_at
		WHERE tenant = $1 AND email = $2 AND state = 'pending' AND expires_at < now()`, tenant, email)
	return err
}

// InsertInvite stores a new pending invite.
func (t *pgTx) InsertInvite(ctx context.Context, in Invite) error {
	if in.Grants == nil {
		in.Grants = []NamespaceGrant{}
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
func (t *pgTx) DecideInvite(ctx context.Context, tenant, id, state, by string) error {
	return t.changed(ctx, `UPDATE invites SET state = $3, decided_at = now(), decided_by = $4
		WHERE tenant = $1 AND id = $2`, tenant, id, state, by)
}

// MemberByEmail returns the id of the workspace member with an address, or "".
func (t *pgTx) MemberByEmail(ctx context.Context, tenant, email string) (string, error) {
	var id string
	err := t.tx.QueryRow(ctx, `SELECT m.user_id FROM members m JOIN users u ON u.id = m.user_id
		WHERE m.tenant = $1 AND lower(u.email) = $2 AND $2 <> '' LIMIT 1`, tenant, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// LockWorkspace holds the row of the bound workspace until the transaction ends.
func (t *pgTx) LockWorkspace(ctx context.Context, tenant string) error {
	return t.changed(ctx, `SELECT 1 FROM workspaces WHERE tenant = $1 FOR UPDATE`, tenant)
}
