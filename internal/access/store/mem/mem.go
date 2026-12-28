// Package mem keeps the access domain in the process, for tests and for trying the service without a database.
// Nothing is written to disk. Transactions run one after another. Each works on a copy of the tables that takes their
// place only when it succeeds, so one that fails leaves nothing behind.
package mem

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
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
	store.Grant
	tenant string
}

// eventRow is an audit event with its tenant.
type eventRow struct {
	store.AuditEvent
	tenant string
}

// waiting is a change in the outbox.
type waiting struct {
	store.Change
	next, created time.Time
}

// tables are all the rows. A row is replaced and never changed in place, so a copy of the maps is a snapshot.
type tables struct {
	users      map[string]store.User
	logins     map[key]store.Login
	tokens     map[string]store.Token
	passwords  map[string]store.Password
	handles    map[key]handle
	workspaces map[string]workspace
	members    map[key]store.Member
	teams      map[key]store.Team
	roles      map[key]store.Role
	grants     map[key]grantRow
	invites    map[key]store.Invite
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

var _ store.Store = (*DB)(nil)

var stores sync.Map

// init answers the memory:// scheme.
func init() {
	store.Register("memory", func(_ context.Context, url string) (store.Store, error) {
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
	return &DB{rows: &tables{users: map[string]store.User{}, workspaces: map[string]workspace{},
		members: map[key]store.Member{}, logins: map[key]store.Login{}, tokens: map[string]store.Token{},
		passwords: map[string]store.Password{}, handles: map[key]handle{}, teams: map[key]store.Team{},
		roles: map[key]store.Role{}, grants: map[key]grantRow{}, invites: map[key]store.Invite{},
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
func (d *DB) Tx(ctx context.Context, b store.Bind, fn func(store.Tx) error) error {
	return d.run(ctx, func(t *tables) error { return fn(&tx{tables: t, bind: b}) })
}

// tx is a transaction bound to a tenant and a person.
type tx struct {
	*tables
	bind store.Bind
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
		return store.ErrNotAllowed
	}
	return nil
}

// change replaces the row of a table under k with what fn makes of it.
func change[V any](t *tx, table map[key]V, k key, fn func(V) V) error {
	v, ok := table[k]
	if !ok || !t.mine(k.tenant) {
		return store.ErrNotFound
	}
	table[k] = fn(v)
	return nil
}

// drop deletes a row.
func drop[V any](t *tx, table map[key]V, k key) error {
	if _, ok := table[k]; !ok || !t.mine(k.tenant) {
		return store.ErrNotFound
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
