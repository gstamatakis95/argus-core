// Package storetest is the suite every adapter of the access store has to pass, and opens the adapters for the tests of
// what is built on them: always the one in memory, and Postgres when ARGUS_TEST_DATABASE_URL names a server.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store/pg"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Each runs a test on an empty store of every adapter.
func Each(t *testing.T, fn func(t *testing.T, db store.Store)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) { fn(t, mem.New()) })
	t.Run("postgres", func(t *testing.T) { fn(t, postgres(t)) })
}

// plain is a role that row-level security holds for, which it does not for the superuser tests often run as.
const plain = "argus_access_test"

// asPlain is the URL of the test server for the plain role, which is made when a superuser runs the tests. Anybody else
// tests as who they are.
func asPlain(ctx context.Context, t *testing.T, server string) string {
	t.Helper()
	c, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	var super bool
	if err := c.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super); err != nil {
		t.Fatal(err)
	}
	if !super {
		return server
	}
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(7261001)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `DO $$ BEGIN
		IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+plain+`') THEN
			CREATE ROLE `+plain+` LOGIN PASSWORD '`+plain+`';
		END IF;
		EXECUTE format('GRANT CREATE ON DATABASE %I TO `+plain+`', current_database());
	END $$`); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(plain, plain)
	return u.String()
}

// postgres opens a migrated schema of its own, skipping without a test server.
func postgres(t *testing.T) store.Store {
	t.Helper()
	server := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if server == "" {
		t.Skip("ARGUS_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("t_%x", rand.Uint64())
	db, err := pg.Open(ctx, asPlain(ctx, t, server), schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		db.Close()
	})
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

// In runs fn in a transaction that must succeed.
func In(t *testing.T, db store.Store, b store.Bind, fn func(context.Context, store.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := db.Tx(ctx, b, func(tx store.Tx) error { return fn(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

// fails runs fn in a transaction that must fail with want.
func fails(t *testing.T, db store.Store, b store.Bind, want error, fn func(context.Context, store.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := db.Tx(ctx, b, func(tx store.Tx) error { return fn(ctx, tx) }); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

// Workspace makes a workspace whose owner is the user "ann".
func Workspace(t *testing.T, db store.Store, tenant string) {
	t.Helper()
	In(t, db, store.Bind{Tenant: tenant}, func(ctx context.Context, tx store.Tx) error {
		return errors.Join(tx.UpsertUser(ctx, store.User{ID: "ann", Email: "Ann@example.org", Name: "Ann"}),
			tx.CreateWorkspace(ctx, tenant, "The "+tenant, "ann"),
			tx.AddMember(ctx, tenant, "ann", "owner", ""))
	})
}

// run checks an adapter that open gives empty.
func run(t *testing.T, open func(t *testing.T) store.Store) {
	for name, fn := range map[string]func(*testing.T, store.Store){"undo": undo, "rules": rules, "teams": teams,
		"wall": wall, "grants": grants, "invites": invites, "audit": audit, "outbox": outbox, "logins": logins,
		"passwords": passwords,
		"tokens":    tokens, "handles": handles, "end": end} {
		t.Run(name, func(t *testing.T) { fn(t, open(t)) })
	}
}

// undo checks a failed transaction leaves nothing.
func undo(t *testing.T, db store.Store) {
	db.Follow()
	Workspace(t, db, "acme")
	b, oops := store.Bind{Tenant: "acme"}, errors.New("oops")
	fails(t, db, b, oops, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "user", SubjectID: "ann",
			Actions: []string{"x"}}})
		return errors.Join(err, tx.RenameWorkspace(ctx, "acme", "Gone"), tx.SetMemberRole(ctx, "acme", "ann", "viewer"),
			tx.Audit(ctx, "acme", store.AuditEvent{Action: "a"}), oops)
	})
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, "acme")
		role, _, err2 := tx.MembershipOf(ctx, "acme", "ann")
		gs, err3 := tx.Grants(ctx, "acme")
		evs, err4 := tx.AuditPage(ctx, "acme", 0, 10, "", "")
		ok, err5 := tx.Synced(ctx, "acme")
		if w.Name != "The acme" || w.Members != 1 || role != "owner" || len(gs) != 0 || len(evs) != 0 || !ok {
			t.Errorf("a failed transaction left %v %s %v %v synced %v", w, role, gs, evs, ok)
		}
		return errors.Join(err, err2, err3, err4, err5)
	})
}

// rules checks which writes are refused and how.
func rules(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	b := store.Bind{Tenant: "acme"}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		return errors.Join(tx.CreateTeam(ctx, "acme", store.Team{ID: "sales", Name: "Sales"}),
			tx.CreateTeam(ctx, "acme", store.Team{ID: "ops", Name: "Ops"}),
			tx.CreateRole(ctx, "acme", store.Role{ID: "r1", Name: "Uploader", Actions: []string{"a", "b"}}))
	})
	for name, c := range map[string]struct {
		want error
		do   func(context.Context, store.Tx) error
	}{
		"workspace twice": {store.ErrExists, func(ctx context.Context, tx store.Tx) error {
			return tx.CreateWorkspace(ctx, "acme", "Again", "ann")
		}},
		"member twice": {store.ErrExists, func(ctx context.Context, tx store.Tx) error {
			return tx.AddMember(ctx, "acme", "ann", "viewer", "")
		}},
		"unknown person": {store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
			return tx.AddMember(ctx, "acme", "nobody", "viewer", "")
		}},
		"role of a stranger": {store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
			return tx.SetMemberRole(ctx, "acme", "nobody", "viewer")
		}},
		"team name taken": {store.ErrExists, func(ctx context.Context, tx store.Tx) error {
			return tx.CreateTeam(ctx, "acme", store.Team{ID: "s2", Name: "SALES"})
		}},
		"rename to a taken name": {store.ErrExists, func(ctx context.Context, tx store.Tx) error {
			return tx.UpdateTeam(ctx, "acme", store.Team{ID: "ops", Name: "sales"})
		}},
		"team not there": {store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
			return tx.UpdateTeam(ctx, "acme", store.Team{ID: "none", Name: "None"})
		}},
		"delete no team": {store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
			return tx.DeleteTeam(ctx, "acme", "none")
		}},
		"stranger in a team": {store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
			return tx.AddToTeam(ctx, "acme", "sales", []string{"nobody"})
		}},
		"role name taken": {store.ErrExists, func(ctx context.Context, tx store.Tx) error {
			return tx.CreateRole(ctx, "acme", store.Role{ID: "r2", Name: "uploader", Actions: []string{}})
		}},
		"update no role": {store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
			return tx.UpdateRole(ctx, "acme", store.Role{ID: "r9", Name: "Nine", Actions: []string{}})
		}},
		"delete no role": {store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
			return tx.DeleteRole(ctx, "acme", "r9")
		}},
		"grant to a thing": {store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
			_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "thing", SubjectID: "x",
				Role: "viewer"}})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) { fails(t, db, b, c.want, c.do) })
	}
}

// teams checks who is in a team, also after they leave the workspace.
func teams(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	b := store.Bind{Tenant: "acme"}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		return errors.Join(tx.UpsertUser(ctx, store.User{ID: "bob", Email: "bob@example.org", Name: "bob"}),
			tx.AddMember(ctx, "acme", "bob", "viewer", "ann"),
			tx.CreateTeam(ctx, "acme", store.Team{ID: "sales", Name: "Sales"}),
			tx.AddToTeam(ctx, "acme", "sales", nil),
			tx.AddToTeam(ctx, "acme", "sales", []string{"bob", "ann"}),
			tx.AddToTeam(ctx, "acme", "sales", []string{"bob"}))
	})
	in := func(want ...string) {
		t.Helper()
		In(t, db, b, func(ctx context.Context, tx store.Tx) error {
			ts, err := tx.Teams(ctx, "acme")
			if err != nil || len(ts) != 1 || !slices.Equal(ts[0].Members, want) {
				t.Errorf("teams %v, want members %v, err %v", ts, want, err)
			}
			return err
		})
	}
	in("ann", "bob")
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		ms, err := tx.Members(ctx, "acme")
		if len(ms) != 2 || ms[0].User.Name != "Ann" ||
			!slices.Equal(ms[1].Teams, []string{"sales"}) || ms[1].InvitedBy != "ann" {
			t.Errorf("members %v", ms)
		}
		id, err2 := tx.MemberByEmail(ctx, "acme", "ann@example.org")
		n, err3 := tx.CountMembers(ctx, "acme", "owner")
		if id != "ann" || n != 1 {
			t.Errorf("member by address %q, owners %d", id, n)
		}
		return errors.Join(err, err2, err3, tx.RemoveMember(ctx, "acme", "bob"))
	})
	in("ann")
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		return tx.RemoveFromTeam(ctx, "acme", "sales", []string{"ann", "nobody"})
	})
	in()
}

// wall checks a transaction bound to one tenant neither sees nor writes another's rows.
func wall(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	Workspace(t, db, "globex")
	In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		return errors.Join(tx.UpsertUser(ctx, store.User{ID: "bob", Email: "bob@example.org"}),
			tx.CreateTeam(ctx, "acme", store.Team{ID: "sales", Name: "Sales"}))
	})
	b := store.Bind{Tenant: "globex", User: "bob"}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		ts, err := tx.Teams(ctx, "acme")
		ms, err2 := tx.Members(ctx, "acme")
		ws, err4 := tx.MyWorkspaces(ctx, "bob")
		if len(ts)+len(ms)+len(ws) != 0 {
			t.Errorf("rows of another tenant: %v %v %v", ts, ms, ws)
		}
		if _, err := tx.WorkspaceByID(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another tenant's workspace: %v", err)
		}
		return errors.Join(err, err2, err4)
	})
	fails(t, db, b, store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
		return tx.RenameWorkspace(ctx, "acme", "Taken over")
	})
	fails(t, db, b, store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
		return tx.AddMember(ctx, "acme", "bob", "owner", "")
	})
	In(t, db, store.Bind{User: "ann"}, func(ctx context.Context, tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, "ann")
		if len(ws) != 2 || ws[0].Tenant != "acme" || ws[0].MyRole != "owner" {
			t.Errorf("own workspaces %v", ws)
		}
		if err := tx.Enter(ctx, "acme"); err != nil {
			return err
		}
		ts, err2 := tx.Teams(ctx, "acme")
		if len(ts) != 1 {
			t.Errorf("teams after entering: %v", ts)
		}
		return errors.Join(err, err2)
	})
}

// grants checks a scope has one grant per subject and how grants are counted and deleted.
func grants(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	db.Follow()
	b := store.Bind{Tenant: "acme"}
	g := store.Grant{Grant: access.Grant{SubjectKind: "user", SubjectID: "ann", Role: "viewer", Namespace: "default",
		Actions: []string{"one"}}}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		first, err := tx.PutGrant(ctx, "acme", g)
		g.Role, g.Actions = "editor", []string{"two"}
		second, err2 := tx.PutGrant(ctx, "acme", g)
		whole, err3 := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "user", SubjectID: "ann",
			Role: "owner", Actions: []string{"three"}}})
		if first.ID == "" || first.ID != second.ID || whole.ID == first.ID {
			t.Errorf("ids %q %q %q", first.ID, second.ID, whole.ID)
		}
		use, err4 := tx.RoleUsage(ctx, "acme")
		if use["viewer"] != 0 || use["editor"] != 1 || use["owner"] != 1 {
			t.Errorf("usage %v", use)
		}
		if err := errors.Join(err, err2, err3, err4, tx.DeleteNamespaceGrant(ctx, "acme", first.ID)); err != nil {
			return err
		}
		_, err = tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "team", SubjectID: "x",
			Role: "viewer", Namespace: "calls"}})
		mine, err2 := tx.GrantsOf(ctx, "acme", []string{"ann", "nobody"})
		both, err3 := tx.GrantsOf(ctx, "acme", []string{"ann", "x"})
		if len(mine) != 1 || mine[0].SubjectID != "ann" || len(both) != 2 {
			t.Errorf("of ann %v, with the team %v", mine, both)
		}
		if err := errors.Join(err, err2, err3, tx.DeleteGrantsOf(ctx, "acme", "team", "x")); err != nil {
			return err
		}
		if ok, _ := tx.Synced(ctx, "acme"); ok {
			t.Error("synced with changes waiting")
		}
		g = whole
		return nil
	})
	fails(t, db, b, store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
		return tx.DeleteNamespaceGrant(ctx, "acme", g.ID)
	})
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		err := tx.DeleteGrantsOf(ctx, "acme", "user", "ann")
		gs, err2 := tx.Grants(ctx, "acme")
		if len(gs) != 0 {
			t.Errorf("left %v", gs)
		}
		return errors.Join(err, err2)
	})
}

// invites checks who sees an invite, that an address has one pending, and how one runs out.
func invites(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	b, eve := store.Bind{Tenant: "acme"}, "eve@example.org"
	add := func(id string, left time.Duration) func(context.Context, store.Tx) error {
		return func(ctx context.Context, tx store.Tx) error {
			return tx.InsertInvite(ctx, store.Invite{Tenant: "acme", ID: id, Email: eve, Role: "viewer",
				InvitedBy: "ann", Grants: []store.NamespaceGrant{{Namespace: "default", Role: "editor"}},
				CreatedAt: time.Now(), ExpiresAt: time.Now().Add(left)})
		}
	}
	In(t, db, b, add("i1", -time.Minute))
	fails(t, db, b, store.ErrExists, add("i2", time.Hour))
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		in, err := tx.InviteByID(ctx, "acme", "i1")
		if in.State != "expired" || in.WorkspaceName != "The acme" || len(in.Grants) != 1 {
			t.Errorf("ran out: %v", in)
		}
		return errors.Join(err, tx.ExpirePending(ctx, "acme", eve), add("i2", time.Hour)(ctx, tx))
	})
	seen := func(b store.Bind, want int) {
		t.Helper()
		In(t, db, b, func(ctx context.Context, tx store.Tx) error {
			ins, err := tx.InboxInvites(ctx, eve)
			if len(ins) != want {
				t.Errorf("%v sees %d invites, want %d", b, len(ins), want)
			}
			return err
		})
	}
	seen(store.Bind{User: "eve", Email: eve}, 2)
	seen(store.Bind{User: "bob", Email: "bob@example.org"}, 0)
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		use, err := tx.RoleUsage(ctx, "acme")
		if use["viewer"] != 1 || use["editor"] != 1 {
			t.Errorf("usage %v", use)
		}
		err2 := tx.DecideInvite(ctx, "acme", "i2", "revoked", "ann")
		ins, err3 := tx.SentInvites(ctx, "acme")
		if len(ins) != 2 || ins[0].ID != "i2" || ins[0].State != "revoked" ||
			ins[0].DecidedAt == nil || ins[0].DecidedBy != "ann" {
			t.Errorf("sent %v", ins)
		}
		return errors.Join(err, err2, err3)
	})
	fails(t, db, b, store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.InviteByID(ctx, "acme", "none")
		return err
	})
}

// audit checks the log is paged from the newest and filtered.
func audit(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		for _, a := range []string{"team.created", "role.created", "team.deleted"} {
			if err := tx.Audit(ctx, "acme", store.AuditEvent{ActorID: "ann", Action: a}); err != nil {
				return err
			}
		}
		page, err := tx.AuditPage(ctx, "acme", 0, 2, "", "")
		if len(page) != 2 || page[0].Action != "team.deleted" || string(page[0].Details) != "{}" {
			t.Fatalf("first page %v, err %v", page, err)
		}
		rest, err := tx.AuditPage(ctx, "acme", page[1].ID, 2, "", "")
		ts, err2 := tx.AuditPage(ctx, "acme", 0, 9, "team.", "ann")
		none, err3 := tx.AuditPage(ctx, "acme", 0, 9, "", "bob")
		if len(rest) != 1 || rest[0].Action != "team.created" || len(ts) != 2 || len(none) != 0 {
			t.Errorf("rest %v, teams %v, of bob %v", rest, ts, none)
		}
		return errors.Join(err, err2, err3)
	})
}

// pass takes the changes that are due, gives each to fn and must find want of them.
func pass(t *testing.T, db store.Store, want int, fn func(context.Context, store.Outbox, store.Change) error) {
	t.Helper()
	ctx, n := context.Background(), 0
	err := db.Outbox(ctx, func(o store.Outbox) error {
		cs, err := o.Due(ctx, 20)
		n = len(cs)
		for _, c := range cs {
			err = errors.Join(err, fn(ctx, o, c))
		}
		return err
	})
	if err != nil || n != want {
		t.Fatalf("%d due, want %d, err %v", n, want, err)
	}
}

// waits checks how many changes are in the outbox.
func waits(t *testing.T, db store.Store, want int) {
	t.Helper()
	if n, age, err := db.Waiting(context.Background()); n != want || age < 0 || err != nil {
		t.Fatalf("%d waiting for %f s, want %d, err %v", n, age, want, err)
	}
}

// outbox checks only the newest change of a grant is due and what applying and failing leave behind.
func outbox(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	b := store.Bind{Tenant: "acme"}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "team", SubjectID: "x",
			Role: "owner"}})
		return err
	})
	waits(t, db, 0)
	db.Follow()
	var id string
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		g := store.Grant{Grant: access.Grant{SubjectKind: "user", SubjectID: "ann", Role: "owner",
			Actions: []string{"old"}}}
		_, err := tx.PutGrant(ctx, "acme", g)
		g.Actions = []string{"new"}
		saved, err2 := tx.PutGrant(ctx, "acme", g)
		id = saved.ID
		return errors.Join(err, err2)
	})
	waits(t, db, 2)
	pass(t, db, 1, func(ctx context.Context, o store.Outbox, c store.Change) error {
		if c.Grant.ID != id || c.Op != "put" || !slices.Equal(c.Grant.Actions, []string{"new"}) || c.Tenant != "acme" {
			t.Errorf("due %v", c)
		}
		return o.Applied(ctx, c, "p1")
	})
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		if ok, err := tx.Synced(ctx, "acme"); ok || err != nil {
			t.Errorf("synced %v with a grant from before, err %v", ok, err)
		}
		return tx.DeleteGrantsOf(ctx, "acme", "team", "x")
	})
	pass(t, db, 1, func(ctx context.Context, o store.Outbox, c store.Change) error { return o.Applied(ctx, c, "") })
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		if ok, err := tx.Synced(ctx, "acme"); !ok || err != nil {
			t.Errorf("synced %v, err %v", ok, err)
		}
		return tx.DeleteGrantsOf(ctx, "acme", "user", "ann")
	})
	fail := func(ctx context.Context, o store.Outbox, c store.Change) error {
		if p, err := o.FollowedAs(ctx, "acme", id); p != "p1" || c.Op != "delete" || err != nil {
			t.Errorf("followed as %q of %v, err %v", p, c, err)
		}
		return o.Failed(ctx, c, time.Hour, "throttled")
	}
	pass(t, db, 1, fail)
	pass(t, db, 0, fail)
	waits(t, db, 1)
}

// logins checks people are found by login and by address, and that a login can move.
func logins(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	In(t, db, store.Bind{}, func(ctx context.Context, tx store.Tx) error {
		err := errors.Join(tx.UpsertUser(ctx, store.User{ID: "bot", Email: "ann@example.org", Kind: store.Agent}),
			tx.UpsertUser(ctx, store.User{ID: "bob", Email: "bob@example.org", Verified: true}),
			tx.PutLogin(ctx, store.Login{Provider: "corp", Subject: "7", User: "ann", Email: "a@corp.example",
				Groups: []string{"ops"}}))
		l, err2 := tx.LoginOf(ctx, "corp", "7")
		if l.User != "ann" || !slices.Equal(l.Groups, []string{"ops"}) || l.LastSeen.IsZero() {
			t.Errorf("login %v", l)
		}
		if _, err := tx.LoginOf(ctx, "other", "7"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another provider's login: %v", err)
		}
		ps, err3 := tx.PeopleByEmail(ctx, "ann@example.org")
		if len(ps) != 1 || ps[0].ID != "ann" || ps[0].Verified || ps[0].Kind != store.Person {
			t.Errorf("by address %v", ps)
		}
		none, err4 := tx.PeopleByEmail(ctx, "")
		l.User, l.Groups = "bob", nil
		err5 := tx.PutLogin(ctx, l)
		ls, err6 := tx.Logins(ctx, []string{"ann", "bob"})
		if len(none) != 0 || len(ls) != 1 || ls[0].User != "bob" || ls[0].Groups != nil {
			t.Errorf("nobody %v, logins %v", none, ls)
		}
		return errors.Join(err, err2, err3, err4, err5, err6)
	})
	fails(t, db, store.Bind{}, store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
		return tx.PutLogin(ctx, store.Login{Provider: "corp", Subject: "8", User: "nobody"})
	})
}

// passwords checks that a person has one username, and that nobody else can take it.
func passwords(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	In(t, db, store.Bind{}, func(ctx context.Context, tx store.Tx) error {
		err := errors.Join(tx.UpsertUser(ctx, store.User{ID: "bob"}),
			tx.PutPassword(ctx, store.Password{User: "ann", Username: "ann", Hash: "h1", Standard: true}),
			tx.PutPassword(ctx, store.Password{User: "bob", Username: "bob", Hash: "h2"}),
			tx.PutPassword(ctx, store.Password{User: "ann", Username: "anna", Hash: "h3"}))
		if _, err := tx.PasswordOf(ctx, "ann"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the username she had: %v", err)
		}
		p, err2 := tx.PasswordOf(ctx, "anna")
		if p.User != "ann" || p.Hash != "h3" || p.Standard || p.ChangedAt.IsZero() {
			t.Errorf("password %v", p)
		}
		ps, err3 := tx.Passwords(ctx, []string{"bob", "ann", "nobody"})
		if len(ps) != 2 || ps[0].Username != "anna" || ps[1].Username != "bob" {
			t.Errorf("passwords %v", ps)
		}
		return errors.Join(err, err2, err3)
	})
	In(t, db, store.Bind{}, func(ctx context.Context, tx store.Tx) error {
		err := errors.Join(tx.DeletePassword(ctx, "ann"), tx.DeletePassword(ctx, "nobody"),
			tx.PutPassword(ctx, store.Password{User: "bob", Username: "anna", Hash: "h2"}))
		if ps, _ := tx.Passwords(ctx, []string{"ann"}); len(ps) != 0 {
			t.Errorf("a deleted password: %v", ps)
		}
		return errors.Join(err, tx.PutPassword(ctx, store.Password{User: "bob", Username: "bob", Hash: "h2"}),
			tx.PutPassword(ctx, store.Password{User: "ann", Username: "anna", Hash: "h3"}))
	})
	for want, p := range map[error]store.Password{store.ErrExists: {User: "bob", Username: "anna"},
		store.ErrNotAllowed: {User: "nobody", Username: "carl"}} {
		fails(t, db, store.Bind{}, want, func(ctx context.Context, tx store.Tx) error { return tx.PutPassword(ctx, p) })
	}
	fails(t, db, store.Bind{}, store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
		return tx.PutPassword(ctx, store.Password{User: "ann", Username: "Ann"})
	})
}

// readsTokens checks which of the tokens k1, k2 and k3 somebody reads.
func readsTokens(t *testing.T, db store.Store, b store.Bind, want []string) {
	t.Helper()
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		var got []string
		for _, id := range []string{"k1", "k2", "k3"} {
			if k, err := tx.TokenByID(ctx, id); err == nil {
				got = append(got, k.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%v reads %v, want %v", b, got, want)
		}
		return nil
	})
}

// tokens checks who reads which token.
func tokens(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	Workspace(t, db, "globex")
	soon := time.Now().Add(time.Hour)
	for _, k := range []store.Token{{ID: "k1", Tenant: "acme", User: "ann", Hash: "h1", ExpiresAt: &soon},
		{ID: "k2", Tenant: "globex", User: "ann", Hash: "h2"}, {ID: "k3", User: "ann", Hash: "h3"}} {
		In(t, db, store.Bind{Tenant: k.Tenant, User: "ann"}, func(ctx context.Context, tx store.Tx) error {
			return tx.InsertToken(ctx, k)
		})
	}
	reads := func(b store.Bind, want ...string) {
		t.Helper()
		readsTokens(t, db, b, want)
	}
	In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		err := errors.Join(tx.UpsertUser(ctx, store.User{ID: "bob"}),
			tx.InsertToken(ctx, store.Token{ID: "k5", Tenant: "acme", User: "bob", Hash: "h5", CreatedBy: "ann"}),
			tx.InsertToken(ctx, store.Token{ID: "k6", Tenant: "acme", User: "ann", Hash: "h6", CreatedBy: "ann"}))
		ks, err2 := tx.TokensMadeFor(ctx, "acme", "ann")
		if len(ks) != 1 || ks[0].ID != "k5" {
			t.Errorf("ann made for others %v", ks)
		}
		return errors.Join(err, err2)
	})
	In(t, db, store.Bind{}, func(ctx context.Context, tx store.Tx) error {
		err := tx.Act(ctx, "ann")
		ks, err2 := tx.Tokens(ctx, "globex", "ann")
		if len(ks) != 1 || ks[0].ID != "k2" {
			t.Errorf("acting for ann reads %v", ks)
		}
		return errors.Join(err, err2)
	})
	reads(store.Bind{})
	reads(store.Bind{Tenant: "acme"}, "k1")
	reads(store.Bind{Token: "k3"}, "k3")
	reads(store.Bind{User: "ann"}, "k1", "k2", "k3")
	fails(t, db, store.Bind{Tenant: "acme"}, store.ErrNotAllowed, func(ctx context.Context, tx store.Tx) error {
		return tx.InsertToken(ctx, store.Token{ID: "k4", Tenant: "globex", User: "ann"})
	})
	fails(t, db, store.Bind{Tenant: "acme"}, store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
		return tx.DeleteToken(ctx, "k2")
	})
	In(t, db, store.Bind{Token: "k1"}, func(ctx context.Context, tx store.Tx) error {
		err := tx.UseToken(ctx, "k1")
		k, err2 := tx.TokenByID(ctx, "k1")
		if k.UsedAt == nil || k.ExpiresAt == nil || k.Hash != "h1" || k.User != "ann" {
			t.Errorf("token %v", k)
		}
		return errors.Join(err, err2)
	})
	In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		return errors.Join(tx.DeleteTokensOf(ctx, "acme", "ann"), tx.DeleteTokensOf(ctx, "globex", "ann"))
	})
	reads(store.Bind{User: "ann"}, "k2", "k3")
	In(t, db, store.Bind{User: "ann"}, func(ctx context.Context, tx store.Tx) error {
		ks, err := tx.Tokens(ctx, "", "ann")
		if len(ks) != 1 || ks[0].ID != "k3" {
			t.Errorf("tokens for everywhere %v", ks)
		}
		return errors.Join(err, tx.DeleteToken(ctx, "k3"))
	})
	reads(store.Bind{User: "ann"}, "k2")
}

// handles checks a name belongs to one person for good.
func handles(t *testing.T, db store.Store) {
	Workspace(t, db, "acme")
	In(t, db, store.Bind{Tenant: "acme"}, func(ctx context.Context, tx store.Tx) error {
		take := func(user, name string, want bool) {
			t.Helper()
			if ok, err := tx.TakeHandle(ctx, "acme", user, name); ok != want || err != nil {
				t.Errorf("%s takes %q: %v, err %v", user, name, ok, err)
			}
		}
		take("ann", "Ann", true)
		take("ann", "ann", true)
		take("bob", "ANN", false)
		take("ann", "Annie", false)
		take("bob", "Bob", true)
		ms, err := tx.Members(ctx, "acme")
		if len(ms) != 1 || ms[0].Handle != "Ann" {
			t.Errorf("members %v", ms)
		}
		who, err2 := tx.HandleOwner(ctx, "acme", "aNN")
		name, err3 := tx.Handle(ctx, "acme", "bob")
		none, err4 := tx.Handle(ctx, "acme", "eve")
		if who != "ann" || name != "Bob" || none != "" {
			t.Errorf("owner %q, name %q, none %q", who, name, none)
		}
		err5 := tx.RemoveMember(ctx, "acme", "ann")
		take("bob", "Ann", false)
		take("eve", "Ann", false)
		return errors.Join(err, err2, err3, err4, err5)
	})
}

// end checks a workspace can be paused, and that deleting it leaves nothing of it and all of the others.
func end(t *testing.T, db store.Store) {
	db.Follow()
	Workspace(t, db, "acme")
	Workspace(t, db, "globex")
	b := store.Bind{Tenant: "acme"}
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		_, err := tx.PutGrant(ctx, "acme", store.Grant{Grant: access.Grant{SubjectKind: "user", SubjectID: "ann",
			Role: "owner"}})
		_, err2 := tx.TakeHandle(ctx, "acme", "ann", "Ann")
		return errors.Join(err, err2, tx.SetWorkspaceState(ctx, "acme", store.Paused),
			tx.CreateTeam(ctx, "acme", store.Team{ID: "ops", Name: "Ops", Group: "corp:ops"}),
			tx.InsertToken(ctx, store.Token{ID: "k1", Tenant: "acme", User: "ann"}),
			tx.Audit(ctx, "acme", store.AuditEvent{ActorID: "ann", Action: "a"}))
	})
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, "acme")
		ts, err2 := tx.Teams(ctx, "acme")
		if w.State != store.Paused || len(ts) != 1 || ts[0].Group != "corp:ops" {
			t.Errorf("workspace %v, teams %v", w, ts)
		}
		return errors.Join(err, err2, tx.DeleteWorkspace(ctx, "acme"))
	})
	fails(t, db, b, store.ErrNotFound, func(ctx context.Context, tx store.Tx) error {
		return tx.DeleteWorkspace(ctx, "acme")
	})
	waits(t, db, 2)
	In(t, db, store.Bind{User: "ann"}, func(ctx context.Context, tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, "ann")
		if _, err := tx.TokenByID(ctx, "k1"); len(ws) != 1 || ws[0].State != store.Active || !errors.Is(err,
			store.ErrNotFound) {
			t.Errorf("workspaces %v, token %v", ws, err)
		}
		return errors.Join(err, tx.Enter(ctx, "acme"), tx.CreateWorkspace(ctx, "acme", "Again", "ann"))
	})
	In(t, db, b, func(ctx context.Context, tx store.Tx) error {
		gs, err := tx.Grants(ctx, "acme")
		ts, err2 := tx.Teams(ctx, "acme")
		evs, err3 := tx.AuditPage(ctx, "acme", 0, 9, "", "")
		who, err4 := tx.HandleOwner(ctx, "acme", "ann")
		if len(gs)+len(ts)+len(evs) != 0 || who != "" {
			t.Errorf("left behind: %v %v %v %q", gs, ts, evs, who)
		}
		return errors.Join(err, err2, err3, err4)
	})
}
