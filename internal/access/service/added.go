// People and agents who are added by hand and get an access token, and the first owner of a new installation.

package service

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// newcomer checks who is to be added.
func newcomer(m *accessv1.AddMemberRequest) (store.User, error) {
	u := store.User{Name: strings.TrimSpace(m.GetName()), Kind: cmp.Or(m.GetKind(), store.Person)}
	switch {
	case u.Kind != store.Person && u.Kind != store.Agent:
		return u, invalid("a member is a person or an agent")
	case u.Name == "" || len(u.Name) > 80:
		return u, invalid("a member needs a name of 1 to 80 characters")
	case u.Kind == store.Agent && m.GetEmail() != "":
		return u, invalid("an agent has no address")
	case u.Kind == store.Agent && m.GetRole() == policy.RoleOwner:
		return u, invalid("an agent cannot own a workspace")
	}
	var err error
	if m.GetEmail() != "" {
		u.Email, err = address(m.GetEmail())
	}
	u.ID = u.Kind[:1] + store.NewID()
	return u, err
}

// account is the username and password somebody is added with, without a username when they get a token.
func (s *Service) account(c caller, m *accessv1.AddMemberRequest, u store.User) (store.Password, error) {
	p := store.Password{User: u.ID, Username: usernameOf(m.GetUsername()),
		Standard: m.GetPassword() == StandardPassword}
	switch {
	case p.Username == "" && m.GetPassword() == "":
		return p, nil
	case !s.Passwords:
		return p, errNoPasswords
	case u.Kind == store.Agent:
		return p, invalid("an agent gets an access token and no password")
	case c.Expires != nil:
		return p, denied("an access token that ends cannot give somebody a password, which does not")
	}
	if err := checkNew(p.Username, m.GetPassword()); err != nil {
		return p, err
	}
	var err error
	p.Hash, err = hashPassword(m.GetPassword())
	return p, err
}

// AddMember adds somebody with a role, teams and namespace roles, and with a password or else a first access token,
// which it returns.
func (s *Service) AddMember(ctx context.Context, req *connect.Request[accessv1.AddMemberRequest]) (
	*connect.Response[accessv1.AddMemberResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	u, err := newcomer(m)
	if err != nil {
		return nil, err
	}
	until, err := expiry(c, m.GetTokenExpiresInDays())
	if err != nil {
		return nil, err
	}
	p, err := s.account(c, m, u)
	if err != nil {
		return nil, err
	}
	in := store.Invite{Tenant: m.GetTenant(), Email: u.Email, Role: m.GetRole(), Teams: m.GetTeamIds(), InvitedBy: c.ID}
	for _, g := range m.GetGrants() {
		in.Grants = append(in.Grants, store.NamespaceGrant{Namespace: g.GetNamespace(), Role: g.GetRole()})
	}
	out := &accessv1.AddMemberResponse{}
	err = s.inTenant(ctx, c, in.Tenant, access.MembersManage, func(tx store.Tx) error {
		if err := s.nameIsFree(ctx, tx, in.Tenant, u.Name); err != nil {
			return err
		}
		if err := s.checkInvite(ctx, tx, c, &in); err != nil {
			return err
		}
		if err := errors.Join(tx.UpsertUser(ctx, u), s.enroll(ctx, tx, in, u)); err != nil {
			return err
		}
		out.Token, err = letIn(ctx, tx, p, store.Token{Tenant: in.Tenant, User: u.ID, Name: "First token",
			CreatedBy: c.ID, ExpiresAt: until})
		if err != nil {
			return err
		}
		err = tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "member.added", TargetKind: "user",
			TargetID: u.ID, Summary: "added the " + u.Kind + " " + u.Name + " as " + in.RoleName,
			Details: details(map[string]any{"kind": u.Kind, "role": in.Role, "teams": in.Teams, "grants": in.Grants})})
		if err != nil {
			return err
		}
		out.Member, err = findMember(ctx, tx, in.Tenant, u.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// letIn gives somebody new their password, or else a token, which it returns.
func letIn(ctx context.Context, tx store.Tx, p store.Password, k store.Token) (string, error) {
	if p.Username != "" {
		return "", putNew(ctx, tx, p)
	}
	_, raw, err := newToken(ctx, tx, k)
	return raw, err
}

// nameIsFree refuses a name that somebody here has or had, since what they did is recorded under it.
func (s *Service) nameIsFree(ctx context.Context, tx store.Tx, tenant, name string) error {
	who, err := tx.HandleOwner(ctx, tenant, name)
	if err != nil || who == "" {
		return err
	}
	return connect.NewError(connect.CodeAlreadyExists, errString("“"+name+"” is or was the name of somebody else here"))
}

// FirstOwner gives whoever runs the program an access token as an owner of the default workspace, and a name the first
// time. It is how the first person gets in where everybody signs in, and how one gets back in who lost their token.
func (s *Service) FirstOwner(ctx context.Context, name string) (string, error) {
	c, err := s.theOperator(ctx)
	if err != nil {
		return "", err
	}
	var raw string
	err = s.tx(ctx, c, scope.DefaultTenant, func(tx store.Tx) error {
		if c.Name = cmp.Or(strings.TrimSpace(name), c.Name); c.Name != "" {
			if err := tx.UpsertUser(ctx, c.User); err != nil {
				return err
			}
		}
		if err := s.owns(ctx, tx, c); err != nil {
			return err
		}
		if had, err := tx.Handle(ctx, scope.DefaultTenant, c.ID); err != nil {
			return err
		} else if had == "" {
			ok, err := tx.TakeHandle(ctx, scope.DefaultTenant, c.ID, c.Name)
			if err != nil || !ok {
				return cmp.Or[error](err, errString("“"+c.Name+"” is the name of somebody else, choose another"))
			}
		}
		_, raw, err = newToken(ctx, tx, store.Token{User: c.ID, Name: "argus access init", CreatedBy: c.ID})
		if err != nil {
			return err
		}
		return tx.Audit(ctx, scope.DefaultTenant, store.AuditEvent{ActorID: c.ID, Action: "token.created",
			TargetKind: "user", TargetID: c.ID, Summary: "made an owner's token on the command line"})
	})
	return raw, err
}

// owns makes the operator an owner of the default workspace again when they no longer are.
func (s *Service) owns(ctx context.Context, tx store.Tx, c caller) error {
	owner, _ := policy.Builtin(policy.RoleOwner)
	role, _, err := tx.MembershipOf(ctx, scope.DefaultTenant, c.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return addMember(ctx, tx, scope.DefaultTenant, c.User, owner.ID, c.ID, owner.Actions)
	case err != nil || role == owner.ID:
		return err
	}
	return setWorkspaceRole(ctx, tx, scope.DefaultTenant, c.ID, owner.ID, c.ID, owner.Actions)
}
