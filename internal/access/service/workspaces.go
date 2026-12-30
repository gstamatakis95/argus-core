// Me, workspaces and the role helpers every other call uses.

package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// keyRe is the shape of tenant and namespace keys.
var keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// slug derives a key from a display name.
func slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
		} else if b.Len() > 0 && !dash {
			b.WriteByte('-')
		}
		dash = !ok
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// roleActions returns a role's actions, built-in or custom.
func roleActions(ctx context.Context, tx store.Tx, tenant, role string) ([]string, string, error) {
	if b, ok := policy.Builtin(role); ok {
		return b.Actions, b.Name, nil
	}
	roles, err := tx.Roles(ctx, tenant)
	if err != nil {
		return nil, "", err
	}
	for _, r := range roles {
		if r.ID == role {
			return r.Actions, r.Name, nil
		}
	}
	return nil, "", invalid("there is no role %q", role)
}

// mayGive fails unless the caller holds every action of role on the scope, so nobody hands out more than they
// have, and only owners make owners.
func (s *Service) mayGive(ctx context.Context, tx store.Tx, c caller, tenant, ns, role string) ([]string, error) {
	actions, _, err := roleActions(ctx, tx, tenant, role)
	if err != nil {
		return nil, err
	}
	if role == policy.RoleOwner {
		if mine, err := isOwner(ctx, tx, c, tenant); err != nil || !mine {
			return nil, cmp.Or(err, denied("only an owner can make someone an owner"))
		}
	}
	scoped := policy.ScopedActions(actions, ns != "")
	have, err := s.allowed(ctx, tx, c, tenant, ns, scoped)
	if err != nil {
		return nil, err
	}
	for _, a := range scoped {
		if !have[a] {
			act, _ := access.ActionByID(a)
			return nil, denied("you cannot give a role with %q: you do not have it yourself", act.Label)
		}
	}
	return actions, nil
}

// isOwner tells whether the caller may do what only owners may.
func isOwner(ctx context.Context, tx store.Tx, c caller, tenant string) (bool, error) {
	if c.operator {
		return true, nil
	}
	role, _, err := tx.MembershipOf(ctx, tenant, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return role == policy.RoleOwner, err
}

// put stores the grant of a role with what the role allows on its scope.
func put(ctx context.Context, tx store.Tx, tenant, by string, g access.Grant, actions []string) (store.Grant, error) {
	g.Actions = policy.ScopedActions(actions, g.Namespace != "")
	return tx.PutGrant(ctx, tenant, store.Grant{Grant: g, CreatedBy: by})
}

// setWorkspaceRole makes role a person's workspace role: the member row and its grant on the workspace.
func setWorkspaceRole(ctx context.Context, tx store.Tx, tenant, user, role, by string, actions []string) error {
	err := tx.SetMemberRole(ctx, tenant, user, role)
	if err != nil {
		return err
	}
	_, err = put(ctx, tx, tenant, by, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user, Role: role},
		actions)
	return err
}

// addMember puts somebody in a workspace with a role, under a name of their own.
func addMember(ctx context.Context, tx store.Tx, tenant string, u store.User, role, by string, actions []string) error {
	if err := tx.AddMember(ctx, tenant, u.ID, role, by); err != nil {
		return err
	}
	if err := takeHandle(ctx, tx, tenant, u); err != nil {
		return err
	}
	return setWorkspaceRole(ctx, tx, tenant, u.ID, role, by, actions)
}

// takeHandle gives somebody who has none the name they go by in a workspace: their address when it is verified, else
// the name they were given, with a number when it is taken. The operator gets one when they are named.
func takeHandle(ctx context.Context, tx store.Tx, tenant string, u store.User) error {
	had, err := tx.Handle(ctx, tenant, u.ID)
	if err != nil || had != "" || u.ID == operatorID {
		return err
	}
	base := cmp.Or(u.Name, u.Email, u.ID)
	if u.Verified && u.Email != "" {
		base = strings.ToLower(u.Email)
	}
	name := base
	for n := 2; n < 100; n++ {
		if ok, err := tx.TakeHandle(ctx, tenant, u.ID, name); err != nil || ok {
			return err
		}
		name = fmt.Sprintf("%s %d", base, n)
	}
	_, err = tx.TakeHandle(ctx, tenant, u.ID, base+" "+u.ID)
	return err
}

