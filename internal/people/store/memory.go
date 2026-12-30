// Mem keeps the access domain in the process, for tests and for trying the service without a database.
// Nothing is written to disk. Transactions run one after another. Each works on a copy of the tables that takes their
// place only when it succeeds, so one that fails leaves nothing behind.

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// key names a row of a tenant.
type key struct{ tenant, id string }

// workspace is a workspace's own row.
type workspace struct {
	name, state string
	created     time.Time
}

// handle is the name somebody goes by in a workspace.
type handle struct{ user, name string }

// grantRow is a grant with its tenant.
type grantRow struct {
	Grant
	tenant string
}

// eventRow is an audit event with its tenant.
type eventRow struct {
	AuditEvent
	tenant string
}

// waiting is a change in the outbox.
type waiting struct {
	Change
	next, created time.Time
}

// tables are all the rows. A row is replaced and never changed in place, so a copy of the maps is a snapshot.
type tables struct {
	users      map[string]User
	logins     map[key]Login
	tokens     map[string]Token
	passwords  map[string]Password
	handles    map[key]handle
	workspaces map[string]workspace
	members    map[key]Member
	teams      map[key]Team
	roles      map[key]Role
	grants     map[key]grantRow
	invites    map[key]Invite
	audit      []eventRow
	waits      []waiting
	followed   map[key]string
	last       int64
	follow     bool
}

// copy is a snapshot of the tables.
func (t *tables) copy() *tables {
	return &tables{users: maps.Clone(t.users), workspaces: maps.Clone(t.workspaces), members: maps.Clone(t.members),
		logins: maps.Clone(t.logins), tokens: maps.Clone(t.tokens), handles: maps.Clone(t.handles),
		passwords: maps.Clone(t.passwords),
		teams:     maps.Clone(t.teams), roles: maps.Clone(t.roles),
		grants: maps.Clone(t.grants), invites: maps.Clone(t.invites), audit: slices.Clip(t.audit),
		waits: slices.Clone(t.waits), followed: maps.Clone(t.followed), last: t.last, follow: t.follow}
}

// next is a new number, larger than every one before.
func (t *tables) next() int64 {
	t.last++
	return t.last
}

// DB is a store in memory.
type DB struct {
	mu   sync.Mutex
	rows *tables
}

var _ Store = (*DB)(nil)

var stores sync.Map

// init answers the memory:// scheme.
func init() {
	Register("memory", func(_ context.Context, url string) (Store, error) {
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(url, "memory:"), "//"), "?")
		return Named(name), nil
	})
}

// Named returns the store of a name, the same one for the whole process, so that whatever opens the same memory:// URL
// shares it.
func Named(name string) *DB {
	d, _ := stores.LoadOrStore(name, New())
	return d.(*DB)
}

// New returns an empty store.
func New() *DB {
	return &DB{rows: &tables{users: map[string]User{}, workspaces: map[string]workspace{},
		members: map[key]Member{}, logins: map[key]Login{}, tokens: map[string]Token{},
		passwords: map[string]Password{}, handles: map[key]handle{}, teams: map[key]Team{},
		roles: map[key]Role{}, grants: map[key]grantRow{}, invites: map[key]Invite{},
		followed: map[key]string{}}}
}

// Migrate has nothing to do.
func (d *DB) Migrate(context.Context) error { return nil }

// Follow keeps every later change of a grant.
func (d *DB) Follow() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows.follow = true
}

// Close has nothing to do.
func (d *DB) Close() {}

// run runs fn on a snapshot and keeps it when fn succeeds.
func (d *DB) run(ctx context.Context, fn func(*tables) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	rows := d.rows.copy()
	if err := fn(rows); err != nil {
		return err
	}
	d.rows = rows
	return nil
}

// Tx runs fn in a transaction bound to b.
func (d *DB) Tx(ctx context.Context, b Bind, fn func(Tx) error) error {
	return d.run(ctx, func(t *tables) error { return fn(&tx{tables: t, bind: b}) })
}

// tx is a transaction bound to a tenant and a person.
type tx struct {
	*tables
	bind Bind
}

// Enter binds the rest of the transaction to another tenant.
func (t *tx) Enter(_ context.Context, tenant string) error {
	t.bind.Tenant = tenant
	return nil
}

// Act binds the rest of the transaction to another person.
func (t *tx) Act(_ context.Context, user string) error {
	t.bind.User = user
	return nil
}

