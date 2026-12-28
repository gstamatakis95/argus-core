// Roles, grants, invites and the audit log.

package mem

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Roles lists a workspace's custom roles.
func (t *tx) Roles(_ context.Context, tenant string) ([]store.Role, error) {
	return list(t, t.roles, tenant, func(r store.Role) string { return strings.ToLower(r.Name) }), nil
}

// roleName is a role's name.
func roleName(r store.Role) string { return r.Name }

// CreateRole stores a new custom role.
func (t *tx) CreateRole(_ context.Context, tenant string, r store.Role) error {
	if err := t.writable(tenant); err != nil {
		return err
	}
	k := key{tenant, r.ID}
	if _, ok := t.roles[k]; ok || taken(t.roles, k, r.Name, roleName) {
		return store.ErrExists
	}
	r.Actions = slices.Clone(r.Actions)
	t.roles[k] = r
	return nil
}

// UpdateRole changes a custom role.
func (t *tx) UpdateRole(_ context.Context, tenant string, r store.Role) error {
	k := key{tenant, r.ID}
	if t.mine(tenant) && taken(t.roles, k, r.Name, roleName) {
		return store.ErrExists
	}
	r.Actions = slices.Clone(r.Actions)
	return change(t, t.roles, k, func(store.Role) store.Role { return r })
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
func (t *tx) Grants(_ context.Context, tenant string) ([]store.Grant, error) {
	rows := list(t, t.grants, tenant, func(g grantRow) string {
		return g.Namespace + "\x00" + g.SubjectKind + "\x00" + g.SubjectID
	})
	var out []store.Grant
	for _, g := range rows {
		out = append(out, g.Grant)
	}
	return out, nil
}

// GrantsOf are those of some people and teams.
func (t *tx) GrantsOf(ctx context.Context, tenant string, subjects []string) ([]store.Grant, error) {
	all, err := t.Grants(ctx, tenant)
	return slices.DeleteFunc(all, func(g store.Grant) bool { return !slices.Contains(subjects, g.SubjectID) }), err
}

// PutGrant creates or replaces the grant of a subject on a scope and queues the change.
func (t *tx) PutGrant(_ context.Context, tenant string, g store.Grant) (store.Grant, error) {
	if err := t.writable(tenant); err != nil {
		return g, err
	}
	if g.SubjectKind != access.SubjectUser && g.SubjectKind != access.SubjectTeam {
		return g, store.ErrNotAllowed
	}
	if g.ID == "" {
		g.ID = store.NewID()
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
		Change: store.Change{ID: t.next(), Tenant: tenant, Op: op, Grant: g}})
}

// deleteGrants deletes the grants which picks, queues their removal and counts them.
func (t *tx) deleteGrants(tenant string, which func(store.Grant) bool) int {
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
	if t.deleteGrants(tenant, func(g store.Grant) bool { return g.ID == id && g.Namespace != "" }) == 0 {
		return store.ErrNotFound
	}
	return nil
}

// DeleteGrantsOf deletes every grant of a person or a team.
func (t *tx) DeleteGrantsOf(_ context.Context, tenant, kind, subject string) error {
	t.deleteGrants(tenant, func(g store.Grant) bool { return g.SubjectKind == kind && g.SubjectID == subject })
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
func (t *tx) readInvites(keep func(store.Invite) bool) []store.Invite {
	var out []store.Invite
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
	slices.SortFunc(out, func(a, b store.Invite) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out[:min(len(out), 500)]
}

// SentInvites lists a workspace's invites.
func (t *tx) SentInvites(_ context.Context, tenant string) ([]store.Invite, error) {
	return t.readInvites(func(in store.Invite) bool { return in.Tenant == tenant }), nil
}

// InboxInvites lists the invites to an address over every workspace.
func (t *tx) InboxInvites(_ context.Context, email string) ([]store.Invite, error) {
	return t.readInvites(func(in store.Invite) bool { return in.Email == email }), nil
}

// InviteByID reads one invite.
func (t *tx) InviteByID(_ context.Context, tenant, id string) (store.Invite, error) {
	got := t.readInvites(func(in store.Invite) bool { return in.Tenant == tenant && in.ID == id })
	if len(got) == 0 {
		return store.Invite{}, store.ErrNotFound
	}
	return got[0], nil
}

// InsertInvite stores a pending invite.
func (t *tx) InsertInvite(_ context.Context, in store.Invite) error {
	if err := t.writable(in.Tenant); err != nil {
		return err
	}
	if in.Email != strings.ToLower(in.Email) {
		return store.ErrNotAllowed
	}
	for k, o := range t.invites {
		if k.tenant == in.Tenant && (k.id == in.ID || (o.Email == in.Email && o.State == "pending")) {
			return store.ErrExists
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
	return change(t, t.invites, key{tenant, id}, func(in store.Invite) store.Invite {
		in.State, in.DecidedAt, in.DecidedBy = state, &now, by
		return in
	})
}

// Audit appends one event.
func (t *tx) Audit(_ context.Context, tenant string, e store.AuditEvent) error {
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
	[]store.AuditEvent, error) {
	var out []store.AuditEvent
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