// Me returns the caller, their workspaces with what they may do in each, and their pending invites.
func (s *Service) Me(ctx context.Context, req *connect.Request[accessv1.MeRequest]) (
	*connect.Response[accessv1.MeResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if err := s.bootstrap(ctx, c); err != nil {
		return nil, s.internal(err)
	}
	out := &accessv1.MeResponse{User: &accessv1.User{Id: c.ID, Email: c.Email, Name: c.Name, Picture: c.Picture,
		Kind: c.kind()}, Invites: len(s.Providers) > 0, Open: c.operator || c.declared}
	if out.Passwords = s.Passwords; s.Passwords {
		p, err := s.passwordOf(ctx, c.ID)
		if err != nil {
			return nil, s.internal(err)
		}
		out.Username, out.StandardPassword = p.Username, p.Standard
	}
	err = s.tx(ctx, c, "", func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, c.ID)
		if err != nil {
			return err
		}
		if out.CanCreateWorkspace = s.mayCreate(c, ws); c.Tenant != "" {
			ws = slices.DeleteFunc(ws, func(w store.Workspace) bool { return w.Tenant != c.Tenant })
		}
		for _, w := range ws {
			pw, err := s.workspaceOut(ctx, tx, c, w)
			if err != nil {
				return err
			}
			out.Workspaces = append(out.Workspaces, pw)
		}
		if !c.Verified {
			return nil
		}
		inbox, err := tx.InboxInvites(ctx, c.Email)
		for _, in := range inbox {
			if in.State == "pending" {
				out.PendingInvites++
			}
		}
		return err
	})
	return connect.NewResponse(out), s.internal(err)
}

// mayCreate tells whether the caller, who is in the workspaces ws, may make another.
func (s *Service) mayCreate(c caller, ws []store.Workspace) bool {
	if c.operator || c.Tenant != "" {
		return c.operator
	}
	return (c.Verified && matches(s.Cfg.Creators, c.Email)) || slices.ContainsFunc(ws, func(w store.Workspace) bool {
		return w.Tenant == scope.DefaultTenant && w.MyRole == policy.RoleOwner
	})
}

// WhoAmI is the name everything the caller does is recorded under. In a workspace it is their handle, which nobody else
// there ever gets. Elsewhere it is their address, unless nobody has verified it, since then it could be anybody's.
func (s *Service) WhoAmI(ctx context.Context, req *connect.Request[accessv1.WhoAmIRequest]) (
	*connect.Response[accessv1.WhoAmIResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, tenant := "", cmp.Or(req.Msg.GetTenant(), c.Tenant)
	if tenant != "" {
		err := s.tx(ctx, c, tenant, func(tx store.Tx) error {
			name, err = tx.Handle(ctx, tenant, c.ID)
			return err
		})
		if err != nil {
			return nil, s.internal(err)
		}
	}
	if name == "" && c.Verified {
		name = c.Email
	}
	if name == "" {
		return nil, denied("your address is not verified")
	}
	return connect.NewResponse(&accessv1.WhoAmIResponse{Name: name}), nil
}

// workspaceOut converts a workspace with the caller's workspace-level actions.
func (s *Service) workspaceOut(ctx context.Context, tx store.Tx, c caller, w store.Workspace) (
	*accessv1.Workspace, error) {
	if err := tx.Enter(ctx, w.Tenant); err != nil {
		return nil, err
	}
	members, err := tx.Members(ctx, w.Tenant)
	if err != nil {
		return nil, err
	}
	members = slices.DeleteFunc(members, func(m store.Member) bool { return isInvented(m.User.ID) })
	all := access.Catalogue()
	ids := make([]string, len(all))
	for i, a := range all {
		ids[i] = a.ID
	}
	have, err := s.allowed(ctx, tx, c, w.Tenant, "", ids)
	if err != nil {
		return nil, err
	}
	pw := &accessv1.Workspace{Id: w.Tenant, Name: w.Name, MyRole: w.MyRole, State: w.State,
		MemberCount: int32(len(members)),
		CreatedAt:   timestamppb.New(w.CreatedAt)}
	for _, id := range ids {
		if have[id] {
			pw.MyActions = append(pw.MyActions, id)
		}
	}
	return pw, nil
}

// bootstrap makes the default workspace, owned by a bootstrap owner, the first time one signs in. One that whoever runs
// the program made before, when nobody signed in, is theirs too, as long as it has no other owner.
func (s *Service) bootstrap(ctx context.Context, c caller) error {
	if !c.Verified || !matches(s.Cfg.BootstrapOwners, c.Email) {
		return nil
	}
	owns := false
	err := s.tx(ctx, c, scope.DefaultTenant, func(tx store.Tx) error {
		exists, err := tx.WorkspaceExists(ctx, scope.DefaultTenant)
		if err != nil {
			return err
		}
		if exists {
			owns, err = takeOver(ctx, tx, c)
			return err
		}
		owns = true
		return createWorkspace(ctx, tx, c, scope.DefaultTenant, "Default")
	})
	if err != nil || !owns {
		return err
	}
	return s.opened(ctx, c, scope.DefaultTenant)
}

// opened tells whoever wants to know that somebody has a new workspace, by the name they go by there.
func (s *Service) opened(ctx context.Context, c caller, tenant string) error {
	if s.Opened == nil {
		return nil
	}
	name := ""
	err := s.tx(ctx, c, tenant, func(tx store.Tx) error {
		var err error
		name, err = tx.Handle(ctx, tenant, c.ID)
		return err
	})
	if err == nil {
		s.Opened(ctx, tenant, name)
	}
	return err
}

// takeOver makes the caller an owner of the default workspace while only whoever runs the program owns it, and tells
// whether it did.
func takeOver(ctx context.Context, tx store.Tx, c caller) (bool, error) {
	members, err := tx.Members(ctx, scope.DefaultTenant)
	if err != nil || slices.ContainsFunc(members, func(m store.Member) bool {
		return m.User.ID == c.ID || m.Role == policy.RoleOwner && m.User.ID != operatorID
	}) {
		return false, err
	}
	owner, _ := policy.Builtin(policy.RoleOwner)
	if err := addMember(ctx, tx, scope.DefaultTenant, c.User, policy.RoleOwner, c.ID, owner.Actions); err != nil {
		return false, err
	}
	return true, tx.Audit(ctx, scope.DefaultTenant, store.AuditEvent{ActorID: c.ID, Action: "member.added",
		TargetKind: "user", TargetID: c.ID, Summary: "became an owner, as this deployment says"})
}

// createWorkspace makes a workspace with the caller as owner. Its default namespace is there from the start.
func createWorkspace(ctx context.Context, tx store.Tx, c caller, tenant, name string) error {
	if err := tx.CreateWorkspace(ctx, tenant, name, c.ID); err != nil {
		return err
	}
	owner, _ := policy.Builtin(policy.RoleOwner)
	if err := addMember(ctx, tx, tenant, c.User, policy.RoleOwner, c.ID, owner.Actions); err != nil {
		return err
	}
	return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "workspace.created",
		TargetKind: "workspace", TargetID: tenant, Summary: "created the workspace " + name})
}