// mine tells whether the transaction is bound to a tenant.
func (t *tx) mine(tenant string) bool {
	return tenant != "" && tenant == t.bind.Tenant
}

// writable refuses a write outside the bound tenant or into a workspace that is not there.
func (t *tx) writable(tenant string) error {
	if _, ok := t.workspaces[tenant]; !ok || !t.mine(tenant) {
		return ErrNotAllowed
	}
	return nil
}

// change replaces the row of a table under k with what fn makes of it.
func change[V any](t *tx, table map[key]V, k key, fn func(V) V) error {
	v, ok := table[k]
	if !ok || !t.mine(k.tenant) {
		return ErrNotFound
	}
	table[k] = fn(v)
	return nil
}

// drop deletes a row.
func drop[V any](t *tx, table map[key]V, k key) error {
	if _, ok := table[k]; !ok || !t.mine(k.tenant) {
		return ErrNotFound
	}
	delete(table, k)
	return nil
}

// list returns the rows of the bound tenant in the order of by.
func list[V any](t *tx, table map[key]V, tenant string, by func(V) string) []V {
	var out []V
	if !t.mine(tenant) {
		return out
	}
	for k, v := range table {
		if k.tenant == tenant {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b V) int { return strings.Compare(by(a), by(b)) })
	return out
}

// taken tells whether another row of the tenant has the same name, whatever its case.
func taken[V any](table map[key]V, k key, name string, of func(V) string) bool {
	for o, v := range table {
		if o.tenant == k.tenant && o.id != k.id && strings.EqualFold(of(v), name) {
			return true
		}
	}
	return false
}

// The outbox of grant changes, over every tenant.

// outbox is a transaction over the grant changes.
type outbox struct{ *tables }

// Outbox runs fn in a transaction that is bound to no tenant. Other transactions wait while it runs, so this store is
// not for a target that is slow to answer.
func (d *DB) Outbox(ctx context.Context, fn func(Outbox) error) error {
	return d.run(ctx, func(t *tables) error { return fn(&outbox{t}) })
}

// Waiting counts the changes that wait and gives the age in seconds of the oldest.
func (d *DB) Waiting(ctx context.Context) (n int, age float64, err error) {
	err = d.run(ctx, func(t *tables) error {
		for _, w := range t.waits {
			n, age = n+1, max(age, time.Since(w.created).Seconds())
		}
		return nil
	})
	return n, age, err
}

// Due returns the changes that are due, only the newest of each grant.
func (o *outbox) Due(_ context.Context, limit int) ([]Change, error) {
	newest := map[key]int64{}
	for _, w := range o.waits {
		k := key{w.Tenant, w.Grant.ID}
		newest[k] = max(newest[k], w.ID)
	}
	var out []Change
	for _, w := range o.waits {
		if len(out) < limit && newest[key{w.Tenant, w.Grant.ID}] == w.ID && !w.next.After(time.Now()) {
			out = append(out, w.Change)
		}
	}
	return out, nil
}

// FollowedAs is the id the other side gave a grant, or "".
func (o *outbox) FollowedAs(_ context.Context, tenant, grant string) (string, error) {
	return o.followed[key{tenant, grant}], nil
}

// Applied remembers that id and drops the change with the older ones of its grant.
func (o *outbox) Applied(_ context.Context, c Change, id string) error {
	k := key{c.Tenant, c.Grant.ID}
	o.followed[k] = id
	if id == "" {
		delete(o.followed, k)
	}
	o.waits = slices.DeleteFunc(o.waits, func(w waiting) bool {
		return w.Tenant == c.Tenant && w.Grant.ID == c.Grant.ID && w.ID <= c.ID
	})
	return nil
}

// Failed notes a failure and makes the change due again after wait.
func (o *outbox) Failed(_ context.Context, c Change, wait time.Duration, _ string) error {
	for i, w := range o.waits {
		if w.ID == c.ID {
			o.waits[i].Attempts, o.waits[i].next = w.Attempts+1, time.Now().Add(wait)
		}
	}
	return nil
}

// Usernames and passwords.

// PasswordOf finds a password by its username.
func (t *tx) PasswordOf(_ context.Context, username string) (Password, error) {
	for _, p := range t.passwords {
		if p.Username == username {
			return p, nil
		}
	}
	return Password{}, ErrNotFound
}

// Passwords are those of some people, by username.
func (t *tx) Passwords(_ context.Context, users []string) ([]Password, error) {
	var out []Password
	for _, id := range users {
		if p, ok := t.passwords[id]; ok {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Password) int { return strings.Compare(a.Username, b.Username) })
	return out, nil
}

// PutPassword stores the username and password of a person, in place of those they had.
func (t *tx) PutPassword(ctx context.Context, p Password) error {
	if _, ok := t.users[p.User]; !ok || p.Username == "" || p.Username != strings.ToLower(p.Username) {
		return ErrNotAllowed
	}
	if had, err := t.PasswordOf(ctx, p.Username); err == nil && had.User != p.User {
		return ErrExists
	}
	p.ChangedAt = time.Now()
	t.passwords[p.User] = p
	return nil
}

// DeletePassword takes the username and password of a person away.
func (t *tx) DeletePassword(_ context.Context, user string) error {
	delete(t.passwords, user)
	return nil
}

// People, workspaces, members, handles and teams.

// keyRe is the shape of tenant keys.
var keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// UpsertUser stores somebody as seen now.
func (t *tx) UpsertUser(_ context.Context, u User) error {
	u.Kind = cmp.Or(u.Kind, Person)
	u.LastSeen = time.Now()
	t.users[u.ID] = u
	return nil
}

// Users reads people by id.
func (t *tx) Users(_ context.Context, ids []string) (map[string]User, error) {
	out := map[string]User{}
	for _, id := range ids {
		if u, ok := t.users[id]; ok {
			out[id] = u
		}
	}
	return out, nil
}