// CreateWorkspace makes a workspace owned by the caller.
func (s *Service) CreateWorkspace(ctx context.Context, req *connect.Request[accessv1.CreateWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Msg.GetName())
	tenant := req.Msg.GetId()
	if tenant == "" {
		tenant = slug(name)
	}
	switch {
	case name == "" || len(name) > 80:
		return nil, invalid("a workspace needs a name of 1 to 80 characters")
	case !keyRe.MatchString(tenant):
		return nil, invalid("the workspace key must be lower-case letters, digits, - or _")
	}
	var out *accessv1.Workspace
	err = s.tx(ctx, c, tenant, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, c.ID)
		if err != nil || !s.mayCreate(c, ws) {
			return cmp.Or(err, denied("this account cannot create workspaces"))
		}
		if exists, err := tx.WorkspaceExists(ctx, tenant); err != nil || exists {
			return errors.Join(err, connect.NewError(connect.CodeAlreadyExists,
				errors.New("that workspace key is taken")))
		}
		if err := createWorkspace(ctx, tx, c, tenant, name); err != nil {
			return err
		}
		w, err := tx.WorkspaceByID(ctx, tenant)
		w.MyRole = policy.RoleOwner
		if err == nil {
			out, err = s.workspaceOut(ctx, tx, c, w)
		}
		return err
	})
	if err == nil {
		err = s.opened(ctx, c, tenant)
	}
	return connect.NewResponse(out), s.internal(err)
}

// mine reads the bound workspace as the caller sees it.
func (s *Service) mine(ctx context.Context, tx store.Tx, c caller, tenant string) (*accessv1.Workspace, error) {
	w, err := tx.WorkspaceByID(ctx, tenant)
	if err != nil {
		return nil, err
	}
	w.MyRole, _, err = tx.MembershipOf(ctx, tenant, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return s.workspaceOut(ctx, tx, c, w)
}

// RenameWorkspace changes a workspace's name.
func (s *Service) RenameWorkspace(ctx context.Context, req *connect.Request[accessv1.RenameWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Msg.GetName())
	if name == "" || len(name) > 80 {
		return nil, invalid("a workspace needs a name of 1 to 80 characters")
	}
	tenant := req.Msg.GetTenant()
	var out *accessv1.Workspace
	err = s.inTenant(ctx, c, tenant, access.SettingsManage, func(tx store.Tx) error {
		if err := tx.RenameWorkspace(ctx, tenant, name); err != nil {
			return err
		}
		if err := tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "workspace.renamed",
			TargetKind: "workspace", TargetID: tenant, Summary: "renamed the workspace to " + name}); err != nil {
			return err
		}
		out, err = s.mine(ctx, tx, c, tenant)
		return err
	})
	return connect.NewResponse(out), s.internal(err)
}