// PeopleByEmail are the persons with an address.
func (t *tx) PeopleByEmail(_ context.Context, email string) ([]User, error) {
	var out []User
	for _, u := range t.users {
		if u.Kind == Person && u.Email != "" && strings.ToLower(u.Email) == email {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b User) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// visible tells whether the transaction may read a workspace: it is bound to it, or the bound person is a member or
// invited.
func (t *tx) visible(tenant string) bool {
	if t.mine(tenant) {
		return true
	}
	if _, ok := t.members[key{tenant, t.bind.User}]; ok && t.bind.User != "" {
		return true
	}
	for k, in := range t.invites {
		if k.tenant == tenant && t.bind.Email != "" && in.Email == t.bind.Email {
			return true
		}
	}
	return false
}

// seen are the members of a workspace the transaction may read, by role when one is given.
func (t *tx) seen(tenant, role string) []Member {
	var out []Member
	for k, m := range t.members {
		own := k.id != "" && k.id == t.bind.User
		if k.tenant == tenant && (own || t.mine(tenant)) && (role == "" || m.Role == role) {
			out = append(out, m)
		}
	}
	return out
}

// MyWorkspaces lists the workspaces the bound person belongs to.
func (t *tx) MyWorkspaces(_ context.Context, user string) ([]Workspace, error) {
	var out []Workspace
	for k, m := range t.members {
		if k.id != user || (user != t.bind.User && !t.mine(k.tenant)) {
			continue
		}
		w := t.workspaces[k.tenant]
		out = append(out, Workspace{Tenant: k.tenant, Name: w.name, MyRole: m.Role, State: w.state,
			CreatedAt: w.created,
			Members:   len(t.seen(k.tenant, ""))})
	}
	slices.SortFunc(out, func(a, b Workspace) int {
		return strings.Compare(strings.ToLower(a.Name)+a.Tenant, strings.ToLower(b.Name)+b.Tenant)
	})
	return out, nil
}

// WorkspaceByID reads a workspace.
func (t *tx) WorkspaceByID(_ context.Context, tenant string) (Workspace, error) {
	w, ok := t.workspaces[tenant]
	if !ok || !t.visible(tenant) {
		return Workspace{}, ErrNotFound
	}
	return Workspace{Tenant: tenant, Name: w.name, State: w.state, CreatedAt: w.created,
		Members: len(t.seen(tenant, ""))}, nil
}

// WorkspaceExists tells whether the bound tenant's key is taken.
func (t *tx) WorkspaceExists(_ context.Context, tenant string) (bool, error) {
	_, ok := t.workspaces[tenant]
	return ok && t.visible(tenant), nil
}

// CreateWorkspace stores a new workspace.
func (t *tx) CreateWorkspace(_ context.Context, tenant, name, _ string) error {
	if !t.mine(tenant) || !keyRe.MatchString(tenant) {
		return ErrNotAllowed
	}
	if _, ok := t.workspaces[tenant]; ok {
		return ErrExists
	}
	t.workspaces[tenant] = workspace{name: name, state: Active, created: time.Now()}
	return nil
}

// RenameWorkspace changes a workspace's name.
func (t *tx) RenameWorkspace(_ context.Context, tenant, name string) error {
	w, ok := t.workspaces[tenant]
	if !ok || !t.mine(tenant) {
		return ErrNotFound
	}
	w.name = name
	t.workspaces[tenant] = w
	return nil
}

// SetWorkspaceState changes a workspace's state.
func (t *tx) SetWorkspaceState(_ context.Context, tenant, state string) error {
	w, ok := t.workspaces[tenant]
	if !ok || !t.mine(tenant) {
		return ErrNotFound
	}
	w.state = state
	t.workspaces[tenant] = w
	return nil
}

// DeleteWorkspace deletes a workspace with everything kept of it.
func (t *tx) DeleteWorkspace(_ context.Context, tenant string) error {
	if _, ok := t.workspaces[tenant]; !ok || !t.mine(tenant) {
		return ErrNotFound
	}
	t.deleteGrants(tenant, func(Grant) bool { return true })
	forget(t.members, tenant)
	forget(t.handles, tenant)
	forget(t.teams, tenant)
	forget(t.roles, tenant)
	forget(t.invites, tenant)
	maps.DeleteFunc(t.tokens, func(_ string, k Token) bool { return k.Tenant == tenant })
	t.audit = slices.DeleteFunc(slices.Clone(t.audit), func(e eventRow) bool { return e.tenant == tenant })
	delete(t.workspaces, tenant)
	return nil
}

// forget deletes a tenant's rows of a table.
func forget[V any](table map[key]V, tenant string) {
	maps.DeleteFunc(table, func(k key, _ V) bool { return k.tenant == tenant })
}

// Members lists a workspace's people.
func (t *tx) Members(ctx context.Context, tenant string) ([]Member, error) {
	out := t.seen(tenant, "")
	for i := range out {
		out[i].Handle, _ = t.Handle(ctx, tenant, out[i].User.ID)
		out[i].User = t.users[out[i].User.ID]
		out[i].Teams = t.teamsOf(tenant, out[i].User.ID)
	}
	slices.SortFunc(out, func(a, b Member) int {
		return strings.Compare(strings.ToLower(a.User.Name)+"\x00"+a.User.Email,
			strings.ToLower(b.User.Name)+"\x00"+b.User.Email)
	})
	return out, nil
}

// teamsOf are the ids of the teams a person is in.
func (t *tx) teamsOf(tenant, user string) []string {
	out := []string{}
	for _, m := range list(t, t.teams, tenant, func(m Team) string { return m.ID }) {
		if slices.Contains(m.Members, user) {
			out = append(out, m.ID)
		}
	}
	return out
}

// CountMembers counts those with a role, or all when role is empty.
func (t *tx) CountMembers(_ context.Context, tenant, role string) (int, error) {
	return len(t.seen(tenant, role)), nil
}

// MembershipOf reads a person's role and teams.
func (t *tx) MembershipOf(_ context.Context, tenant, user string) (string, []string, error) {
	for _, m := range t.seen(tenant, "") {
		if m.User.ID == user {
			return m.Role, t.teamsOf(tenant, user), nil
		}
	}
	return "", nil, ErrNotFound
}

// MemberByEmail is the id of the member with an address, or "".
func (t *tx) MemberByEmail(_ context.Context, tenant, email string) (string, error) {
	for _, m := range t.seen(tenant, "") {
		if email != "" && strings.ToLower(t.users[m.User.ID].Email) == email {
			return m.User.ID, nil
		}
	}
	return "", nil
}

// AddMember puts a person in a workspace.
func (t *tx) AddMember(_ context.Context, tenant, user, role, by string) error {
	if err := t.writable(tenant); err != nil {
		return err
	}
	if _, ok := t.users[user]; !ok {
		return ErrNotAllowed
	}
	k := key{tenant, user}
	if _, ok := t.members[k]; ok {
		return ErrExists
	}
	t.members[k] = Member{User: User{ID: user}, Role: role, InvitedBy: by, JoinedAt: time.Now()}
	return nil
}

// SetMemberRole changes a member's role.
func (t *tx) SetMemberRole(_ context.Context, tenant, user, role string) error {
	return change(t, t.members, key{tenant, user}, func(m Member) Member {
		m.Role = role
		return m
	})
}

// RemoveMember takes a person out of a workspace and its teams.
func (t *tx) RemoveMember(ctx context.Context, tenant, user string) error {
	if err := drop(t, t.members, key{tenant, user}); err != nil {
		return err
	}
	for _, id := range t.teamsOf(tenant, user) {
		if err := t.RemoveFromTeam(ctx, tenant, id, []string{user}); err != nil {
			return err
		}
	}
	return nil
}

// Handle is the name somebody goes by in a workspace, or "".
func (t *tx) Handle(_ context.Context, tenant, user string) (string, error) {
	for k, h := range t.handles {
		if k.tenant == tenant && h.user == user && t.mine(tenant) {
			return h.name, nil
		}
	}
	return "", nil
}

// HandleOwner is the id of whoever goes or went by a name, or "".
func (t *tx) HandleOwner(_ context.Context, tenant, name string) (string, error) {
	if !t.mine(tenant) {
		return "", nil
	}
	return t.handles[key{tenant, textutil.NameKey(name)}].user, nil
}

// TakeHandle gives a free name to somebody who has none.
func (t *tx) TakeHandle(ctx context.Context, tenant, user, name string) (bool, error) {
	if err := t.writable(tenant); err != nil {
		return false, err
	}
	k := key{tenant, textutil.NameKey(name)}
	if h, ok := t.handles[k]; ok {
		return h.user == user, nil
	}
	if had, _ := t.Handle(ctx, tenant, user); had != "" {
		return false, nil
	}
	t.handles[k] = handle{user, name}
	return true, nil
}

// Teams lists a workspace's teams with their members.
func (t *tx) Teams(_ context.Context, tenant string) ([]Team, error) {
	return list(t, t.teams, tenant, func(m Team) string { return strings.ToLower(m.Name) }), nil
}

// CreateTeam stores a new team without members.
func (t *tx) CreateTeam(_ context.Context, tenant string, m Team) error {
	if err := t.writable(tenant); err != nil {
		return err
	}
	k := key{tenant, m.ID}
	if _, ok := t.teams[k]; ok || taken(t.teams, k, m.Name, teamName) {
		return ErrExists
	}
	m.Members, m.CreatedAt = []string{}, time.Now()
	t.teams[k] = m
	return nil
}

// teamName is a team's name.
func teamName(m Team) string { return m.Name }

// UpdateTeam changes a team's name, description and group.
func (t *tx) UpdateTeam(_ context.Context, tenant string, m Team) error {
	k := key{tenant, m.ID}
	if t.mine(tenant) && taken(t.teams, k, m.Name, teamName) {
		return ErrExists
	}
	return change(t, t.teams, k, func(old Team) Team {
		old.Name, old.Description, old.Group = m.Name, m.Description, m.Group
		return old
	})
}

// DeleteTeam deletes a team.
func (t *tx) DeleteTeam(_ context.Context, tenant, id string) error {
	return drop(t, t.teams, key{tenant, id})
}

// AddToTeam adds members to a team.
func (t *tx) AddToTeam(_ context.Context, tenant, id string, users []string) error {
	k := key{tenant, id}
	m, ok := t.teams[k]
	if len(users) == 0 {
		return nil
	}
	if !ok || !t.mine(tenant) {
		return ErrNotAllowed
	}
	in := slices.Clone(m.Members)
	for _, u := range users {
		if _, ok := t.members[key{tenant, u}]; !ok {
			return ErrNotAllowed
		}
		in = append(in, u)
	}
	slices.Sort(in)
	m.Members = slices.Compact(in)
	t.teams[k] = m
	return nil
}

// RemoveFromTeam takes members out of a team.
func (t *tx) RemoveFromTeam(_ context.Context, tenant, id string, users []string) error {
	k := key{tenant, id}
	if m, ok := t.teams[k]; ok && t.mine(tenant) {
		m.Members = slices.DeleteFunc(slices.Clone(m.Members), func(u string) bool { return slices.Contains(users, u) })
		t.teams[k] = m
	}
	return nil
}

// LockWorkspace finds the workspace. Transactions of this store run one after another, so there is nobody to hold back.
func (t *tx) LockWorkspace(_ context.Context, tenant string) error {
	if _, ok := t.workspaces[tenant]; !ok || !t.mine(tenant) {
		return ErrNotFound
	}
	return nil
}

// Roles, grants, invites and the audit log.

// Roles lists a workspace's custom roles.
func (t *tx) Roles(_ context.Context, tenant string) ([]Role, error) {
	return list(t, t.roles, tenant, func(r Role) string { return strings.ToLower(r.Name) }), nil
}

// roleName is a role's name.
func roleName(r Role) string { return r.Name }

// CreateRole stores a new custom role.
func (t *tx) CreateRole(_ context.Context, tenant string, r Role) error {
	if err := t.writable(tenant); err != nil {
		return err
	}
	k := key{tenant, r.ID}
	if _, ok := t.roles[k]; ok || taken(t.roles, k, r.Name, roleName) {
		return ErrExists
	}
	r.Actions = slices.Clone(r.Actions)
	t.roles[k] = r
	return nil
}

// UpdateRole changes a custom role.
func (t *tx) UpdateRole(_ context.Context, tenant string, r Role) error {
	k := key{tenant, r.ID}
	if t.mine(tenant) && taken(t.roles, k, r.Name, roleName) {
		return ErrExists
	}
	r.Actions = slices.Clone(r.Actions)
	return change(t, t.roles, k, func(Role) Role { return r })
}

// DeleteRole deletes a custom role.
func (t *tx) DeleteRole(_ context.Context, tenant, id string) error {
	return drop(t, t.roles, key{tenant, id})
}

// RoleUsage counts the grants and pending invites per role.
func (t *tx) RoleUsage(ctx context.Context, tenant string) (map[string]int, error) {
	out := map[string]int{}
	grants, _ := t.Grants(ctx, tenant)
	for _, g := range grants {
		out[g.Role]++
	}
	for k, in := range t.invites {
		if k.tenant != tenant || !t.mine(tenant) || in.State != "pending" {
			continue
		}
		out[in.Role]++
		for _, g := range in.Grants {
			out[g.Role]++
		}
	}
	return out, nil
}

// Grants lists a workspace's grants.
func (t *tx) Grants(_ context.Context, tenant string) ([]Grant, error) {
	rows := list(t, t.grants, tenant, func(g grantRow) string {
		return g.Namespace + "\x00" + g.SubjectKind + "\x00" + g.SubjectID
	})
	var out []Grant
	for _, g := range rows {
		out = append(out, g.Grant)
	}
	return out, nil
}

// GrantsOf are those of some people and teams.
func (t *tx) GrantsOf(ctx context.Context, tenant string, subjects []string) ([]Grant, error) {
	all, err := t.Grants(ctx, tenant)
	return slices.DeleteFunc(all, func(g Grant) bool { return !slices.Contains(subjects, g.SubjectID) }), err
}

// PutGrant creates or replaces the grant of a subject on a scope and queues the change.
func (t *tx) PutGrant(_ context.Context, tenant string, g Grant) (Grant, error) {
	if err := t.writable(tenant); err != nil {
		return g, err
	}
	if g.SubjectKind != access.SubjectUser && g.SubjectKind != access.SubjectTeam {
		return g, ErrNotAllowed
	}
	if g.ID == "" {
		g.ID = NewID()
	}
	for k, o := range t.grants {
		if k.tenant == tenant && o.SubjectKind == g.SubjectKind && o.SubjectID == g.SubjectID &&
			o.Namespace == g.Namespace {
			g.ID = o.ID
		}
	}
	g.CreatedAt = time.Now()
	t.grants[key{tenant, g.ID}] = grantRow{g, tenant}
	t.queue(tenant, "put", g.Grant)
	return g, nil
}

// queue records a grant's change when somebody follows them.
func (t *tx) queue(tenant, op string, g access.Grant) {
	if !t.follow {
		return
	}
	now := time.Now()
	t.waits = append(t.waits, waiting{next: now, created: now,
		Change: Change{ID: t.next(), Tenant: tenant, Op: op, Grant: g}})
}

// deleteGrants deletes the grants which picks, queues their removal and counts them.
func (t *tx) deleteGrants(tenant string, which func(Grant) bool) int {
	n := 0
	for _, g := range list(t, t.grants, tenant, func(g grantRow) string { return g.ID }) {
		if !which(g.Grant) {
			continue
		}
		delete(t.grants, key{tenant, g.ID})
		t.queue(tenant, "delete", access.Grant{ID: g.ID})
		n++
	}
	return n
}

// DeleteNamespaceGrant deletes one grant on a namespace.
func (t *tx) DeleteNamespaceGrant(_ context.Context, tenant, id string) error {
	if t.deleteGrants(tenant, func(g Grant) bool { return g.ID == id && g.Namespace != "" }) == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteGrantsOf deletes every grant of a person or a team.
func (t *tx) DeleteGrantsOf(_ context.Context, tenant, kind, subject string) error {
	t.deleteGrants(tenant, func(g Grant) bool { return g.SubjectKind == kind && g.SubjectID == subject })
	return nil
}

// Synced tells whether every grant of the tenant has been followed, and every change of one.
func (t *tx) Synced(_ context.Context, tenant string) (bool, error) {
	if !t.follow || slices.ContainsFunc(t.waits, func(w waiting) bool { return w.Tenant == tenant }) {
		return false, nil
	}
	for k := range t.grants {
		if _, ok := t.followed[k]; k.tenant == tenant && !ok {
			return false, nil
		}
	}
	return true, nil
}

// readInvites returns the invites keep picks, the newest first, as they read now.
func (t *tx) readInvites(keep func(Invite) bool) []Invite {
	var out []Invite
	for k, in := range t.invites {
		if !keep(in) || (!t.mine(k.tenant) && (t.bind.Email == "" || in.Email != t.bind.Email)) {
			continue
		}
		in.WorkspaceName = t.workspaces[k.tenant].name
		if in.State == "pending" && time.Now().After(in.ExpiresAt) {
			in.State = "expired"
		}
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b Invite) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out[:min(len(out), 500)]
}

// SentInvites lists a workspace's invites.
func (t *tx) SentInvites(_ context.Context, tenant string) ([]Invite, error) {
	return t.readInvites(func(in Invite) bool { return in.Tenant == tenant }), nil
}

// InboxInvites lists the invites to an address over every workspace.
func (t *tx) InboxInvites(_ context.Context, email string) ([]Invite, error) {
	return t.readInvites(func(in Invite) bool { return in.Email == email }), nil
}

// InviteByID reads one invite.
func (t *tx) InviteByID(_ context.Context, tenant, id string) (Invite, error) {
	got := t.readInvites(func(in Invite) bool { return in.Tenant == tenant && in.ID == id })
	if len(got) == 0 {
		return Invite{}, ErrNotFound
	}
	return got[0], nil
}

// InsertInvite stores a pending invite.
func (t *tx) InsertInvite(_ context.Context, in Invite) error {
	if err := t.writable(in.Tenant); err != nil {
		return err
	}
	if in.Email != strings.ToLower(in.Email) {
		return ErrNotAllowed
	}
	for k, o := range t.invites {
		if k.tenant == in.Tenant && (k.id == in.ID || (o.Email == in.Email && o.State == "pending")) {
			return ErrExists
		}
	}
	in.State, in.DecidedAt, in.DecidedBy = "pending", nil, ""
	in.Teams, in.TeamNames, in.Grants = slices.Clone(in.Teams), slices.Clone(in.TeamNames), slices.Clone(in.Grants)
	t.invites[key{in.Tenant, in.ID}] = in
	return nil
}

// ExpirePending marks the pending invites to an address that have run out as expired.
func (t *tx) ExpirePending(_ context.Context, tenant, email string) error {
	for k, in := range t.invites {
		if k.tenant != tenant || !t.mine(tenant) || in.Email != email || in.State != "pending" ||
			time.Now().Before(in.ExpiresAt) {
			continue
		}
		at := in.ExpiresAt
		in.State, in.DecidedAt = "expired", &at
		t.invites[k] = in
	}
	return nil
}

// DecideInvite moves an invite out of pending.
func (t *tx) DecideInvite(_ context.Context, tenant, id, state, by string) error {
	now := time.Now()
	return change(t, t.invites, key{tenant, id}, func(in Invite) Invite {
		in.State, in.DecidedAt, in.DecidedBy = state, &now, by
		return in
	})
}

// Audit appends one event.
func (t *tx) Audit(_ context.Context, tenant string, e AuditEvent) error {
	if err := t.writable(tenant); err != nil {
		return err
	}
	if len(e.Details) == 0 {
		e.Details = json.RawMessage("{}")
	}
	e.ID, e.At = t.next(), time.Now()
	t.audit = append(t.audit, eventRow{e, tenant})
	return nil
}

// AuditPage reads up to limit events older than before (0 for the newest), by action prefix and actor.
func (t *tx) AuditPage(_ context.Context, tenant string, before int64, limit int, prefix, actor string) (
	[]AuditEvent, error) {
	var out []AuditEvent
	for _, e := range slices.Backward(t.audit) {
		if len(out) == limit {
			break
		}
		if e.tenant == tenant && t.mine(tenant) && (before == 0 || e.ID < before) &&
			strings.HasPrefix(e.Action, prefix) && (actor == "" || e.ActorID == actor) {
			out = append(out, e.AuditEvent)
		}
	}
	return out, nil
}

// Logins and access tokens.

// LoginOf finds a login by the provider's own id of the person.
func (t *tx) LoginOf(_ context.Context, provider, subject string) (Login, error) {
	l, ok := t.logins[key{provider, subject}]
	if !ok {
		return l, ErrNotFound
	}
	return l, nil
}

// PutLogin stores a login as seen now.
func (t *tx) PutLogin(_ context.Context, l Login) error {
	if _, ok := t.users[l.User]; !ok {
		return ErrNotAllowed
	}
	l.LastSeen, l.Groups = time.Now(), slices.Clone(l.Groups)
	t.logins[key{l.Provider, l.Subject}] = l
	return nil
}

// Logins are those of some people, by provider.
func (t *tx) Logins(_ context.Context, users []string) ([]Login, error) {
	var out []Login
	for _, l := range t.logins {
		if slices.Contains(users, l.User) {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b Login) int {
		return strings.Compare(a.Provider+"\x00"+a.Subject, b.Provider+"\x00"+b.Subject)
	})
	return out, nil
}

// reads tells whether the transaction may read and change a token.
func (t *tx) reads(k Token) bool {
	return t.mine(k.Tenant) || (k.User != "" && k.User == t.bind.User) || (k.ID != "" && k.ID == t.bind.Token)
}

// TokenByID reads one token.
func (t *tx) TokenByID(_ context.Context, id string) (Token, error) {
	k, ok := t.tokens[id]
	if !ok || !t.reads(k) {
		return Token{}, ErrNotFound
	}
	return k, nil
}

// Tokens are those of a person that work in one tenant, or everywhere when tenant is empty.
func (t *tx) Tokens(_ context.Context, tenant, user string) ([]Token, error) {
	return t.pick(func(k Token) bool { return k.Tenant == tenant && k.User == user }), nil
}

// TokensMadeFor are the tokens of one tenant that a person made for others.
func (t *tx) TokensMadeFor(_ context.Context, tenant, by string) ([]Token, error) {
	return t.pick(func(k Token) bool { return k.Tenant == tenant && k.CreatedBy == by && k.User != by }), nil
}

// pick returns the tokens which picks among those the transaction may read, the newest first.
func (t *tx) pick(which func(Token) bool) []Token {
	var out []Token
	for _, k := range t.tokens {
		if which(k) && t.reads(k) {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b Token) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

// InsertToken stores a new token.
func (t *tx) InsertToken(_ context.Context, k Token) error {
	if _, ok := t.users[k.User]; !ok || !t.reads(k) {
		return ErrNotAllowed
	}
	if _, ok := t.tokens[k.ID]; ok {
		return ErrExists
	}
	k.CreatedAt = time.Now()
	t.tokens[k.ID] = k
	return nil
}

// UseToken notes that a token was used now.
func (t *tx) UseToken(ctx context.Context, id string) error {
	k, err := t.TokenByID(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now()
	k.UsedAt = &now
	t.tokens[id] = k
	return nil
}

// DeleteToken deletes a token.
func (t *tx) DeleteToken(ctx context.Context, id string) error {
	if _, err := t.TokenByID(ctx, id); err != nil {
		return err
	}
	delete(t.tokens, id)
	return nil
}

// DeleteTokensOf deletes those of a person that work in one tenant.
func (t *tx) DeleteTokensOf(_ context.Context, tenant, user string) error {
	maps.DeleteFunc(t.tokens, func(_ string, k Token) bool {
		return k.Tenant == tenant && k.User == user && t.reads(k)
	})
	return nil
}
