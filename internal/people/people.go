// Package people implements argus.access.v1.AccessService: who calls, the workspaces they are in, the people, agents,
// teams, roles and grants of a workspace, invites, access tokens, the audit log, and Check. Every change and its audit
// event are one transaction, and every call is decided by the engine that Check asks too.
package people

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1/accessv1connect"
	refusal "github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Config holds what a deployment decides about the service. BootstrapOwners own the default workspace, made when the
// first of them signs in. Creators may make workspaces, besides the owners of the default one. Both are addresses,
// "@domain" entries or "*". ServiceToken lets a program check for anybody. TrustEmail names the identity providers
// whose verified addresses say who an existing person is.
type Config struct {
	BootstrapOwners []string
	Creators        []string
	ServiceToken    string
	TrustEmail      []string
}

// Namespaces is the list of a tenant's namespaces, which belongs to another domain.
type Namespaces interface {
	List(ctx context.Context, tenant string) ([]store.Namespace, error)
	Create(ctx context.Context, tenant, name, title, by string) (store.Namespace, error)
}

// Service is the access domain.
type Service struct {
	DB         store.Store
	Namespaces Namespaces
	Engine     access.Engine
	Providers  []identity.Provider
	// Operator tells whether a call without a sign-in comes from whoever runs the program, who may do everything:
	// nobody signs in on a laptop. Nil means never.
	Operator func(h http.Header) bool
	// Passwords lets people sign in with a username and password.
	Passwords bool
	// Erase starts erasing the namespaces of a tenant, after which Forget is called. Nil means that there is nothing.
	Erase func(ctx context.Context, tenant string) error
	// Opened is told when somebody has a new workspace, by the name they go by there. Nil means that nobody asks.
	Opened func(ctx context.Context, tenant, by string)
	Cfg    Config
	Log    *slog.Logger
	desk   desk
}

// tx runs fn in a transaction bound to the caller and a tenant. A token for one workspace opens no other.
func (s *Service) tx(ctx context.Context, c caller, tenant string, fn func(store.Tx) error) error {
	if c.Tenant != "" && tenant != "" && tenant != c.Tenant {
		return denied("this access token is for another workspace")
	}
	b := store.Bind{Tenant: tenant, User: c.ID}
	if c.Verified {
		b.Email = c.Email
	}
	return s.DB.Tx(ctx, b, fn)
}

// rights are all it takes to decide what a member may do in a workspace.
type rights struct {
	question access.Question
	state    string
}

// rightsOf reads the rights of somebody in the bound tenant, and whether they are a member at all.
func (s *Service) rightsOf(ctx context.Context, tx store.Tx, subject, email, tenant string) (rights, bool, error) {
	r := rights{question: access.Question{Tenant: tenant, Subject: subject, Email: email}}
	_, teams, err := tx.MembershipOf(ctx, tenant, subject)
	if errors.Is(err, store.ErrNotFound) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	w, err := tx.WorkspaceByID(ctx, tenant)
	if err != nil {
		return r, false, err
	}
	grants, err := tx.GrantsOf(ctx, tenant, append([]string{subject}, teams...))
	if err == nil {
		grants, err = allowing(ctx, tx, tenant, grants)
	}
	if err != nil {
		return r, false, err
	}
	r.state, r.question.Teams = w.State, teams
	for _, g := range grants {
		r.question.Grants = append(r.question.Grants, g.Grant)
	}
	r.question.Synced, err = tx.Synced(ctx, tenant)
	return r, true, err
}

// grantsOf reads a workspace's grants with what their roles allow today.
func grantsOf(ctx context.Context, tx store.Tx, tenant string) ([]store.Grant, error) {
	grants, err := tx.Grants(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return allowing(ctx, tx, tenant, grants)
}

// allowing fills in what the roles of some grants allow today.
func allowing(ctx context.Context, tx store.Tx, tenant string, grants []store.Grant) ([]store.Grant, error) {
	custom, err := tx.Roles(ctx, tenant)
	if err != nil {
		return nil, err
	}
	actions := map[string][]string{}
	for _, r := range Builtins() {
		actions[r.ID] = r.Actions
	}
	for _, r := range custom {
		actions[r.ID] = r.Actions
	}
	for i, g := range grants {
		grants[i].Actions = ScopedActions(actions[g.Role], g.Namespace != "")
	}
	return grants, nil
}

// decide answers whether the member may take an action on a namespace, or on the workspace when ns is empty. Whoever
// may edit the ontology may also suggest facts. A paused workspace can only be opened, resumed and deleted.
func (s *Service) decide(ctx context.Context, r rights, ns, action string) (access.Decision, error) {
	if r.state != store.Active && action != access.WorkspaceRead && action != access.WorkspaceDelete {
		return access.Decision{Engine: "paused"}, nil
	}
	q := r.question
	q.Namespace, q.Action = ns, action
	d, err := s.ask(ctx, q)
	if err == nil && !d.Allowed && action == access.FactsSuggest {
		q.Action = access.OntologyEdit
		return s.ask(ctx, q)
	}
	return d, err
}

// allowed answers many actions on one scope for the caller, with one read of the tenant's grants.
func (s *Service) allowed(ctx context.Context, tx store.Tx, c caller, tenant, ns string, actions []string) (
	map[string]bool, error) {
	out := map[string]bool{}
	if c.operator {
		for _, a := range actions {
			out[a] = true
		}
		return out, nil
	}
	r, member, err := s.rightsOf(ctx, tx, c.ID, c.Email, tenant)
	if err != nil || !member {
		return out, err
	}
	for _, a := range actions {
		d, err := s.decide(ctx, r, ns, a)
		if err != nil {
			return nil, err
		}
		out[a] = d.Allowed
	}
	return out, nil
}

// require fails with permission_denied unless the caller may do action on the scope.
func (s *Service) require(ctx context.Context, tx store.Tx, c caller, tenant, ns, action string) error {
	have, err := s.allowed(ctx, tx, c, tenant, ns, []string{action})
	if err != nil || have[action] {
		return err
	}
	a, _ := access.ActionByID(action)
	if w, err := tx.WorkspaceByID(ctx, tenant); err == nil && w.State != store.Active {
		return denied("this workspace is %s", w.State)
	}
	return denied("%s", lacks(a))
}

// inTenant runs fn bound to tenant after checking the caller may do action on the whole workspace.
func (s *Service) inTenant(ctx context.Context, c caller, tenant, action string, fn func(store.Tx) error) error {
	if tenant == "" {
		return invalid("tenant is required")
	}
	return s.internal(s.tx(ctx, c, tenant, func(tx store.Tx) error {
		if err := s.require(ctx, tx, c, tenant, "", action); err != nil {
			return err
		}
		return fn(tx)
	}))
}

// internal maps storage errors to Connect codes and keeps their details out of responses.
func (s *Service) internal(err error) error {
	var ce *connect.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, store.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, errors.New("not found"))
	case errors.Is(err, store.ErrExists):
		return connect.NewError(connect.CodeAlreadyExists, errors.New("that already exists"))
	case errors.Is(err, store.ErrNotAllowed):
		return connect.NewError(connect.CodeInvalidArgument, errors.New("that value is not allowed"))
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, context.DeadlineExceeded)
	}
	s.logger().Error("access call failed", "err", err)
	if errors.Is(err, refusal.ErrUnavailable) {
		return connect.NewError(connect.CodeUnavailable, errors.New(refusal.Says(err)))
	}
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

// logger is the configured logger or the default.
func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// invalid is an invalid_argument error.
func invalid(format string, args ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, args...))
}

// denied is a permission_denied error.
func denied(format string, args ...any) error {
	return connect.NewError(connect.CodePermissionDenied, fmt.Errorf(format, args...))
}

// precondition is a failed_precondition error.
func precondition(format string, args ...any) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(format, args...))
}

// matches reports whether an address is in a list of addresses, "@domain" entries or "*".
func matches(list []string, email string) bool {
	email = strings.ToLower(email)
	return slices.ContainsFunc(list, func(e string) bool {
		e = strings.ToLower(strings.TrimSpace(e))
		return e == "*" || e == email || (strings.HasPrefix(e, "@") && strings.HasSuffix(email, e))
	})
}

// now is the current time, a seam for tests.
var now = time.Now

// The service is the whole Connect handler.
var _ accessv1connect.AccessServiceHandler = (*Service)(nil)

// What the calls of this service need: nothing that is asked in front of them. Each one asks for its own right, because
// what it is about (a workspace, a team, an invite of one's own) stands in the message.

// init registers every call.
func init() {
	services := accessv1.File_argus_access_v1_access_proto.Services()
	anyone := map[string]string{}
	for i := range services.Len() {
		s := services.Get(i)
		for j := range s.Methods().Len() {
			anyone[fmt.Sprintf("/%s/%s", s.FullName(), s.Methods().Get(j).Name())] = access.Anyone
		}
	}
	access.Register(anyone)
}

// People and agents who are added by hand and get an access token, and the first owner of a new installation.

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
	case u.Kind == store.Agent && m.GetRole() == RoleOwner:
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
	owner, _ := Builtin(RoleOwner)
	role, _, err := tx.MembershipOf(ctx, scope.DefaultTenant, c.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return addMember(ctx, tx, scope.DefaultTenant, c.User, owner.ID, c.ID, owner.Actions)
	case err != nil || role == owner.ID:
		return err
	}
	return setWorkspaceRole(ctx, tx, scope.DefaultTenant, c.ID, owner.ID, c.ID, owner.Actions)
}

// Conversions from store rows to protobuf messages.

// userOut converts a person.
func userOut(u store.User) *accessv1.User {
	return &accessv1.User{Id: u.ID, Email: u.Email, Name: u.Name, Picture: u.Picture, Kind: u.Kind}
}

// memberOut converts a member.
func memberOut(m store.Member) *accessv1.Member {
	return &accessv1.Member{User: userOut(m.User), Role: m.Role, TeamIds: m.Teams, InvitedBy: m.InvitedBy,
		Handle:   m.Handle,
		JoinedAt: timestamppb.New(m.JoinedAt), LastSeenAt: timestamppb.New(m.User.LastSeen)}
}

// teamOut converts a team.
func teamOut(t store.Team) *accessv1.Team {
	return &accessv1.Team{Id: t.ID, Name: t.Name, Description: t.Description, Group: t.Group, MemberIds: t.Members,
		CreatedAt: timestamppb.New(t.CreatedAt)}
}

// grantOut converts a grant.
func grantOut(g store.Grant) *accessv1.GrantRecord {
	ns := g.Namespace
	return &accessv1.GrantRecord{Id: g.ID, Subject: &accessv1.Subject{Kind: g.SubjectKind, Id: g.SubjectID},
		Role: g.Role, Namespace: ns, CreatedAt: timestamppb.New(g.CreatedAt), CreatedBy: g.CreatedBy,
		Actions: g.Actions}
}

// states maps stored invite states to the enum.
var states = map[string]accessv1.InviteState{
	"pending": accessv1.InviteState_INVITE_STATE_PENDING, "accepted": accessv1.InviteState_INVITE_STATE_ACCEPTED,
	"rejected": accessv1.InviteState_INVITE_STATE_REJECTED, "revoked": accessv1.InviteState_INVITE_STATE_REVOKED,
	"expired": accessv1.InviteState_INVITE_STATE_EXPIRED,
}

// inviteOut converts an invite, naming its inviter, role and teams.
func inviteOut(ctx context.Context, tx store.Tx, in store.Invite) (*accessv1.Invite, error) {
	out := &accessv1.Invite{Id: in.ID, Tenant: in.Tenant, WorkspaceName: in.WorkspaceName, Email: in.Email,
		Role: in.Role, TeamIds: in.Teams, Message: in.Message, State: states[in.State], DecidedBy: in.DecidedBy,
		CreatedAt: timestamppb.New(in.CreatedAt), ExpiresAt: timestamppb.New(in.ExpiresAt)}
	if in.DecidedAt != nil {
		out.DecidedAt = timestamppb.New(*in.DecidedAt)
	}
	for _, g := range in.Grants {
		out.Grants = append(out.Grants, &accessv1.NamespaceGrant{Namespace: g.Namespace, Role: g.Role})
	}
	users, err := tx.Users(ctx, []string{in.InvitedBy})
	if err != nil {
		return nil, err
	}
	out.InvitedBy = userOut(users[in.InvitedBy])
	out.RoleName, out.TeamNames = in.RoleName, in.TeamNames
	return out, nil
}

// auditOut converts audit events with their actors.
func auditOut(ctx context.Context, tx store.Tx, evs []store.AuditEvent) ([]*accessv1.AuditEvent, error) {
	ids := make([]string, len(evs))
	for i, e := range evs {
		ids[i] = e.ActorID
	}
	users, err := tx.Users(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*accessv1.AuditEvent, len(evs))
	for i, e := range evs {
		actor := users[e.ActorID]
		actor.ID = e.ActorID
		out[i] = &accessv1.AuditEvent{Id: e.ID, At: timestamppb.New(e.At), Actor: userOut(actor), Action: e.Action,
			TargetKind: e.TargetKind, TargetId: e.TargetID, Summary: e.Summary, DetailsJson: string(e.Details)}
	}
	return out, nil
}

// namespaceOut converts a namespace.
func namespaceOut(n store.Namespace) *accessv1.Namespace {
	out := &accessv1.Namespace{Name: n.Name, Description: n.Description}
	if !n.CreatedAt.IsZero() {
		out.CreatedAt = timestamppb.New(n.CreatedAt)
	}
	return out
}

// What the rest of the program asks: who makes a request, whether they may do something, and who is on the team of a
// namespace.

// The headers that name the workspace of a request, as calls and as the workbench write it, the person somebody who may
// do everything acts for, escaped as in an address, and, with any value, that the namespace has to be there already.
const (
	TenantHeader    = "Argus-Tenant"
	WebTenantHeader = "X-Argus-Tenant"
	ActorHeader     = "X-Argus-Actor"
	ThereHeader     = "X-Argus-Only-There"
)

// tenantOf is the workspace a request names, or "".
func tenantOf(h http.Header) string {
	return cmp.Or(h.Get(TenantHeader), h.Get(WebTenantHeader))
}

// declaredOf is the person a request says it is for, or "".
func declaredOf(h http.Header) string {
	name, _ := url.PathUnescape(h.Get(ActorHeader))
	return strings.TrimSpace(name)
}

// operatorFor is whoever runs the program. When they act for a member, they are that member, with that member's rights.
func (s *Service) operatorFor(ctx context.Context, h http.Header) (caller, error) {
	c, err := s.theOperator(ctx)
	name := declaredOf(h)
	if err != nil || name == "" {
		return c, err
	}
	c.acts, c.declared = name, true
	tenant := cmp.Or(tenantOf(h), scope.DefaultTenant)
	err = s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		id, err := tx.HandleOwner(ctx, tenant, name)
		if err != nil || id == "" || id == operatorID {
			return err
		}
		if _, _, err := tx.MembershipOf(ctx, tenant, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		users, err := tx.Users(ctx, []string{id})
		if err == nil {
			c = caller{User: users[id], declared: true}
		}
		return err
	})
	return c, s.internal(err)
}

// Found is who makes a request, as one workspace has them. Name is what they are called there. Signed says that they
// proved who they are, and did not only say so. All says that they may do everything, because they run the program.
type Found struct {
	ID, Name, Kind, Tenant string
	Signed, All, Member    bool
	rights                 rights
}

// Find says who makes a request in the workspace it names, else in the one their token is for, else in the default one.
func (s *Service) Find(ctx context.Context, h http.Header) (Found, error) {
	c, err := s.authenticate(ctx, h)
	if err != nil {
		return Found{}, err
	}
	f := Found{ID: c.ID, Kind: c.kind(), Signed: !c.declared && !c.operator, All: c.operator, Name: c.acts}
	f.Tenant = cmp.Or(tenantOf(h), c.Tenant, scope.DefaultTenant)
	return f, s.internal(s.tx(ctx, c, f.Tenant, func(tx store.Tx) error {
		if c.operator {
			w, err := tx.WorkspaceByID(ctx, f.Tenant)
			f.rights.state = cmp.Or(w.State, store.Active)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		if f.rights, f.Member, err = s.rightsOf(ctx, tx, c.ID, c.Email, f.Tenant); err != nil || !f.Member {
			return err
		}
		f.Name, err = tx.Handle(ctx, f.Tenant, c.ID)
		f.Name = cmp.Or(f.Name, c.Name)
		return err
	}))
}

// May answers whether they may take an action on a namespace, or on the whole workspace when ns is empty, and says why
// not.
func (s *Service) May(ctx context.Context, f Found, ns, action string) (bool, string, error) {
	paused := f.rights.state != store.Active && action != access.WorkspaceRead && action != access.WorkspaceDelete
	switch {
	case action == access.Anyone:
		return true, "", nil
	case !f.All && !f.Member:
		return false, "you are not in the workspace " + f.Tenant, nil
	case paused:
		return false, "the workspace is " + f.rights.state, nil
	case f.All:
		return true, "", nil
	}
	d, err := s.decide(ctx, f.rights, ns, action)
	if err != nil || d.Allowed {
		return d.Allowed, "", err
	}
	a, ok := access.ActionByID(action)
	if !ok {
		return false, "nobody said which right this needs", nil
	}
	return false, lacks(a), nil
}

// lacks says that a right is missing, and how to get it.
func lacks(a access.Action) string {
	return "You need the right “" + a.Label + "” here. Ask an admin of the workspace for a role that has it."
}

// Rights lists what they may do on a namespace.
func (s *Service) Rights(ctx context.Context, f Found, ns string) ([]string, error) {
	var out []string
	for _, a := range access.Catalogue() {
		ok, _, err := s.May(ctx, f, ns, a.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, a.ID)
		}
	}
	return out, nil
}

// Teammate is somebody who can open a namespace. Role is the name of the role that lets them do most there. Sample says
// that they are made up, and only a name on sample data. For is the name of whoever added an agent, whom it works for.
type Teammate struct {
	ID, Name, Kind, Role string
	Actions              []string
	Sample               bool
	For                  string
}

// Team lists the members of a workspace who can read a namespace, by name.
func (s *Service) Team(ctx context.Context, tenant, ns string) ([]Teammate, error) {
	var out []Teammate
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		members, err := tx.Members(ctx, tenant)
		if err != nil || len(members) == 0 {
			return err
		}
		grants, err := grantsOf(ctx, tx, tenant)
		if err != nil {
			return err
		}
		names, err := roleNames(ctx, tx, tenant)
		if err != nil {
			return err
		}
		called := map[string]string{}
		for _, m := range members {
			if !unnamed(m) {
				called[m.User.ID] = m.Handle
			}
		}
		for _, m := range members {
			t := teammate(m, grants, ns)
			if m.User.Kind == store.Agent {
				t.For = called[m.InvitedBy]
			}
			if t.Role = names[t.Role]; slices.Contains(t.Actions, access.OntologyRead) && !unnamed(m) {
				out = append(out, t)
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b Teammate) int { return strings.Compare(a.Name, b.Name) })
	return out, err
}

// unnamed tells whether a member is whoever runs the program, and has no name of their own yet.
func unnamed(m store.Member) bool {
	return m.User.ID == operatorID && (m.Handle == "" || m.Handle == operatorName)
}

// teammate is a member with what they may do on a namespace, and the id of the role that lets them do most.
func teammate(m store.Member, grants []store.Grant, ns string) Teammate {
	t := Teammate{ID: m.User.ID, Name: m.Handle, Kind: cmp.Or(m.User.Kind, store.Person), Sample: isInvented(m.User.ID)}
	most := -1
	for _, g := range grants {
		mine := g.SubjectKind == access.SubjectUser && g.SubjectID == m.User.ID ||
			g.SubjectKind == access.SubjectTeam && slices.Contains(m.Teams, g.SubjectID)
		if !mine || g.Namespace != "" && g.Namespace != ns {
			continue
		}
		t.Actions = append(t.Actions, g.Actions...)
		if len(g.Actions) > most {
			most, t.Role = len(g.Actions), g.Role
		}
	}
	slices.Sort(t.Actions)
	t.Actions = slices.Compact(t.Actions)
	return t
}

// roleNames are the names of all roles of a workspace by id.
func roleNames(ctx context.Context, tx store.Tx, tenant string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range Builtins() {
		out[r.ID] = r.Name
	}
	custom, err := tx.Roles(ctx, tenant)
	for _, r := range custom {
		out[r.ID] = r.Name
	}
	return out, err
}

// Namespace grants, the effective-permissions matrix and Check.

// ListGrants lists a workspace's grants, optionally for one namespace or subject.
func (s *Service) ListGrants(ctx context.Context, req *connect.Request[accessv1.ListGrantsRequest]) (
	*connect.Response[accessv1.ListGrantsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	out := &accessv1.ListGrantsResponse{}
	err = s.inTenant(ctx, c, m.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		gs, err := grantsOf(ctx, tx, m.GetTenant())
		for _, g := range gs {
			if m.GetNamespace() != "" && g.Namespace != m.GetNamespace() {
				continue
			}
			if sub := m.GetSubject(); sub != nil && (sub.GetKind() != g.SubjectKind || sub.GetId() != g.SubjectID) {
				continue
			}
			out.Grants = append(out.Grants, grantOut(g))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// Grant gives a member or team a role on one namespace.
func (s *Service) Grant(ctx context.Context, req *connect.Request[accessv1.GrantRequest]) (
	*connect.Response[accessv1.GrantRecord], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	sub := m.GetSubject()
	if m.GetNamespace() == "" {
		return nil, invalid("name a namespace, workspace roles are changed on the member")
	}
	if sub.GetKind() != access.SubjectUser && sub.GetKind() != access.SubjectTeam {
		return nil, invalid("a grant is for a user or a team")
	}
	var out *accessv1.GrantRecord
	err = s.inTenant(ctx, c, m.GetTenant(), access.MembersManage, func(tx store.Tx) error {
		g, err := s.grant(ctx, tx, c, m.GetTenant(), sub.GetKind(), sub.GetId(), m.GetNamespace(), m.GetRole())
		if err != nil {
			return err
		}
		out = grantOut(g)
		return nil
	})
	return connect.NewResponse(out), err
}

// grant checks and stores one namespace grant with its audit event.
func (s *Service) grant(ctx context.Context, tx store.Tx, c caller, tenant, kind, subject, ns, role string) (
	store.Grant, error) {
	if err := s.subjectExists(ctx, tx, tenant, kind, subject, ns); err != nil {
		return store.Grant{}, err
	}
	actions, err := s.mayGive(ctx, tx, c, tenant, ns, role)
	if err != nil {
		return store.Grant{}, err
	}
	want := access.Grant{SubjectKind: kind, SubjectID: subject, Role: role, Namespace: ns}
	users := []string{subject}
	if kind == access.SubjectTeam {
		team, err := findTeam(ctx, tx, tenant, subject)
		if err != nil {
			return store.Grant{}, err
		}
		users = team.GetMemberIds()
	}
	got, err := s.gaining(ctx, tx, tenant, users, want)
	if err != nil {
		return store.Grant{}, err
	}
	g, err := put(ctx, tx, tenant, c.ID, want, actions)
	if err != nil {
		return g, err
	}
	if err := s.outgrown(ctx, tx, c, tenant, got); err != nil {
		return g, err
	}
	_, rn, _ := roleActions(ctx, tx, tenant, role)
	err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "grant.created",
		TargetKind: kind, TargetID: subject,
		Summary: "gave " + subjectName(ctx, tx, tenant, kind, subject) + " " + rn + " on " + ns,
		Details: details(map[string]any{"namespace": ns, "role": role, "grant": g.ID})})
	return g, err
}

// gaining gives a grant, before it is stored, to each of some people who gets a right from it that they do not have
// there yet. Nobody else can outgrow the maker of their token with it.
func (s *Service) gaining(ctx context.Context, tx store.Tx, tenant string, users []string, g access.Grant) (
	[]access.Grant, error) {
	actions, _, err := roleActions(ctx, tx, tenant, g.Role)
	if err != nil {
		return nil, err
	}
	actions = ScopedActions(actions, g.Namespace != "")
	var out []access.Grant
	for _, user := range users {
		have, err := s.allowed(ctx, tx, caller{User: store.User{ID: user}}, tenant, g.Namespace, actions)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(actions, func(a string) bool { return !have[a] }) {
			out = append(out, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user, Role: g.Role,
				Namespace: g.Namespace})
		}
	}
	return out, nil
}

// subjectName is how the audit log calls the person, the agent or the team of a grant.
func subjectName(ctx context.Context, tx store.Tx, tenant, kind, subject string) string {
	if kind == access.SubjectUser {
		return nameOf(ctx, tx, subject)
	}
	ts, _ := tx.Teams(ctx, tenant)
	for _, t := range ts {
		if t.ID == subject {
			return "the team " + t.Name
		}
	}
	return subject
}

// subjectExists checks that a grant's user is a member or its team exists, and that the namespace exists.
func (s *Service) subjectExists(ctx context.Context, tx store.Tx, tenant, kind, subject, ns string) error {
	var ok bool
	var err error
	if kind == access.SubjectTeam {
		var ts []store.Team
		ts, err = tx.Teams(ctx, tenant)
		ok = slices.ContainsFunc(ts, func(t store.Team) bool { return t.ID == subject })
	} else {
		_, _, err = tx.MembershipOf(ctx, tenant, subject)
		ok = err == nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if !ok {
		return invalid("there is no %s %q in this workspace", kind, subject)
	}
	return s.namespaceExists(ctx, tenant, ns)
}

// Revoke removes a namespace grant.
func (s *Service) Revoke(ctx context.Context, req *connect.Request[accessv1.RevokeRequest]) (
	*connect.Response[accessv1.RevokeResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		gs, err := tx.Grants(ctx, tenant)
		if err != nil {
			return err
		}
		if err := tx.DeleteNamespaceGrant(ctx, tenant, id); err != nil {
			return err
		}
		g := gs[slices.IndexFunc(gs, func(g store.Grant) bool { return g.ID == id })]
		_, role, _ := roleActions(ctx, tx, tenant, g.Role)
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "grant.revoked", TargetKind: "grant",
			TargetID: id, Summary: "took " + role + " on " + g.Namespace + " from " +
				subjectName(ctx, tx, tenant, g.SubjectKind, g.SubjectID)})
	})
	return connect.NewResponse(&accessv1.RevokeResponse{}), err
}

// Effective answers every action on the workspace and each namespace for one member.
func (s *Service) Effective(ctx context.Context, req *connect.Request[accessv1.EffectiveRequest]) (
	*connect.Response[accessv1.EffectiveResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user := req.Msg.GetTenant(), req.Msg.GetUserId()
	action := access.MembersManage
	if user == c.ID || user == "" {
		action, user = access.WorkspaceRead, c.ID
	}
	out := &accessv1.EffectiveResponse{}
	err = s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{user})
		if err != nil {
			return err
		}
		r, member, err := s.rightsOf(ctx, tx, user, users[user].Email, tenant)
		if err != nil || !member {
			return orNotFound(err)
		}
		nss, err := s.Namespaces.List(ctx, tenant)
		if err != nil {
			return err
		}
		out.Cells, err = s.matrix(ctx, r, nss)
		return err
	})
	return connect.NewResponse(out), err
}

// matrix decides every action on the workspace and on each namespace.
func (s *Service) matrix(ctx context.Context, r rights, nss []store.Namespace) ([]*accessv1.EffectiveCell, error) {
	var cells []*accessv1.EffectiveCell
	for _, ns := range append([]store.Namespace{{}}, nss...) {
		for _, a := range access.Catalogue() {
			if a.WorkspaceOnly && ns.Name != "" {
				continue
			}
			d, err := s.decide(ctx, r, ns.Name, a.ID)
			if err != nil {
				return nil, err
			}
			cells = append(cells, &accessv1.EffectiveCell{Namespace: ns.Name, Action: a.ID, Allowed: d.Allowed,
				GrantIds: d.Grants})
		}
	}
	return cells, nil
}

// Check decides one request, for the caller about themselves, or for anybody when a program with the service token or
// the operator asks.
func (s *Service) Check(ctx context.Context, req *connect.Request[accessv1.CheckRequest]) (
	*connect.Response[accessv1.CheckResponse], error) {
	m := req.Msg
	if _, ok := access.ActionByID(m.GetAction()); !ok {
		return nil, invalid("there is no action %q", m.GetAction())
	}
	c := caller{operator: true}
	if tok := bearer(req.Header()); s.Cfg.ServiceToken == "" ||
		subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.ServiceToken)) != 1 {
		var err error
		if c, err = s.authenticate(ctx, req.Header()); err != nil {
			return nil, err
		}
	}
	subject := cmp.Or(m.GetUserId(), c.ID)
	if subject != c.ID && !c.operator {
		return nil, denied("only services may check for someone else")
	}
	d, err := s.answer(ctx, c, subject, m)
	return connect.NewResponse(&accessv1.CheckResponse{Allowed: d.Allowed, GrantIds: d.Grants, Engine: d.Engine}),
		s.internal(err)
}

// answer decides a Check about somebody. The operator is no member of most workspaces and may do everything.
func (s *Service) answer(ctx context.Context, c caller, subject string, m *accessv1.CheckRequest) (
	d access.Decision, err error) {
	if c.operator && subject == c.ID && subject != "" {
		return access.Decision{Allowed: true, Engine: "operator"}, nil
	}
	err = s.tx(ctx, c, m.GetTenant(), func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{subject})
		if err != nil {
			return err
		}
		r, member, err := s.rightsOf(ctx, tx, subject, users[subject].Email, m.GetTenant())
		if err != nil || !member {
			return err
		}
		d, err = s.decide(ctx, r, m.GetNamespace(), m.GetAction())
		return err
	})
	return d, err
}

// How a password is kept and compared: as a slow hash with a salt, with a limit on wrong tries, and with a memory of
// the ones that were right, because an agent that sends its password with every call should not wait for the slow hash.

const (
	hashKind   = "pbkdf2-sha256"
	hashRounds = 600_000
	hashSize   = 32
	saltSize   = 16
)

const (
	// maxWrong is how many wrong passwords a username may be given within tryFor before it has to wait.
	maxWrong = 20
	tryFor   = time.Minute
	// maxKept bounds what a desk remembers.
	maxKept = 10_000
	// maxHashing is how many passwords are hashed at the same time.
	maxHashing = 4
	// maxWaiting is how many wait for that. Whoever comes after them is sent away.
	maxWaiting = 50
)

// hashPassword is what is kept of a password: "pbkdf2-sha256$<rounds>$<salt>$<hash>".
func hashPassword(password string) (string, error) {
	salt := make([]byte, saltSize)
	_, _ = rand.Read(salt)
	sum, err := pbkdf2.Key(sha256.New, password, salt, hashRounds, hashSize)
	if err != nil {
		return "", err
	}
	b := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashKind, hashRounds, b.EncodeToString(salt), b.EncodeToString(sum)), nil
}

// fits tells whether a password is the one of a hash.
func fits(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != hashKind {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err3 := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || err2 != nil || err3 != nil || rounds < 1 || len(want) != hashSize {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, hashSize)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// nobodysHash is compared with when nobody has a username, so that the answer takes as long as for somebody.
var nobodysHash = sync.OnceValue(func() string {
	h, _ := hashPassword(rand.Text())
	return h
})

// tries are the passwords given for one username since a moment.
type tries struct {
	n     int
	since time.Time
}

// desk compares passwords. The zero value is ready.
type desk struct {
	once  sync.Once
	key   []byte
	seats chan struct{}
	queue chan struct{}

	mu    sync.Mutex
	tried map[string]tries
	right map[[sha256.Size]byte]bool
}

// open makes what a desk needs the first time.
func (d *desk) open() {
	d.once.Do(func() {
		d.key = make([]byte, sha256.Size)
		_, _ = rand.Read(d.key)
		d.seats, d.queue = make(chan struct{}, maxHashing), make(chan struct{}, maxHashing+maxWaiting)
		d.tried, d.right = map[string]tries{}, map[[sha256.Size]byte]bool{}
	})
}

// mark is what a desk remembers of a right password. It says nothing without the key, which never leaves the process.
func (d *desk) mark(hash, password string) [sha256.Size]byte {
	m := hmac.New(sha256.New, d.key)
	_, _ = m.Write([]byte(hash + "\x00" + password))
	return [sha256.Size]byte(m.Sum(nil))
}

// try refuses a username that has to wait, whatever the password, since an answer would tell whoever guesses which one
// is right. Else it tells whether the password was right before, and counts the try when it was not.
func (d *desk) try(username string, mark [sha256.Size]byte) (known bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.tried[username]; !ok && len(d.tried) >= maxKept {
		clear(d.tried)
	}
	t := d.tried[username]
	if now().Sub(t.since) >= tryFor {
		t = tries{since: now()}
	}
	if t.n >= maxWrong {
		return false, errTries
	}
	if d.right[mark] {
		return true, nil
	}
	t.n++
	d.tried[username] = t
	return false, nil
}

// was remembers a right password, and forgets the wrong ones before it.
func (d *desk) was(username string, mark [sha256.Size]byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.right) >= maxKept {
		clear(d.right)
	}
	d.right[mark] = true
	delete(d.tried, username)
}

// seat waits for a turn to hash, until the caller leaves. It gives back what ends the turn.
func (d *desk) seat(ctx context.Context) (func(), error) {
	select {
	case d.queue <- struct{}{}:
	default:
		return nil, errBusy
	}
	select {
	case d.seats <- struct{}{}:
		return func() { <-d.seats; <-d.queue }, nil
	case <-ctx.Done():
		<-d.queue
		return nil, errBusy
	}
}

// compare tells whether a password is the one of a hash. It fails when the username had too many tries, or when too
// many wait.
func (d *desk) compare(ctx context.Context, username, hash, password string) (bool, error) {
	d.open()
	mark := d.mark(hash, password)
	if known, err := d.try(username, mark); known || err != nil {
		return known, err
	}
	leave, err := d.seat(ctx)
	if err != nil {
		return false, err
	}
	defer leave()
	if !fits(hash, password) {
		return false, nil
	}
	d.was(username, mark)
	return true, nil
}

// Invites: an admin invites an address. Nothing is sent. After signing in with that address the person sees the invite
// under Invites and accepts or rejects it. Admins see what they sent and can revoke what is still pending. A pending
// invite past its expiry reads as expired and can no longer be accepted.

// stateNames maps the enum to stored states.
var stateNames = map[accessv1.InviteState]string{
	accessv1.InviteState_INVITE_STATE_PENDING: "pending", accessv1.InviteState_INVITE_STATE_ACCEPTED: "accepted",
	accessv1.InviteState_INVITE_STATE_REJECTED: "rejected", accessv1.InviteState_INVITE_STATE_REVOKED: "revoked",
	accessv1.InviteState_INVITE_STATE_EXPIRED: "expired",
}

// address normalises and checks an invitee address.
func address(raw string) (string, error) {
	a, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || a.Name != "" || !strings.Contains(a.Address, ".") {
		return "", invalid("%q is not an e-mail address", raw)
	}
	return strings.ToLower(a.Address), nil
}

// CreateInvite invites an address with a workspace role, teams and namespace roles.
func (s *Service) CreateInvite(ctx context.Context, req *connect.Request[accessv1.CreateInviteRequest]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	email, err := address(m.GetEmail())
	if err != nil {
		return nil, err
	}
	days := m.GetExpiresInDays()
	if days == 0 {
		days = 14
	}
	if days < 1 || days > 30 || len(m.GetMessage()) > 500 {
		return nil, invalid("an invite lasts 1 to 30 days and its message is at most 500 characters")
	}
	in := store.Invite{Tenant: m.GetTenant(), ID: store.NewID(), Email: email, Role: m.GetRole(),
		Teams: m.GetTeamIds(), Message: strings.TrimSpace(m.GetMessage()), InvitedBy: c.ID,
		CreatedAt: now(), ExpiresAt: now().Add(time.Duration(days) * 24 * time.Hour)}
	for _, g := range m.GetGrants() {
		in.Grants = append(in.Grants, store.NamespaceGrant{Namespace: g.GetNamespace(), Role: g.GetRole()})
	}
	var out *accessv1.Invite
	err = s.inTenant(ctx, c, in.Tenant, access.MembersManage, func(tx store.Tx) error {
		if err := s.checkInvite(ctx, tx, c, &in); err != nil {
			return err
		}
		if err := tx.InsertInvite(ctx, in); err != nil {
			return err
		}
		err := tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.created",
			TargetKind: "invite", TargetID: in.ID, Summary: "invited " + email + " as " + in.RoleName,
			Details: details(map[string]any{"email": email, "role": in.Role, "teams": in.Teams,
				"grants": in.Grants, "expires_at": in.ExpiresAt})})
		if err != nil {
			return err
		}
		saved, err := tx.InviteByID(ctx, in.Tenant, in.ID)
		if err == nil {
			out, err = inviteOut(ctx, tx, saved)
		}
		return err
	})
	return connect.NewResponse(out), err
}

// checkInvite refuses members, duplicates and roles the caller cannot give, and fills role and team names.
func (s *Service) checkInvite(ctx context.Context, tx store.Tx, c caller, in *store.Invite) error {
	if id, err := tx.MemberByEmail(ctx, in.Tenant, in.Email); err != nil || id != "" {
		return cmp.Or[error](err, connect.NewError(connect.CodeAlreadyExists,
			errString(in.Email+" is already a member")))
	}
	if err := tx.ExpirePending(ctx, in.Tenant, in.Email); err != nil {
		return err
	}
	if _, err := s.mayGive(ctx, tx, c, in.Tenant, "", in.Role); err != nil {
		return err
	}
	_, in.RoleName, _ = roleActions(ctx, tx, in.Tenant, in.Role)
	for _, g := range in.Grants {
		if err := s.namespaceExists(ctx, in.Tenant, g.Namespace); err != nil {
			return err
		}
		if _, err := s.mayGive(ctx, tx, c, in.Tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	teams, err := tx.Teams(ctx, in.Tenant)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, t := range teams {
		names[t.ID] = t.Name
		if t.Group != "" && slices.Contains(in.Teams, t.ID) {
			return invalid("%s follows a group of the identity provider, which decides who is in it", t.Name)
		}
	}
	in.TeamNames = make([]string, 0, len(in.Teams))
	for _, id := range in.Teams {
		if names[id] == "" {
			return invalid("there is no team %q", id)
		}
		in.TeamNames = append(in.TeamNames, names[id])
	}
	return s.mayJoin(ctx, tx, c, in.Tenant, in.Teams)
}

// namespaceExists checks a workspace has a namespace.
func (s *Service) namespaceExists(ctx context.Context, tenant, ns string) error {
	nss, err := s.Namespaces.List(ctx, tenant)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(nss, func(n store.Namespace) bool { return n.Name == ns }) {
		return invalid("there is no namespace %q", ns)
	}
	return nil
}

// errString is a plain error.
type errString string

// Error returns the message.
func (e errString) Error() string { return string(e) }

// ListSentInvites lists a workspace's invites.
func (s *Service) ListSentInvites(ctx context.Context, req *connect.Request[accessv1.ListSentInvitesRequest]) (
	*connect.Response[accessv1.ListInvitesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	want := stateNames[req.Msg.GetState()]
	out := &accessv1.ListInvitesResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.MembersManage, func(tx store.Tx) error {
		ins, err := tx.SentInvites(ctx, req.Msg.GetTenant())
		if err != nil {
			return err
		}
		return appendInvites(ctx, tx, out, ins, func(in store.Invite) bool { return want == "" || in.State == want })
	})
	return connect.NewResponse(out), err
}

// appendInvites converts the invites keep picks.
func appendInvites(ctx context.Context, tx store.Tx, out *accessv1.ListInvitesResponse, ins []store.Invite,
	keep func(store.Invite) bool) error {
	for _, in := range ins {
		if !keep(in) {
			continue
		}
		pi, err := inviteOut(ctx, tx, in)
		if err != nil {
			return err
		}
		out.Invites = append(out.Invites, pi)
	}
	return nil
}

// RevokeInvite withdraws a pending invite.
func (s *Service) RevokeInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Invite
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		in, err := tx.InviteByID(ctx, tenant, id)
		if err != nil {
			return err
		}
		if in.State != "pending" {
			return precondition("the invite is already %s", in.State)
		}
		if err := tx.DecideInvite(ctx, tenant, id, "revoked", c.ID); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.revoked",
			TargetKind: "invite", TargetID: id, Summary: "revoked the invite to " + in.Email})
		if err != nil {
			return err
		}
		out, err = reread(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// reread reads an invite again after a change.
func reread(ctx context.Context, tx store.Tx, tenant, id string) (*accessv1.Invite, error) {
	in, err := tx.InviteByID(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	return inviteOut(ctx, tx, in)
}

// ListMyInvites lists the invites addressed to the caller's verified address.
func (s *Service) ListMyInvites(ctx context.Context, req *connect.Request[accessv1.ListMyInvitesRequest]) (
	*connect.Response[accessv1.ListInvitesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListInvitesResponse{}
	if !c.Verified {
		return connect.NewResponse(out), nil
	}
	all := req.Msg.GetIncludeDecided()
	err = s.tx(ctx, c, "", func(tx store.Tx) error {
		ins, err := tx.InboxInvites(ctx, c.Email)
		if err != nil {
			return err
		}
		return appendInvites(ctx, tx, out, ins, func(in store.Invite) bool { return all || in.State == "pending" })
	})
	return connect.NewResponse(out), s.internal(err)
}

// decideMine accepts or rejects an invite addressed to the caller.
func (s *Service) decideMine(ctx context.Context, c caller, ref *accessv1.InviteRef, accept bool) (
	*accessv1.Invite, error) {
	if !c.Verified {
		return nil, denied("your sign-in has no verified address")
	}
	tenant, id := ref.GetTenant(), ref.GetId()
	var out *accessv1.Invite
	err := s.tx(ctx, c, tenant, func(tx store.Tx) error {
		in, err := tx.InviteByID(ctx, tenant, id)
		if err != nil || in.Email != c.Email {
			return cmp.Or(err, store.ErrNotFound)
		}
		if in.State != "pending" {
			return precondition("the invite is %s", in.State)
		}
		if accept {
			err = s.join(ctx, tx, c, in)
		} else {
			err = s.reject(ctx, tx, c, in)
		}
		if err == nil {
			out, err = reread(ctx, tx, tenant, id)
		}
		return err
	})
	return out, s.internal(err)
}

// join makes the invitee a member on the invite's terms.
func (s *Service) join(ctx context.Context, tx store.Tx, c caller, in store.Invite) error {
	if id, err := tx.MemberByEmail(ctx, in.Tenant, in.Email); err != nil || id != "" {
		return cmp.Or(err, precondition("you are already a member"))
	}
	if err := s.stillGood(ctx, tx, in); err != nil {
		return err
	}
	if err := s.enroll(ctx, tx, in, c.User); err != nil {
		return err
	}
	if err := tx.DecideInvite(ctx, in.Tenant, in.ID, "accepted", c.ID); err != nil {
		return err
	}
	return tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.accepted",
		TargetKind: "invite", TargetID: in.ID, Summary: "accepted the invite and joined as " + in.RoleName,
		Details: details(map[string]any{"invited_by": in.InvitedBy, "teams": in.Teams, "grants": in.Grants})})
}

// enroll makes somebody a member on the terms of an invite: role, teams that still exist, namespace roles.
func (s *Service) enroll(ctx context.Context, tx store.Tx, in store.Invite, u store.User) error {
	actions, _, err := roleActions(ctx, tx, in.Tenant, in.Role)
	if err != nil {
		return err
	}
	if err := addMember(ctx, tx, in.Tenant, u, in.Role, in.InvitedBy, actions); err != nil {
		return err
	}
	if err := joinTeams(ctx, tx, in, u.ID); err != nil {
		return err
	}
	if err := s.follow(ctx, tx, in.Tenant, u.ID); err != nil {
		return err
	}
	for _, g := range in.Grants {
		if err := s.grantOnJoin(ctx, tx, in, u.ID, g); err != nil {
			return err
		}
	}
	return nil
}

// stillGood fails unless whoever sent an invite may still give all that it gives. Somebody who was removed or given a
// lesser role would otherwise come back through an invite to another address of theirs.
func (s *Service) stillGood(ctx context.Context, tx store.Tx, in store.Invite) error {
	by := s.maker(in.InvitedBy)
	err := s.require(ctx, tx, by, in.Tenant, "", access.MembersManage)
	if err == nil {
		_, err = s.mayGive(ctx, tx, by, in.Tenant, "", in.Role)
	}
	for _, g := range in.Grants {
		if err != nil {
			break
		}
		if _, _, gone := roleActions(ctx, tx, in.Tenant, g.Role); gone != nil {
			continue
		}
		_, err = s.mayGive(ctx, tx, by, in.Tenant, g.Namespace, g.Role)
	}
	if err == nil {
		err = s.mayJoin(ctx, tx, by, in.Tenant, in.Teams)
	}
	if connect.CodeOf(err) == connect.CodePermissionDenied {
		return precondition("whoever invited you may no longer give this access: ask for a new invite")
	}
	return err
}

// joinTeams puts a new member in the invite's teams, skipping one deleted since or that follows a group by now.
func joinTeams(ctx context.Context, tx store.Tx, in store.Invite, user string) error {
	teams, err := tx.Teams(ctx, in.Tenant)
	if err != nil {
		return err
	}
	for _, t := range teams {
		if !slices.Contains(in.Teams, t.ID) || t.Group != "" {
			continue
		}
		if err := tx.AddToTeam(ctx, in.Tenant, t.ID, []string{user}); err != nil {
			return err
		}
	}
	return nil
}

// grantOnJoin stores one namespace role of an accepted invite, skipping a role or namespace deleted since.
func (s *Service) grantOnJoin(ctx context.Context, tx store.Tx, in store.Invite, user string,
	g store.NamespaceGrant) error {
	actions, _, err := roleActions(ctx, tx, in.Tenant, g.Role)
	if err != nil || s.namespaceExists(ctx, in.Tenant, g.Namespace) != nil {
		return nil
	}
	_, err = put(ctx, tx, in.Tenant, in.InvitedBy, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user,
		Role: g.Role, Namespace: g.Namespace}, actions)
	return err
}

// reject records a declined invite.
func (s *Service) reject(ctx context.Context, tx store.Tx, c caller, in store.Invite) error {
	if err := tx.DecideInvite(ctx, in.Tenant, in.ID, "rejected", c.ID); err != nil {
		return err
	}
	return tx.Audit(ctx, in.Tenant, store.AuditEvent{ActorID: c.ID, Action: "invite.rejected",
		TargetKind: "invite", TargetID: in.ID, Summary: in.Email + " declined the invite"})
}

// AcceptInvite joins the workspace.
func (s *Service) AcceptInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out, err := s.decideMine(ctx, c, req.Msg, true)
	return connect.NewResponse(out), err
}

// RejectInvite declines an invite.
func (s *Service) RejectInvite(ctx context.Context, req *connect.Request[accessv1.InviteRef]) (
	*connect.Response[accessv1.Invite], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out, err := s.decideMine(ctx, c, req.Msg, false)
	return connect.NewResponse(out), err
}

// ListAudit pages through a workspace's audit log.
func (s *Service) ListAudit(ctx context.Context, req *connect.Request[accessv1.ListAuditRequest]) (
	*connect.Response[accessv1.ListAuditResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	limit := int(m.GetLimit())
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := &accessv1.ListAuditResponse{}
	err = s.inTenant(ctx, c, m.GetTenant(), access.AuditRead, func(tx store.Tx) error {
		evs, err := tx.AuditPage(ctx, m.GetTenant(), m.GetBeforeId(), limit+1, m.GetActionPrefix(),
			m.GetActorId())
		if err != nil {
			return err
		}
		if len(evs) > limit {
			evs = evs[:limit]
			out.NextBeforeId = evs[limit-1].ID
		}
		out.Events, err = auditOut(ctx, tx, evs)
		return err
	})
	return connect.NewResponse(out), err
}

// Pausing, resuming and deleting a workspace.

// PauseWorkspace stops all work in a workspace.
func (s *Service) PauseWorkspace(ctx context.Context, req *connect.Request[accessv1.PauseWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	return s.setState(ctx, req.Header(), req.Msg.GetTenant(), store.Active, store.Paused, "paused the workspace")
}

// ResumeWorkspace ends a pause.
func (s *Service) ResumeWorkspace(ctx context.Context, req *connect.Request[accessv1.ResumeWorkspaceRequest]) (
	*connect.Response[accessv1.Workspace], error) {
	return s.setState(ctx, req.Header(), req.Msg.GetTenant(), store.Paused, store.Active, "resumed the workspace")
}

// setState moves a workspace from one state to another.
func (s *Service) setState(ctx context.Context, h http.Header, tenant, from, to, summary string) (
	*connect.Response[accessv1.Workspace], error) {
	c, err := s.authenticate(ctx, h)
	if err != nil {
		return nil, err
	}
	var out *accessv1.Workspace
	err = s.inTenant(ctx, c, tenant, access.WorkspaceDelete, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		w, err := tx.WorkspaceByID(ctx, tenant)
		if err != nil {
			return err
		}
		if w.State != from {
			return precondition("the workspace is %s", w.State)
		}
		if err := s.moved(ctx, tx, c, tenant, to, summary); err != nil {
			return err
		}
		out, err = s.mine(ctx, tx, c, tenant)
		return err
	})
	return connect.NewResponse(out), err
}

// moved stores a workspace's new state with its audit event.
func (s *Service) moved(ctx context.Context, tx store.Tx, c caller, tenant, state, summary string) error {
	if err := tx.SetWorkspaceState(ctx, tenant, state); err != nil {
		return err
	}
	return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "workspace." + state, TargetKind: "workspace",
		TargetID: tenant, Summary: summary})
}

// DeleteWorkspace closes a workspace at once and has everything in it erased. Asked again, it starts over, in case the
// erasing was given up.
func (s *Service) DeleteWorkspace(ctx context.Context, req *connect.Request[accessv1.DeleteWorkspaceRequest]) (
	*connect.Response[accessv1.DeleteWorkspaceResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant := req.Msg.GetTenant()
	switch tenant {
	case scope.DefaultTenant:
		return nil, precondition("the default workspace cannot be deleted")
	case req.Msg.GetConfirm():
	default:
		return nil, invalid("write the key of the workspace in confirm to delete it")
	}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceDelete, func(tx store.Tx) error {
		return s.moved(ctx, tx, c, tenant, store.Deleting, "deleted the workspace")
	})
	if err != nil {
		return nil, err
	}
	erase := s.Erase
	if erase == nil {
		erase = s.Forget
	}
	return connect.NewResponse(&accessv1.DeleteWorkspaceResponse{}), s.internal(erase(ctx, tenant))
}

// Leaving tells whether a workspace is being deleted.
func (s *Service) Leaving(ctx context.Context, tenant string) (bool, error) {
	leaving := false
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, tenant)
		leaving = w.State == store.Deleting
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return leaving, err
}

// Closed says why nothing may come into a workspace on its own: there is none of the name, or it is paused or being
// deleted. It is empty for one that is open, and for the default one, which is there from the start.
func (s *Service) Closed(ctx context.Context, tenant string) (string, error) {
	var w store.Workspace
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		var err error
		w, err = tx.WorkspaceByID(ctx, tenant)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound) && tenant == scope.DefaultTenant:
		return "", nil
	case errors.Is(err, store.ErrNotFound):
		return "there is no such workspace", nil
	case err != nil || w.State == store.Active:
		return "", err
	}
	return "the workspace is " + w.State, nil
}

// Forget deletes what this domain keeps of a workspace that is being deleted, the last step of it.
func (s *Service) Forget(ctx context.Context, tenant string) error {
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		w, err := tx.WorkspaceByID(ctx, tenant)
		if err != nil {
			return err
		}
		if w.State != store.Deleting {
			return precondition("the workspace is %s", w.State)
		}
		members, err := tx.Members(ctx, tenant)
		if err != nil {
			return err
		}
		if err := tx.DeleteWorkspace(ctx, tenant); err != nil {
			return err
		}
		for _, m := range members {
			if err := freeName(ctx, tx, m.User.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// Members of a workspace: listing, changing a workspace role, removing someone or leaving.

// details encodes audit details.
func details(v map[string]any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// owners counts a workspace's owners.
func owners(ctx context.Context, tx store.Tx, tenant string) (int, error) {
	return tx.CountMembers(ctx, tenant, RoleOwner)
}

// nameOf is a person's name or address for audit summaries.
func nameOf(ctx context.Context, tx store.Tx, user string) string {
	users, err := tx.Users(ctx, []string{user})
	u, ok := users[user]
	switch {
	case err != nil || !ok:
		return user
	case u.Name != "":
		return u.Name
	}
	return u.Email
}

// ListMembers lists the people and agents of a workspace, without those a sample made up.
func (s *Service) ListMembers(ctx context.Context, req *connect.Request[accessv1.ListMembersRequest]) (
	*connect.Response[accessv1.ListMembersResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListMembersResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		ms, err := members(ctx, tx, req.Msg.GetTenant(), "")
		out.Members = slices.DeleteFunc(ms, func(m *accessv1.Member) bool { return isInvented(m.GetUser().GetId()) })
		return err
	})
	return connect.NewResponse(out), err
}

// guardOwner refuses to change or remove an owner unless the caller is one, and refuses to lose the last owner. The
// caller has locked the workspace, or two owners who demote each other at once would each count the other.
func guardOwner(ctx context.Context, tx store.Tx, c caller, tenant, current, next string) error {
	if current != RoleOwner || next == RoleOwner {
		return nil
	}
	mine, err := isOwner(ctx, tx, c, tenant)
	if err != nil {
		return err
	}
	if !mine {
		return denied("only an owner can change another owner")
	}
	n, err := owners(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if n <= 1 {
		return precondition("a workspace needs an owner: make someone else an owner first")
	}
	return nil
}

// SetMemberRole changes a member's workspace role.
func (s *Service) SetMemberRole(ctx context.Context, req *connect.Request[accessv1.SetMemberRoleRequest]) (
	*connect.Response[accessv1.Member], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user, role := req.Msg.GetTenant(), req.Msg.GetUserId(), req.Msg.GetRole()
	var out *accessv1.Member
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		current, _, err := tx.MembershipOf(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := guardOwner(ctx, tx, c, tenant, current, role); err != nil {
			return err
		}
		if err := agentsOwnNothing(ctx, tx, user, role); err != nil {
			return err
		}
		actions, err := s.mayGive(ctx, tx, c, tenant, "", role)
		if err != nil {
			return err
		}
		if err := setWorkspaceRole(ctx, tx, tenant, user, role, c.ID, actions); err != nil {
			return err
		}
		old, _, err := roleActions(ctx, tx, tenant, current)
		if err != nil {
			return err
		}
		if adds(old, actions) {
			err = s.outgrown(ctx, tx, c, tenant, []access.Grant{{SubjectKind: access.SubjectUser, SubjectID: user,
				Role: role}})
			if err != nil {
				return err
			}
		}
		_, rn, _ := roleActions(ctx, tx, tenant, role)
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "member.role_changed",
			TargetKind: "user", TargetID: user, Summary: "made " + nameOf(ctx, tx, user) + " " + rn,
			Details: details(map[string]any{"from": current, "to": role})})
		if err != nil {
			return err
		}
		out, err = findMember(ctx, tx, tenant, user)
		return err
	})
	return connect.NewResponse(out), err
}

// adds tells whether some actions hold one that others do not.
func adds(old, actions []string) bool {
	return slices.ContainsFunc(actions, func(a string) bool { return !slices.Contains(old, a) })
}

// members reads the members of a workspace, or the one of an id.
func members(ctx context.Context, tx store.Tx, tenant, user string) ([]*accessv1.Member, error) {
	ms, err := tx.Members(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if user != "" {
		ms = slices.DeleteFunc(ms, func(m store.Member) bool { return m.User.ID != user })
	}
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.User.ID
	}
	logins, err := tx.Logins(ctx, ids)
	if err != nil {
		return nil, err
	}
	passwords, err := tx.Passwords(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*accessv1.Member, len(ms))
	for i, m := range ms {
		out[i] = memberOut(m)
		out[i].SignsIn = slices.ContainsFunc(logins, func(l store.Login) bool { return l.User == m.User.ID })
		if j := slices.IndexFunc(passwords, func(p store.Password) bool { return p.User == m.User.ID }); j >= 0 {
			out[i].Username = passwords[j].Username
		}
	}
	return out, nil
}

// findMember reads one member.
func findMember(ctx context.Context, tx store.Tx, tenant, user string) (*accessv1.Member, error) {
	ms, err := members(ctx, tx, tenant, user)
	if err != nil || len(ms) == 0 {
		return nil, orNotFound(err)
	}
	return ms[0], nil
}

// agentsOwnNothing refuses to make an agent an owner: a workspace is owned by people.
func agentsOwnNothing(ctx context.Context, tx store.Tx, user, role string) error {
	if role != RoleOwner {
		return nil
	}
	users, err := tx.Users(ctx, []string{user})
	if err == nil && users[user].Kind == store.Agent {
		return invalid("an agent cannot own a workspace")
	}
	return err
}

// RemoveMember removes somebody (or lets them leave) with their grants, team memberships and tokens. The tokens they
// made for others go on, since agents work with those, and the audit log names them.
func (s *Service) RemoveMember(ctx context.Context, req *connect.Request[accessv1.RemoveMemberRequest]) (
	*connect.Response[accessv1.RemoveMemberResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, user := req.Msg.GetTenant(), req.Msg.GetUserId()
	action, verb := access.MembersManage, "member.removed"
	if user == c.ID {
		action, verb = access.WorkspaceRead, "member.left"
	}
	err = s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		current, _, err := tx.MembershipOf(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := guardOwner(ctx, tx, c, tenant, current, ""); err != nil {
			return err
		}
		who := nameOf(ctx, tx, user)
		made, err := tx.TokensMadeFor(ctx, tenant, user)
		if err != nil {
			return err
		}
		if err := tx.DeleteGrantsOf(ctx, tenant, access.SubjectUser, user); err != nil {
			return err
		}
		if err := errors.Join(tx.DeleteTokensOf(ctx, tenant, user), tx.RemoveMember(ctx, tenant, user)); err != nil {
			return err
		}
		summary := "removed " + who
		if verb == "member.left" {
			summary = "left the workspace"
		}
		if len(made) > 0 {
			summary += ", who made access tokens for others that still work"
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: verb, TargetKind: "user", TargetID: user,
			Summary: summary, Details: details(map[string]any{"role": current, "tokens_for_others": tokenIDs(made)})})
		if err != nil {
			return err
		}
		return freeName(ctx, tx, user)
	})
	return connect.NewResponse(&accessv1.RemoveMemberResponse{}), err
}

// tokenIDs are the ids of tokens and whose they are, for the audit log.
func tokenIDs(ks []store.Token) []map[string]string {
	out := make([]map[string]string, len(ks))
	for i, k := range ks {
		out[i] = map[string]string{"token": k.ID, "user": k.User}
	}
	return out
}

// The namespaces of a workspace, which the namespaces domain lists.

// ListNamespaces lists a workspace's namespaces.
func (s *Service) ListNamespaces(ctx context.Context, req *connect.Request[accessv1.ListNamespacesRequest]) (
	*connect.Response[accessv1.ListNamespacesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, out := req.Msg.GetTenant(), &accessv1.ListNamespacesResponse{}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(store.Tx) error {
		nss, err := s.Namespaces.List(ctx, tenant)
		for _, n := range nss {
			out.Namespaces = append(out.Namespaces, namespaceOut(n))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// CreateNamespace adds a namespace to the list of a workspace.
func (s *Service) CreateNamespace(ctx context.Context, req *connect.Request[accessv1.CreateNamespaceRequest]) (
	*connect.Response[accessv1.Namespace], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, name := req.Msg.GetTenant(), req.Msg.GetName()
	if !keyRe.MatchString(name) {
		return nil, invalid("a namespace name is lower-case letters, digits, - or _")
	}
	var out *accessv1.Namespace
	err = s.inTenant(ctx, c, tenant, access.SettingsManage, func(tx store.Tx) error {
		nss, err := s.Namespaces.List(ctx, tenant)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(nss, func(n store.Namespace) bool { return n.Name == name }) {
			return store.ErrExists
		}
		by, err := tx.Handle(ctx, tenant, c.ID)
		if err != nil {
			return err
		}
		n, err := s.Namespaces.Create(ctx, tenant, name, strings.TrimSpace(req.Msg.GetDescription()), cmp.Or(by,
			c.Name))
		if err != nil {
			return err
		}
		out = namespaceOut(n)
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "namespace.created",
			TargetKind: "namespace", TargetID: name, Summary: "created the namespace " + name})
	})
	return connect.NewResponse(out), err
}

// What the access domain reports: a count, a latency and a trace span for each of its calls, and every decision with
// who made it and how it went. The tags never name a person, a workspace or an address.

// Observe reports every call.
func Observe() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			start, method, code := time.Now(), path.Base(req.Spec().Procedure), "ok"
			ctx, end := telemetry.Span(ctx, "access.request", method, nil)
			res, err := next(ctx, req)
			if err != nil {
				code = connect.CodeOf(err).String()
			}
			end(fault(err))
			telemetry.Count("argus.access.requests", 1, map[string]string{"method": method, "code": code})
			telemetry.Timed(ctx, "argus.access.latency", start, map[string]string{"method": method})
			return res, err
		}
	}
}

// fault keeps the errors that are the service's own: a refused or mistaken call is a good answer.
func fault(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeInternal, connect.CodeUnknown, connect.CodeUnavailable, connect.CodeDeadlineExceeded,
		connect.CodeDataLoss:
		return err
	}
	return nil
}

// ask puts a question to the engine and reports the answer.
func (s *Service) ask(ctx context.Context, q access.Question) (access.Decision, error) {
	start, outcome := time.Now(), "deny"
	d, err := s.Engine.Decide(ctx, q)
	if d.Allowed {
		outcome = "allow"
	}
	if err != nil {
		outcome = "error"
	}
	telemetry.Count("argus.access.decisions", 1, map[string]string{"engine": d.Engine, "outcome": outcome})
	telemetry.Timed(ctx, "argus.access.decision.latency", start, map[string]string{"engine": d.Engine})
	return d, err
}

// Signing in with a username and password, which is how people come in where no identity provider is set up. A new
// installation has one account, admin with the password admin, and it belongs to whoever runs the program.

// StandardName and StandardPassword open every new installation, until somebody changes the password.
const (
	StandardName     = "admin"
	StandardPassword = "admin"
)

// byPassword marks the sessions of people who signed in with a password.
const byPassword = "password"

// maxPassword is the longest password, in bytes. There is no shortest one but an empty one.
const maxPassword = 200

// usernamePattern is what a username looks like. An e-mail address is one too.
var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+-]{0,99}$`)

var (
	errPassword = unauthenticated("the username or the password is wrong")
	errTries    = connect.NewError(connect.CodeResourceExhausted,
		errors.New("too many wrong passwords for this username, wait a minute"))
	errBusy = connect.NewError(connect.CodeResourceExhausted,
		errors.New("too many people are signing in right now, try again in a moment"))
	errNoPasswords = precondition("nobody signs in with a password here")
)

// usernameOf is a username as it is kept, whatever its case was.
func usernameOf(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// checkNew refuses a username or a password that nobody can have.
func checkNew(username, password string) error {
	switch {
	case !usernamePattern.MatchString(username):
		return invalid("a username has 1 to 100 letters without accents, digits, and . _ @ + - after the first")
	case password == "":
		return invalid("a password cannot be empty")
	case len(password) > maxPassword:
		return invalid("a password has at most %d characters", maxPassword)
	}
	return nil
}

// basic reads the username and password a request carries itself, as curl -u sends them.
func basic(h http.Header) (string, string, bool) {
	r := http.Request{Header: h}
	return r.BasicAuth()
}

// checkPassword is whoever has a username and a password.
func (s *Service) checkPassword(ctx context.Context, username, password string) (store.User, error) {
	if !s.Passwords {
		return store.User{}, errNoPasswords
	}
	username = usernameOf(username)
	if checkNew(username, password) != nil {
		return store.User{}, errPassword
	}
	var p store.Password
	var u store.User
	err := s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		var err error
		if p, err = tx.PasswordOf(ctx, username); err != nil {
			return err
		}
		users, err := tx.Users(ctx, []string{p.User})
		u = users[p.User]
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return u, s.internal(err)
	}
	right, err := s.desk.compare(ctx, username, cmp.Or(p.Hash, nobodysHash()), password)
	switch {
	case err != nil:
		return store.User{}, err
	case !right || p.Hash == "":
		return store.User{}, errPassword
	}
	return u, nil
}

// byBasic is whoever sends their username and password with a call. That they were seen is written down at most once a
// minute.
func (s *Service) byBasic(ctx context.Context, username, password string) (caller, error) {
	u, err := s.checkPassword(ctx, username, password)
	if err != nil || time.Since(u.LastSeen) < freshFor {
		return caller{User: u}, err
	}
	return caller{User: u}, s.internal(s.DB.Tx(ctx, store.Bind{User: u.ID}, func(tx store.Tx) error {
		return tx.UpsertUser(ctx, u)
	}))
}

// PasswordSession signs somebody in with their username and password, and returns their session.
func (s *Service) PasswordSession(ctx context.Context, username, password string, lasts time.Duration) (string, error) {
	u, err := s.checkPassword(ctx, username, password)
	if err != nil {
		return "", err
	}
	raw, err := s.openFor(ctx, u.ID, byPassword, "Signed in with a password", lasts)
	return raw, s.internal(err)
}

// StandardOpen tells whether admin still has the password every new installation starts with.
func (s *Service) StandardOpen(ctx context.Context) (bool, error) {
	if !s.Passwords {
		return false, nil
	}
	p, err := s.passwordOf(ctx, operatorID)
	return p.Standard, s.internal(err)
}

// passwordOf is the username and password of somebody, empty when they have none.
func (s *Service) passwordOf(ctx context.Context, user string) (store.Password, error) {
	var p store.Password
	return p, s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		var err error
		p, err = passwordIn(ctx, tx, user)
		return err
	})
}

// passwordIn is passwordOf in a transaction.
func passwordIn(ctx context.Context, tx store.Tx, user string) (store.Password, error) {
	ps, err := tx.Passwords(ctx, []string{user})
	if err != nil || len(ps) == 0 {
		return store.Password{}, err
	}
	return ps[0], nil
}

// FirstAdmin makes the account of whoever runs the program when there is none, called admin. Its password is first, or
// admin when first is empty. An installation that is given a first password later no longer opens with admin. It tells
// whether it still does.
func (s *Service) FirstAdmin(ctx context.Context, first string) (bool, error) {
	if _, err := s.theOperator(ctx); err != nil {
		return false, err
	}
	p, err := s.passwordOf(ctx, operatorID)
	if err != nil {
		return false, err
	}
	if p.User != "" && (first == "" || !p.Standard) {
		return p.Standard, s.nameEverywhere(ctx)
	}
	p = store.Password{User: operatorID, Username: cmp.Or(p.Username, StandardName)}
	err = errors.Join(s.put(ctx, p, cmp.Or(first, StandardPassword)), s.endSessions(ctx, operatorID, ""))
	if err != nil {
		return false, err
	}
	return first == "" || first == StandardPassword, s.Introduce(ctx, StandardName)
}

// put stores a password, hashed.
func (s *Service) put(ctx context.Context, p store.Password, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	p.Hash, p.Standard = hash, password == StandardPassword
	return s.DB.Tx(ctx, store.Bind{User: p.User}, func(tx store.Tx) error { return tx.PutPassword(ctx, p) })
}

// ResetPassword gives a username another password without asking for the old one, for whoever can open the database.
// The one of admin is made when it is missing, and owns the default workspace again.
func (s *Service) ResetPassword(ctx context.Context, username, password string) error {
	username = usernameOf(username)
	if err := checkNew(username, password); err != nil {
		return err
	}
	if _, err := s.FirstAdmin(ctx, ""); err != nil {
		return err
	}
	var p store.Password
	err := s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: operatorID}, func(tx store.Tx) error {
		var err error
		if p, err = tx.PasswordOf(ctx, username); err != nil || p.User != operatorID {
			return err
		}
		users, err := tx.Users(ctx, []string{operatorID})
		if err != nil {
			return err
		}
		return s.owns(ctx, tx, caller{User: users[operatorID]})
	})
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("nobody has the username " + username)
	}
	if err != nil {
		return err
	}
	return errors.Join(s.put(ctx, p, password), s.endSessions(ctx, p.User, ""))
}

// SetPassword gives the caller, or somebody they manage, a username and password.
func (s *Service) SetPassword(ctx context.Context, req *connect.Request[accessv1.SetPasswordRequest]) (
	*connect.Response[accessv1.SetPasswordResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	user := cmp.Or(m.GetUserId(), c.ID)
	if !s.Passwords {
		return nil, errNoPasswords
	}
	had, err := s.passwordOf(ctx, user)
	if err != nil {
		return nil, s.internal(err)
	}
	p := store.Password{User: user, Username: cmp.Or(usernameOf(m.GetUsername()), had.Username)}
	if err := checkNew(p.Username, m.GetPassword()); err != nil {
		return nil, err
	}
	if err := s.maySet(ctx, c, m, user, had); err != nil {
		return nil, err
	}
	if p.Hash, err = hashPassword(m.GetPassword()); err != nil {
		return nil, s.internal(err)
	}
	p.Standard = m.GetPassword() == StandardPassword
	err = s.about(ctx, c, m.GetTenant(), user, func(tx store.Tx, user string) error {
		users, err := tx.Users(ctx, []string{user})
		if err != nil {
			return err
		}
		if users[user].Kind == store.Agent {
			return invalid("an agent gets an access token and no password")
		}
		if user != c.ID || c.operator {
			if err := s.mayIssue(ctx, tx, c, m.GetTenant(), user); err != nil {
				return err
			}
		}
		if err := putNew(ctx, tx, p); err != nil {
			return err
		}
		return tx.Audit(ctx, m.GetTenant(), store.AuditEvent{ActorID: c.ID, Action: "password.set", TargetKind: "user",
			TargetID: user, Summary: "set the password of " + nameOf(ctx, tx, user),
			Details: details(map[string]any{"username": p.Username})})
	})
	if err != nil {
		return nil, err
	}
	keep, _, _ := strings.Cut(strings.TrimPrefix(sessionOf(req.Header()), tokenPrefix), "_")
	return connect.NewResponse(&accessv1.SetPasswordResponse{Username: p.Username}),
		s.internal(s.endSessions(ctx, user, keep))
}

// putNew stores a password whose username must be free.
func putNew(ctx context.Context, tx store.Tx, p store.Password) error {
	switch had, err := tx.PasswordOf(ctx, p.Username); {
	case err == nil && had.User != p.User:
		return connect.NewError(connect.CodeAlreadyExists, errors.New("the username "+p.Username+" is taken"))
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return err
	}
	return tx.PutPassword(ctx, p)
}

// maySet fails unless the caller may set a password, apart from their rights in the workspace. One's own takes the old
// one. That of somebody else opens everything of theirs, so it is only for people who are in no other workspace.
func (s *Service) maySet(ctx context.Context, c caller, m *accessv1.SetPasswordRequest, user string,
	had store.Password) error {
	if user == c.ID && !c.operator {
		if had.User == "" {
			return denied("you have no password yet: ask somebody who manages people to give you one")
		}
		_, err := s.checkPassword(ctx, had.Username, m.GetCurrentPassword())
		if errors.Is(err, errPassword) {
			return invalid("the password you have now is another one")
		}
		return err
	}
	if c.operator {
		return nil
	}
	if c.Expires != nil {
		return denied("an access token that ends cannot give somebody a password, which does not")
	}
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, user)
		if slices.ContainsFunc(ws, func(w store.Workspace) bool { return w.Tenant != m.GetTenant() }) {
			return denied("they are in other workspaces too, so only they can change their password")
		}
		return err
	})
}

// endSessions signs somebody out everywhere, except in the session with the id keep.
func (s *Service) endSessions(ctx context.Context, user, keep string) error {
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error { return dropSessions(ctx, tx, user, keep) })
}

// dropSessions is endSessions in a transaction that acts for the person.
func dropSessions(ctx context.Context, tx store.Tx, user, keep string) error {
	ks, err := tx.Tokens(ctx, "", user)
	if err != nil {
		return err
	}
	for _, k := range ks {
		if isSession(k) && k.ID != keep {
			if err := tx.DeleteToken(ctx, k.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// freeName takes the password of somebody who is in no workspace any more, so that the next person can have their
// username, and ends their sessions. Whoever runs the program keeps theirs. The transaction acts for the person after.
func freeName(ctx context.Context, tx store.Tx, user string) error {
	p, err := passwordIn(ctx, tx, user)
	if err != nil || p.User == "" || user == operatorID {
		return err
	}
	if err := tx.Act(ctx, user); err != nil {
		return err
	}
	ws, err := tx.MyWorkspaces(ctx, user)
	if err != nil || len(ws) > 0 {
		return err
	}
	return errors.Join(tx.DeletePassword(ctx, user), dropSessions(ctx, tx, user, ""))
}

// Roles: the built-in ones, custom roles made from the catalogue, and what a change of one does.

// ListRoles lists the roles of a workspace and the catalogue.
func (s *Service) ListRoles(ctx context.Context, req *connect.Request[accessv1.ListRolesRequest]) (
	*connect.Response[accessv1.ListRolesResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant := req.Msg.GetTenant()
	out := &accessv1.ListRolesResponse{}
	for _, a := range access.Catalogue() {
		out.Actions = append(out.Actions, &accessv1.Action{Id: a.ID, Label: a.Label, Description: a.Description,
			Group: a.Group, WorkspaceOnly: a.WorkspaceOnly})
	}
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(tx store.Tx) error {
		usage, err := tx.RoleUsage(ctx, tenant)
		if err != nil {
			return err
		}
		for _, r := range Builtins() {
			out.Roles = append(out.Roles, &accessv1.Role{Id: r.ID, Name: r.Name, Description: r.Description,
				Actions: r.Actions, Builtin: true, Rank: int32(r.Rank), Usage: int32(usage[r.ID])})
		}
		custom, err := tx.Roles(ctx, tenant)
		for _, r := range custom {
			out.Roles = append(out.Roles, &accessv1.Role{Id: r.ID, Name: r.Name, Description: r.Description,
				Actions: r.Actions, Usage: int32(usage[r.ID])})
		}
		return err
	})
	return connect.NewResponse(out), err
}

// roleInput checks a custom role's name and actions. Every role opens the workspace, or its holders could not use the
// rest of it.
func roleInput(name string, actions []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 40 {
		return "", nil, invalid("a role needs a name of 1 to 40 characters")
	}
	if _, ok := Builtin(slug(name)); ok {
		return "", nil, invalid("%q is a built-in role", name)
	}
	if bad := ValidActions(actions); bad != "" {
		return "", nil, invalid("there is no action %q", bad)
	}
	if len(actions) == 0 {
		return "", nil, invalid("a role needs at least one action")
	}
	out := append(slices.Clone(actions), access.WorkspaceRead)
	slices.Sort(out)
	return name, slices.Compact(out), nil
}

// holdsAll fails unless the caller holds every action on the whole workspace.
func (s *Service) holdsAll(ctx context.Context, tx store.Tx, c caller, tenant string, actions []string) error {
	have, err := s.allowed(ctx, tx, c, tenant, "", actions)
	if err != nil {
		return err
	}
	for _, a := range actions {
		if !have[a] {
			act, _ := access.ActionByID(a)
			return denied("you cannot put %q in a role: you do not have it yourself", act.Label)
		}
	}
	return nil
}

// CreateRole makes a custom role.
func (s *Service) CreateRole(ctx context.Context, req *connect.Request[accessv1.CreateRoleRequest]) (
	*connect.Response[accessv1.Role], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, actions, err := roleInput(req.Msg.GetName(), req.Msg.GetActions())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), "custom-"+store.NewID()[:8]
	out := &accessv1.Role{Id: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
		Actions: actions}
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		if err := s.holdsAll(ctx, tx, c, tenant, actions); err != nil {
			return err
		}
		err := tx.CreateRole(ctx, tenant, store.Role{ID: id, Name: name, Description: out.Description,
			Actions: actions})
		if err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.created",
			TargetKind: "role", TargetID: id, Summary: "created the role " + name,
			Details: details(map[string]any{"actions": actions})})
	})
	return connect.NewResponse(out), err
}

// UpdateRole changes a custom role, and with it what every grant of it allows.
func (s *Service) UpdateRole(ctx context.Context, req *connect.Request[accessv1.UpdateRoleRequest]) (
	*connect.Response[accessv1.Role], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, actions, err := roleInput(req.Msg.GetName(), req.Msg.GetActions())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	out := &accessv1.Role{Id: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
		Actions: actions}
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		if err := s.holdsAll(ctx, tx, c, tenant, actions); err != nil {
			return err
		}
		old, _, _ := roleActions(ctx, tx, tenant, id)
		err := tx.UpdateRole(ctx, tenant, store.Role{ID: id, Name: name, Description: out.Description,
			Actions: actions})
		if err != nil {
			return err
		}
		held, err := regrant(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if adds(old, actions) {
			if err := s.outgrown(ctx, tx, c, tenant, held); err != nil {
				return err
			}
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.updated",
			TargetKind: "role", TargetID: id, Summary: "changed the role " + name,
			Details: details(map[string]any{"actions": actions})})
	})
	return connect.NewResponse(out), err
}

// regrant stores every grant of a role again, for whoever follows the grants, and returns them.
func regrant(ctx context.Context, tx store.Tx, tenant, role string) ([]access.Grant, error) {
	grants, err := grantsOf(ctx, tx, tenant)
	if err != nil {
		return nil, err
	}
	var out []access.Grant
	for _, g := range grants {
		if g.Role != role {
			continue
		}
		if _, err := tx.PutGrant(ctx, tenant, g); err != nil {
			return nil, err
		}
		out = append(out, g.Grant)
	}
	return out, nil
}

// DeleteRole deletes a custom role nobody uses.
func (s *Service) DeleteRole(ctx context.Context, req *connect.Request[accessv1.DeleteRoleRequest]) (
	*connect.Response[accessv1.DeleteRoleResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.RolesManage, func(tx store.Tx) error {
		usage, err := tx.RoleUsage(ctx, tenant)
		if err != nil {
			return err
		}
		if usage[id] > 0 {
			return precondition("the role is still used by %d grants or invites", usage[id])
		}
		if err := tx.DeleteRole(ctx, tenant, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "role.deleted",
			TargetKind: "role", TargetID: id, Summary: "deleted a custom role"})
	})
	return connect.NewResponse(&accessv1.DeleteRoleResponse{}), err
}

// Sessions of people who sign in with their browser. A session is an access token for everywhere, kept in a cookie that
// no script can read, and made by a provider or with a password.

// SessionCookie is the cookie a session is kept in.
const SessionCookie = "argus_session"

// byProvider marks the tokens that are sessions, in front of the name of the provider that made them.
const byProvider = "provider:"

// sessionOf is the session of a request, or "".
func sessionOf(h http.Header) string {
	r := http.Request{Header: h}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

// HasSession tells whether a request carries a session, whatever it is worth.
func HasSession(h http.Header) bool { return sessionOf(h) != "" }

// OpenSession signs somebody in whom a provider told us about, and returns their session.
func (s *Service) OpenSession(ctx context.Context, provider string, l identity.Login, lasts time.Duration) (string,
	error) {
	if l.Subject == "" {
		return "", unauthenticated("the identity provider did not say who you are")
	}
	c, err := s.signIn(ctx, provider, l)
	if err != nil {
		return "", s.internal(err)
	}
	if err := s.bootstrap(ctx, c); err != nil {
		return "", s.internal(err)
	}
	raw, err := s.openFor(ctx, c.ID, byProvider+provider, "Signed in with "+provider, lasts)
	return raw, s.internal(err)
}

// isSession tells whether a token is a session.
func isSession(k store.Token) bool {
	return k.CreatedBy == byPassword || strings.HasPrefix(k.CreatedBy, byProvider)
}

// openFor makes a session for somebody, and clears away those of theirs that have ended.
func (s *Service) openFor(ctx context.Context, user, by, name string, lasts time.Duration) (string, error) {
	var raw string
	err := s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ks, err := tx.Tokens(ctx, "", user)
		if err != nil {
			return err
		}
		for _, k := range ks {
			if isSession(k) && k.ExpiresAt != nil && now().After(*k.ExpiresAt) {
				if err := tx.DeleteToken(ctx, k.ID); err != nil {
					return err
				}
			}
		}
		until := now().Add(lasts)
		_, raw, err = newToken(ctx, tx, store.Token{User: user, Name: name, CreatedBy: by, ExpiresAt: &until})
		return err
	})
	return raw, err
}

// CloseSession ends the session of a request, if it has one.
func (s *Service) CloseSession(ctx context.Context, h http.Header) error {
	raw := sessionOf(h)
	if raw == "" {
		return nil
	}
	k, _, err := s.readToken(ctx, raw)
	if err != nil || !isSession(k) {
		return nil //nolint:nilerr // a session that does not work has ended already
	}
	return s.internal(s.DB.Tx(ctx, store.Bind{Token: k.ID}, func(tx store.Tx) error {
		return tx.DeleteToken(ctx, k.ID)
	}))
}

// moveSession gives the session of a request, if it has one, to another person: the one its login now belongs to.
func (s *Service) moveSession(ctx context.Context, h http.Header, to string) error {
	raw := sessionOf(h)
	if raw == "" {
		return nil
	}
	k, _, err := s.readToken(ctx, raw)
	if err != nil {
		return err
	}
	return s.DB.Tx(ctx, store.Bind{User: to, Token: k.ID}, func(tx store.Tx) error {
		if err := tx.DeleteToken(ctx, k.ID); err != nil {
			return err
		}
		k.User = to
		return tx.InsertToken(ctx, k)
	})
}

// bySession is whoever signed in with a session. What they make lasts longer than it does.
func (s *Service) bySession(ctx context.Context, raw string) (caller, error) {
	k, u, err := s.readToken(ctx, raw)
	if err != nil {
		return caller{}, err
	}
	if k.CreatedBy == byPassword && k.Tenant == "" && s.Passwords {
		return caller{User: u}, nil
	}
	provider, ok := strings.CutPrefix(k.CreatedBy, byProvider)
	if !ok || k.Tenant != "" {
		return caller{}, errToken
	}
	c := caller{User: u}
	return c, s.DB.Tx(ctx, store.Bind{User: u.ID}, func(tx store.Tx) error {
		ls, err := tx.Logins(ctx, []string{u.ID})
		if i := slices.IndexFunc(ls, func(l store.Login) bool { return l.Provider == provider }); i >= 0 {
			c.Login = &ls[i]
			c.Email, c.Verified = ls[i].Email, u.Verified && ls[i].Email == u.Email
		}
		return err
	})
}

// Who calls: the holder of an access token, somebody with a password, somebody an identity provider knows, or whoever
// runs the program. A sign-in with a provider is a login of a person. The first one makes the person, unless they are
// here already, and the provider's groups put them in the teams that follow those.

// operatorID is the person who stands for whoever runs the program.
const operatorID = "operator"

// operatorName is what they are called until they choose a name.
const operatorName = "Owner"

// freshFor is how long a sign-in or the use of a token is not written down again.
const freshFor = time.Minute

// caller is who makes a call. Tenant is the one workspace their token opens, empty for all of theirs. Login is how they
// signed in, if they did with an identity provider. Maker is who made the token they call with. An operator can act for
// the person whose name is in acts, and declared marks a member whom an operator acts for.
type caller struct {
	store.User
	Tenant   string
	Maker    string
	Login    *store.Login
	Expires  *time.Time
	operator bool
	declared bool
	acts     string
}

// kind is whether the caller is a person or an agent.
func (c caller) kind() string {
	if c.Kind == store.Agent {
		return store.Agent
	}
	return store.Person
}

// bearer returns the bearer token of a call, or "".
func bearer(h http.Header) string {
	scheme, tok, ok := strings.Cut(h.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

// unauthenticated is an unauthenticated error.
func unauthenticated(why string) error {
	return connect.NewError(connect.CodeUnauthenticated, errors.New(why))
}

// authenticate says who makes a call and records that they were seen.
func (s *Service) authenticate(ctx context.Context, h http.Header) (caller, error) {
	if tok := bearer(h); strings.HasPrefix(tok, tokenPrefix) {
		c, err := s.byToken(ctx, tok)
		return c, s.internal(err)
	}
	if name, password, ok := basic(h); ok && s.Passwords {
		return s.byBasic(ctx, name, password)
	}
	if s.Operator != nil && s.Operator(h) {
		return s.operatorFor(ctx, h)
	}
	if tok := sessionOf(h); tok != "" {
		c, err := s.bySession(ctx, tok)
		return c, s.internal(err)
	}
	for _, p := range s.Providers {
		l, err := p.Identify(ctx, h)
		switch {
		case errors.Is(err, identity.ErrNotMine):
			continue
		case errors.Is(err, identity.ErrRefused):
			return caller{}, unauthenticated(err.Error())
		case err != nil:
			s.logger().ErrorContext(ctx, "the identity provider could not tell who calls", "provider", p.Name(),
				"err", err)
			return caller{}, connect.NewError(connect.CodeUnavailable, errors.New("signing in does not work right now"))
		case l.Subject == "":
			return caller{}, unauthenticated("the identity provider did not say who you are")
		}
		c, err := s.signIn(ctx, p.Name(), l)
		return c, s.internal(err)
	}
	return caller{}, unauthenticated("sign in first")
}

// theOperator is whoever runs the program. The first call of theirs makes the default workspace, which they own.
func (s *Service) theOperator(ctx context.Context) (caller, error) {
	c := caller{User: store.User{ID: operatorID, Name: operatorName}, operator: true}
	err := s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: operatorID}, func(tx store.Tx) error {
		users, err := tx.Users(ctx, []string{operatorID})
		if u, ok := users[operatorID]; ok {
			c.User = u
			return err
		}
		if err != nil {
			return err
		}
		if err := tx.UpsertUser(ctx, c.User); err != nil {
			return err
		}
		exists, err := tx.WorkspaceExists(ctx, scope.DefaultTenant)
		if err != nil || exists {
			return err
		}
		return createWorkspace(ctx, tx, c, scope.DefaultTenant, "Default")
	})
	if errors.Is(err, store.ErrExists) {
		err = nil
	}
	return c, s.internal(err)
}

// signIn finds or makes the person of a login. The login keeps only an address that the provider checked, since that
// address may decide later whose login another one is. What the provider says of them is written down when it changed,
// and otherwise at most once a minute.
func (s *Service) signIn(ctx context.Context, provider string, l identity.Login) (caller, error) {
	l.Email = strings.ToLower(strings.TrimSpace(l.Email))
	l.EmailVerified = l.EmailVerified && l.Email != ""
	now := store.Login{Provider: provider, Subject: l.Subject, Groups: l.Groups}
	if l.EmailVerified {
		now.Email = l.Email
	}
	var c caller
	fresh := false
	err := s.DB.Tx(ctx, store.Bind{}, func(tx store.Tx) error {
		had, u, err := s.personOf(ctx, tx, provider, l)
		if err != nil {
			return err
		}
		if now.Groups == nil {
			now.Groups = had.Groups
		}
		told := toldOf(u, l)
		now.User = u.ID
		c = caller{User: told, Login: &now}
		c.Email, c.Verified = l.Email, l.EmailVerified
		fresh = told == u && time.Since(had.LastSeen) < freshFor && had.Email == now.Email &&
			slices.Equal(had.Groups, now.Groups)
		if fresh {
			return nil
		}
		if err := tx.UpsertUser(ctx, told); err != nil {
			return err
		}
		return tx.PutLogin(ctx, now)
	})
	if err != nil || fresh || len(now.Groups) == 0 && l.Groups == nil {
		return c, err
	}
	return c, s.followAll(ctx, c.ID)
}

// toldOf is a person with what the provider says of them.
func toldOf(u store.User, l identity.Login) store.User {
	if l.EmailVerified || !u.Verified {
		u.Email, u.Verified = l.Email, l.EmailVerified
	}
	u.Name, u.Picture = cmp.Or(l.Name, u.Name), cmp.Or(l.Picture, u.Picture)
	return u
}

// personOf is the person of a login, with the login as it was last seen. A login nobody has yet belongs to the one
// person with its address when the provider checked the address and is trusted to say who has it, else to a new person,
// whose id follows from the login, so that two first requests at the same time make one person. Whoever added the
// person by hand may know a way in as them, so the first login ends those.
func (s *Service) personOf(ctx context.Context, tx store.Tx, provider string, l identity.Login) (
	store.Login, store.User, error) {
	had, err := tx.LoginOf(ctx, provider, l.Subject)
	if err == nil {
		users, err := tx.Users(ctx, []string{had.User})
		return had, users[had.User], err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return had, store.User{}, err
	}
	if l.EmailVerified && slices.Contains(s.Cfg.TrustEmail, provider) {
		u, first, err := s.known(ctx, tx, l.Email)
		if first {
			err = errors.Join(err, endOldWays(ctx, tx, u.ID))
		}
		if err != nil || u.ID != "" {
			return store.Login{}, u, err
		}
	}
	sum := sha256.Sum256([]byte(provider + "\x00" + l.Subject))
	return store.Login{}, store.User{ID: "p" + hex.EncodeToString(sum[:8]), Kind: store.Person}, nil
}

// known finds the one person with an address, and tells whether they never signed in with a provider: somebody added by
// hand, or somebody a trusted provider knows under the address. One that only another provider vouches for may have
// made it up. Two people with it say nothing.
func (s *Service) known(ctx context.Context, tx store.Tx, email string) (store.User, bool, error) {
	people, err := tx.PeopleByEmail(ctx, email)
	if err != nil {
		return store.User{}, false, err
	}
	var fit []store.User
	first := false
	for _, u := range people {
		logins, err := tx.Logins(ctx, []string{u.ID})
		if err != nil {
			return store.User{}, false, err
		}
		trusted := u.Verified && slices.ContainsFunc(logins, func(l store.Login) bool {
			return l.Email == email && slices.Contains(s.Cfg.TrustEmail, l.Provider)
		})
		if trusted || len(logins) == 0 {
			fit, first = append(fit, u), len(logins) == 0
		}
	}
	if len(fit) != 1 {
		return store.User{}, false, nil
	}
	return fit[0], first, nil
}

// endOldWays takes away the password and every token of somebody who signs in with a provider from now on. Whoever runs
// the program keeps theirs: nobody else gave them those.
func endOldWays(ctx context.Context, tx store.Tx, user string) error {
	if user == operatorID {
		return nil
	}
	if err := tx.Act(ctx, user); err != nil {
		return err
	}
	ws, err := tx.MyWorkspaces(ctx, user)
	if err != nil {
		return err
	}
	for _, w := range append(ws, store.Workspace{}) {
		if err := tx.DeleteTokensOf(ctx, w.Tenant, user); err != nil {
			return err
		}
	}
	return tx.DeletePassword(ctx, user)
}

// followAll puts somebody in the teams that follow their groups, in every workspace they are in.
func (s *Service) followAll(ctx context.Context, user string) error {
	return s.DB.Tx(ctx, store.Bind{User: user}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, user)
		if err != nil {
			return err
		}
		for _, w := range ws {
			if err := tx.Enter(ctx, w.Tenant); err != nil {
				return err
			}
			if err := s.follow(ctx, tx, w.Tenant, user); err != nil {
				return err
			}
		}
		return nil
	})
}

// follow puts a member in the teams of the bound workspace that follow a group of theirs, and takes them out of those
// that follow another.
func (s *Service) follow(ctx context.Context, tx store.Tx, tenant, user string) error {
	logins, err := tx.Logins(ctx, []string{user})
	if err != nil {
		return err
	}
	teams, err := tx.Teams(ctx, tenant)
	if err != nil {
		return err
	}
	for _, t := range teams {
		in, want := slices.Contains(t.Members, user), inGroup(logins, t.Group)
		if t.Group == "" || in == want {
			continue
		}
		change, verb, summary := tx.AddToTeam, "team.joined", "joined "
		if in {
			change, verb, summary = tx.RemoveFromTeam, "team.left", "left "
		}
		if err := change(ctx, tenant, t.ID, []string{user}); err != nil {
			return err
		}
		err := tx.Audit(ctx, tenant, store.AuditEvent{ActorID: user, Action: verb, TargetKind: "team", TargetID: t.ID,
			Summary: summary + t.Name + ", which follows a group", Details: details(map[string]any{"group": t.Group})})
		if err != nil {
			return err
		}
	}
	return nil
}

// inGroup tells whether one of somebody's logins is in a group, given as "<provider>:<group>".
func inGroup(logins []store.Login, group string) bool {
	provider, name, _ := strings.Cut(group, ":")
	return slices.ContainsFunc(logins, func(l store.Login) bool {
		return l.Provider == provider && slices.Contains(l.Groups, name)
	})
}

// fill gives a team that follows a group the members of the workspace who are in it. Team.Members are those it has.
func fill(ctx context.Context, tx store.Tx, tenant string, t store.Team) error {
	if t.Group == "" {
		return nil
	}
	ms, err := tx.Members(ctx, tenant)
	if err != nil {
		return err
	}
	var add, remove []string
	for _, m := range ms {
		logins, err := tx.Logins(ctx, []string{m.User.ID})
		if err != nil {
			return err
		}
		switch in := slices.Contains(t.Members, m.User.ID); {
		case !in && inGroup(logins, t.Group):
			add = append(add, m.User.ID)
		case in && !inGroup(logins, t.Group):
			remove = append(remove, m.User.ID)
		}
	}
	return errors.Join(tx.AddToTeam(ctx, tenant, t.ID, add), tx.RemoveFromTeam(ctx, tenant, t.ID, remove))
}

// groupName checks the group a team follows.
func groupName(group string) error {
	provider, name, _ := strings.Cut(group, ":")
	if group != "" && (provider == "" || name == "" || len(group) > 200) {
		return invalid("a group is written <provider>:<group>")
	}
	return nil
}

// What the program does by itself with people and rights: the invented team of the demo, and what
// happens to the roles on a namespace when it is cloned or erased.

// inventedID starts the ids of people the program made up. Nobody can sign in as one, and no list of people has them:
// they are only names on what the sample data says they did.
const inventedID = "x"

// isInvented tells whether an id is that of somebody the program made up.
func isInvented(id string) bool { return strings.HasPrefix(id, inventedID) }

// Invented is somebody the program makes up. Role is a built-in role, or curator or steward.
type Invented struct{ Name, Role string }

// staffRoles are the custom roles of the invented teams, which also show what a custom role is.
var staffRoles = map[string]store.Role{
	"curator": {Name: "Curator", Description: "Reviews and corrects entities and facts, and adds sources",
		Actions: []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun,
			access.FactsSuggest, access.ReviewDecide, access.SourcesUpload}},
	"steward": {Name: "Steward", Description: "Also edits the ontology, decides proposals and looks after the settings",
		Actions: []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun,
			access.FactsSuggest, access.ReviewDecide, access.SourcesUpload, access.OntologyEdit, access.SourcesDelete,
			access.RulesManage, access.SettingsManage}},
}

// Invent adds made-up people with a role on one namespace, or on the whole workspace when ns is empty. A name that
// somebody has is left out.
func (s *Service) Invent(ctx context.Context, tenant, ns string, people []Invented) error {
	return s.fill(ctx, tenant, ns, inventedID, people)
}

// Enlist adds made-up people as members like any other, for a demo of how several people work together.
func (s *Service) Enlist(ctx context.Context, tenant string, people []Invented) error {
	return s.fill(ctx, tenant, "", store.Person[:1], people)
}

// fill adds made-up people whose ids start with kind.
func (s *Service) fill(ctx context.Context, tenant, ns, kind string, people []Invented) error {
	if tenant == scope.DefaultTenant {
		if _, err := s.theOperator(ctx); err != nil {
			return err
		}
	}
	return s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		if err := tx.LockWorkspace(ctx, tenant); err != nil {
			return err
		}
		for _, p := range people {
			id, err := invent(ctx, tx, tenant, kind, p.Name)
			if err != nil {
				return err
			}
			if id == "" {
				continue
			}
			if err := s.employ(ctx, tx, tenant, ns, id, p.Role); err != nil {
				return err
			}
		}
		return nil
	})
}

// Introduce gives whoever runs the program the name they go by, unless they have one or somebody else does. From then
// on they are on the team of every namespace of the default workspace.
func (s *Service) Introduce(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	c, err := s.theOperator(ctx)
	if err != nil || name == "" || len(name) > 80 {
		return err
	}
	return s.DB.Tx(ctx, store.Bind{Tenant: scope.DefaultTenant, User: c.ID}, func(tx store.Tx) error {
		if had, err := tx.Handle(ctx, scope.DefaultTenant, c.ID); err != nil || had != "" {
			return err
		}
		if ok, err := tx.TakeHandle(ctx, scope.DefaultTenant, c.ID, name); err != nil || !ok {
			return err
		}
		c.Name = name
		return tx.UpsertUser(ctx, c.User)
	})
}

// nameEverywhere gives whoever runs the program their name in those of their workspaces that were made without it.
func (s *Service) nameEverywhere(ctx context.Context) error {
	c, err := s.theOperator(ctx)
	if err != nil {
		return err
	}
	var mine []store.Workspace
	err = s.DB.Tx(ctx, store.Bind{User: c.ID}, func(tx store.Tx) error {
		mine, err = tx.MyWorkspaces(ctx, c.ID)
		return err
	})
	for _, w := range mine {
		if err != nil {
			break
		}
		err = s.DB.Tx(ctx, store.Bind{Tenant: w.Tenant, User: c.ID}, func(tx store.Tx) error {
			return takeHandle(ctx, tx, w.Tenant, c.User)
		})
	}
	return err
}

// invent finds or makes somebody of a name who is made up, and returns "" when the name is that of a real person.
func invent(ctx context.Context, tx store.Tx, tenant, kind, name string) (string, error) {
	id, err := tx.HandleOwner(ctx, tenant, name)
	switch {
	case err != nil:
		return "", err
	case id != "" && !isInvented(id):
		return "", nil
	case id == "":
		id = kind + store.NewID()
	}
	_, _, err = tx.MembershipOf(ctx, tenant, id)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return id, err
	}
	u := store.User{ID: id, Name: name, Kind: store.Person}
	if err := tx.UpsertUser(ctx, u); err != nil {
		return "", err
	}
	member, _ := Builtin(RoleMember)
	return id, addMember(ctx, tx, tenant, u, member.ID, operatorID, member.Actions)
}

// employ gives somebody made up their role.
func (s *Service) employ(ctx context.Context, tx store.Tx, tenant, ns, user, role string) error {
	id, actions, err := staffRole(ctx, tx, tenant, role)
	if err != nil {
		return err
	}
	if ns == "" {
		return setWorkspaceRole(ctx, tx, tenant, user, id, operatorID, actions)
	}
	_, err = put(ctx, tx, tenant, operatorID, access.Grant{SubjectKind: access.SubjectUser, SubjectID: user, Role: id,
		Namespace: ns}, actions)
	return err
}

// staffRole finds the role of an invented team, and makes it when the workspace has none of that name.
func staffRole(ctx context.Context, tx store.Tx, tenant, name string) (string, []string, error) {
	if r, ok := Builtin(name); ok {
		return r.ID, r.Actions, nil
	}
	want, ok := staffRoles[name]
	if !ok {
		return "", nil, invalid("there is no role %q", name)
	}
	have, err := tx.Roles(ctx, tenant)
	if err != nil {
		return "", nil, err
	}
	if i := slices.IndexFunc(have, func(r store.Role) bool { return strings.EqualFold(r.Name, name) }); i >= 0 {
		return have[i].ID, have[i].Actions, nil
	}
	want.ID = "custom-" + store.NewID()[:8]
	return want.ID, want.Actions, tx.CreateRole(ctx, tenant, want)
}

// CopyNamespace gives everybody with a role on one namespace the same role on another, and returns how many there are.
// Whoever has a role on the other one already keeps it.
func (s *Service) CopyNamespace(ctx context.Context, tenant, from, to string) (int, error) {
	n := 0
	err := s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		grants, err := grantsOf(ctx, tx, tenant)
		if err != nil {
			return err
		}
		has := map[string]bool{}
		for _, g := range grants {
			if g.Namespace == to {
				has[g.SubjectKind+":"+g.SubjectID] = true
			}
		}
		for _, g := range grants {
			if g.Namespace != from || has[g.SubjectKind+":"+g.SubjectID] {
				continue
			}
			copied := g.Grant
			copied.ID, copied.Namespace = "", to
			if _, err := put(ctx, tx, tenant, g.CreatedBy, copied, g.Actions); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// NamespaceDeleted notes who had a namespace deleted, where there is a workspace to keep the note. by is the name that
// the change goes by.
func (s *Service) NamespaceDeleted(ctx context.Context, tenant, ns, by string) error {
	return s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		if _, err := tx.WorkspaceByID(ctx, tenant); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		id, err := tx.HandleOwner(ctx, tenant, by)
		if err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: cmp.Or(id, by, operatorID), Action: "namespace.deleted",
			TargetKind: "namespace", TargetID: ns, Summary: "deleted the namespace " + ns})
	})
}

// LeaveNamespace takes back every role on a namespace that is erased, and forgets the made-up people it leaves with
// nothing.
func (s *Service) LeaveNamespace(ctx context.Context, tenant, ns string) error {
	return s.DB.Tx(ctx, store.Bind{Tenant: tenant}, func(tx store.Tx) error {
		grants, err := tx.Grants(ctx, tenant)
		if err != nil {
			return err
		}
		busy, gone := map[string]bool{}, map[string]bool{}
		for _, g := range grants {
			switch {
			case g.Namespace == ns:
				if err := tx.DeleteNamespaceGrant(ctx, tenant, g.ID); err != nil {
					return err
				}
				gone[g.SubjectID] = true
			case g.Role != RoleMember:
				busy[g.SubjectID] = true
			}
		}
		for id := range gone {
			if !isInvented(id) || busy[id] {
				continue
			}
			if err := errors.Join(tx.DeleteGrantsOf(ctx, tenant, access.SubjectUser, id),
				tx.RemoveMember(ctx, tenant, id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Teams of a workspace.

// ListTeams lists a workspace's teams.
func (s *Service) ListTeams(ctx context.Context, req *connect.Request[accessv1.ListTeamsRequest]) (
	*connect.Response[accessv1.ListTeamsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListTeamsResponse{}
	err = s.inTenant(ctx, c, req.Msg.GetTenant(), access.WorkspaceRead, func(tx store.Tx) error {
		ts, err := tx.Teams(ctx, req.Msg.GetTenant())
		for _, t := range ts {
			out.Teams = append(out.Teams, teamOut(t))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// findTeam reads one team.
func findTeam(ctx context.Context, tx store.Tx, tenant, id string) (*accessv1.Team, error) {
	ts, err := tx.Teams(ctx, tenant)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t.ID == id {
			return teamOut(t), nil
		}
	}
	return nil, store.ErrNotFound
}

// teamName checks a team name.
func teamName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 60 {
		return "", invalid("a team needs a name of 1 to 60 characters")
	}
	return name, nil
}

// CreateTeam makes a team, optionally with members.
func (s *Service) CreateTeam(ctx context.Context, req *connect.Request[accessv1.CreateTeamRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, err := teamName(req.Msg.GetName())
	if err == nil {
		err = groupName(req.Msg.GetGroup())
	}
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), slug(name)
	if id == "" {
		id = store.NewID()
	}
	if req.Msg.GetGroup() != "" && len(req.Msg.GetMemberIds()) > 0 {
		return nil, invalid("a team has the members of a group or those it is given, not both")
	}
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		team := store.Team{ID: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
			Group: req.Msg.GetGroup()}
		if err := tx.CreateTeam(ctx, tenant, team); err != nil {
			return err
		}
		if err := tx.AddToTeam(ctx, tenant, id, req.Msg.GetMemberIds()); err != nil {
			return err
		}
		if err := fill(ctx, tx, tenant, team); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.created",
			TargetKind: "team", TargetID: id, Summary: "created the team " + name,
			Details: details(map[string]any{"members": req.Msg.GetMemberIds()})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// UpdateTeam changes a team's name, its description and the group it follows.
func (s *Service) UpdateTeam(ctx context.Context, req *connect.Request[accessv1.UpdateTeamRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	name, err := teamName(req.Msg.GetName())
	if err == nil {
		err = groupName(req.Msg.GetGroup())
	}
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		old, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		team := store.Team{ID: id, Name: name, Description: strings.TrimSpace(req.Msg.GetDescription()),
			Group: req.Msg.GetGroup(), Members: old.GetMemberIds()}
		if team.Group != old.GetGroup() && team.Group != "" {
			if err := s.mayJoin(ctx, tx, c, tenant, []string{id}); err != nil {
				return err
			}
		}
		if err := errors.Join(tx.UpdateTeam(ctx, tenant, team), fill(ctx, tx, tenant, team)); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.updated",
			TargetKind: "team", TargetID: id, Summary: "updated the team " + name,
			Details: details(map[string]any{"group": team.Group})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// orNotFound is err, or ErrNotFound when nothing failed but nothing matched.
func orNotFound(err error) error {
	if err != nil {
		return err
	}
	return store.ErrNotFound
}

// DeleteTeam deletes a team and its grants.
func (s *Service) DeleteTeam(ctx context.Context, req *connect.Request[accessv1.DeleteTeamRequest]) (
	*connect.Response[accessv1.DeleteTeamResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		t, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if err := tx.DeleteGrantsOf(ctx, tenant, access.SubjectTeam, id); err != nil {
			return err
		}
		if err := tx.DeleteTeam(ctx, tenant, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.deleted",
			TargetKind: "team", TargetID: id, Summary: "deleted the team " + t.Name})
	})
	return connect.NewResponse(&accessv1.DeleteTeamResponse{}), err
}

// mayJoin fails unless the caller holds everything the teams do, since whoever is put in a team gets its rights.
func (s *Service) mayJoin(ctx context.Context, tx store.Tx, c caller, tenant string, teams []string) error {
	if len(teams) == 0 {
		return nil
	}
	grants, err := tx.GrantsOf(ctx, tenant, teams)
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.SubjectKind != access.SubjectTeam {
			continue
		}
		if _, err := s.mayGive(ctx, tx, c, tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	return nil
}

// joining is what some people gain when they are put in a team, before they are.
func (s *Service) joining(ctx context.Context, tx store.Tx, tenant, team string, add []string) ([]access.Grant,
	error) {
	grants, err := tx.GrantsOf(ctx, tenant, []string{team})
	if err != nil {
		return nil, err
	}
	var got []access.Grant
	for _, g := range grants {
		more, err := s.gaining(ctx, tx, tenant, add, g.Grant)
		if err != nil {
			return nil, err
		}
		got = append(got, more...)
	}
	return got, nil
}

// SetTeamMembers adds and removes members of a team.
func (s *Service) SetTeamMembers(ctx context.Context, req *connect.Request[accessv1.SetTeamMembersRequest]) (
	*connect.Response[accessv1.Team], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	var out *accessv1.Team
	err = s.inTenant(ctx, c, tenant, access.MembersManage, func(tx store.Tx) error {
		t, err := findTeam(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if t.GetGroup() != "" {
			return precondition("%s follows a group of the identity provider, which decides who is in it", t.GetName())
		}
		if len(req.Msg.GetAdd()) > 0 {
			if err := s.mayJoin(ctx, tx, c, tenant, []string{id}); err != nil {
				return err
			}
		}
		got, err := s.joining(ctx, tx, tenant, id, req.Msg.GetAdd())
		if err != nil {
			return err
		}
		if err := tx.AddToTeam(ctx, tenant, id, req.Msg.GetAdd()); err != nil {
			return err
		}
		if err := s.outgrown(ctx, tx, c, tenant, got); err != nil {
			return err
		}
		if err := tx.RemoveFromTeam(ctx, tenant, id, req.Msg.GetRemove()); err != nil {
			return err
		}
		err = tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "team.members_changed",
			TargetKind: "team", TargetID: id, Summary: "changed the members of " + t.Name,
			Details: details(map[string]any{"added": req.Msg.GetAdd(), "removed": req.Msg.GetRemove()})})
		if err != nil {
			return err
		}
		out, err = findTeam(ctx, tx, tenant, id)
		return err
	})
	return connect.NewResponse(out), err
}

// Access tokens: how agents call, and people without an identity provider. A token is argus_<id>_<secret>, and only a
// hash of it is kept. Most work in one workspace. One that a person made for everywhere works in all of theirs.

// tokenPrefix starts every access token, so that a scanner for leaked secrets knows one.
const tokenPrefix = "argus_"

// maxTokenDays is the longest time an expiring token can be given.
const maxTokenDays = 3650

// errToken refuses a token without saying what is wrong with it.
var errToken = unauthenticated("this access token does not work: it is wrong, expired or revoked")

// hashOf is what is kept of a token.
func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// readToken finds a token that works, and whose it is.
func (s *Service) readToken(ctx context.Context, raw string) (store.Token, store.User, error) {
	id, _, ok := strings.Cut(strings.TrimPrefix(raw, tokenPrefix), "_")
	if !ok || id == "" {
		return store.Token{}, store.User{}, errToken
	}
	var k store.Token
	var u store.User
	err := s.DB.Tx(ctx, store.Bind{Token: id}, func(tx store.Tx) error {
		var err error
		if k, err = tx.TokenByID(ctx, id); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(k.Hash), []byte(hashOf(raw))) != 1 ||
			(k.ExpiresAt != nil && !now().Before(*k.ExpiresAt)) {
			return errToken
		}
		users, err := tx.Users(ctx, []string{k.User})
		if u = users[k.User]; err != nil || (k.UsedAt != nil && time.Since(*k.UsedAt) < freshFor) {
			return err
		}
		return errors.Join(tx.UseToken(ctx, id), tx.UpsertUser(ctx, u))
	})
	if errors.Is(err, store.ErrNotFound) {
		err = errToken
	}
	return k, u, err
}

// byToken is the holder of an access token. One for a single workspace proves no address, so it answers no invites.
func (s *Service) byToken(ctx context.Context, raw string) (caller, error) {
	k, u, err := s.readToken(ctx, raw)
	if err != nil {
		return caller{}, err
	}
	u.Verified = u.Verified && k.Tenant == ""
	return caller{User: u, Tenant: k.Tenant, Maker: k.CreatedBy, Expires: k.ExpiresAt}, nil
}

// expiry is when a token made now for some days ends, nil for never. A token never outlives the one it is made with.
func expiry(c caller, days int32) (*time.Time, error) {
	if days < 0 || days > maxTokenDays {
		return nil, invalid("a token lasts 1 to %d days, or 0 for one that does not expire", maxTokenDays)
	}
	if days == 0 {
		return c.Expires, nil
	}
	at := now().Add(time.Duration(days) * 24 * time.Hour)
	if c.Expires != nil && c.Expires.Before(at) {
		return c.Expires, nil
	}
	return &at, nil
}

// newToken stores a new token and returns it, the one time it is known.
func newToken(ctx context.Context, tx store.Tx, k store.Token) (store.Token, string, error) {
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	k.ID = store.NewID()
	raw := tokenPrefix + k.ID + "_" + hex.EncodeToString(secret)
	k.Hash = hashOf(raw)
	if err := tx.InsertToken(ctx, k); err != nil {
		return k, "", err
	}
	k, err := tx.TokenByID(ctx, k.ID)
	return k, raw, err
}

// tokenOut converts a token.
func tokenOut(k store.Token) *accessv1.Token {
	out := &accessv1.Token{Id: k.ID, Tenant: k.Tenant, UserId: k.User, Name: k.Name, CreatedBy: k.CreatedBy,
		CreatedAt: timestamppb.New(k.CreatedAt)}
	if k.ExpiresAt != nil {
		out.ExpiresAt = timestamppb.New(*k.ExpiresAt)
	}
	if k.UsedAt != nil {
		out.LastUsedAt = timestamppb.New(*k.UsedAt)
	}
	return out
}

// about runs fn for a call about a member: the caller themselves, or anybody for whoever manages people.
func (s *Service) about(ctx context.Context, c caller, tenant, user string, fn func(store.Tx, string) error) error {
	action := access.MembersManage
	if user == "" || user == c.ID {
		action, user = access.WorkspaceRead, c.ID
	}
	return s.inTenant(ctx, c, tenant, action, func(tx store.Tx) error {
		if _, _, err := tx.MembershipOf(ctx, tenant, user); err != nil {
			return err
		}
		return fn(tx, user)
	})
}

// ListTokens lists the tokens of a member that work in a workspace, and to a person also their own that work
// everywhere.
func (s *Service) ListTokens(ctx context.Context, req *connect.Request[accessv1.ListTokensRequest]) (
	*connect.Response[accessv1.ListTokensResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, out := req.Msg.GetTenant(), &accessv1.ListTokensResponse{}
	err = s.about(ctx, c, tenant, req.Msg.GetUserId(), func(tx store.Tx, user string) error {
		ks, err := tx.Tokens(ctx, tenant, user)
		if err == nil && user == c.ID && c.Tenant == "" {
			var all []store.Token
			all, err = tx.Tokens(ctx, "", user)
			ks = append(ks, all...)
		}
		for _, k := range ks {
			out.Tokens = append(out.Tokens, tokenOut(k))
		}
		return err
	})
	return connect.NewResponse(out), err
}

// CreateToken makes a token for the caller, or for somebody they manage.
func (s *Service) CreateToken(ctx context.Context, req *connect.Request[accessv1.CreateTokenRequest]) (
	*connect.Response[accessv1.CreateTokenResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if len(name) > 80 {
		return nil, invalid("the name of a token has at most 80 characters")
	}
	until, err := expiry(c, m.GetExpiresInDays())
	if err != nil {
		return nil, err
	}
	out := &accessv1.CreateTokenResponse{}
	err = s.about(ctx, c, m.GetTenant(), m.GetUserId(), func(tx store.Tx, user string) error {
		if err := s.mayIssue(ctx, tx, c, m.GetTenant(), user); err != nil {
			return err
		}
		k := store.Token{Tenant: m.GetTenant(), User: user, Name: name, CreatedBy: c.ID, ExpiresAt: until}
		if user == c.ID {
			k.CreatedBy = cmp.Or(c.Maker, c.ID)
		}
		if m.GetEverywhere() {
			if user != c.ID || c.Tenant != "" || c.operator {
				return denied("a token for every workspace is only for oneself, and needs a sign-in for all of them")
			}
			k.Tenant = ""
		}
		k, raw, err := newToken(ctx, tx, k)
		if err != nil {
			return err
		}
		out.Token, out.Secret = tokenOut(k), raw
		return tx.Audit(ctx, m.GetTenant(), store.AuditEvent{ActorID: c.ID, Action: "token.created", TargetKind: "user",
			TargetID: user, Summary: "made an access token for " + nameOf(ctx, tx, user),
			Details: details(map[string]any{"token": k.ID, "name": name, "expires_at": until,
				"everywhere": k.Tenant == ""})})
	})
	return connect.NewResponse(out), err
}

// mayIssue fails unless the caller may make a token for somebody. Whoever holds it acts as them, so the caller needs
// every right they have. A person who signs in makes their own, and an agent makes none for itself, or revoking the one
// it was given would not stop it.
func (s *Service) mayIssue(ctx context.Context, tx store.Tx, c caller, tenant, user string) error {
	if user == c.ID && !c.operator {
		if c.Kind == store.Agent {
			return denied("an agent cannot make tokens for itself")
		}
		return nil
	}
	logins, err := tx.Logins(ctx, []string{user})
	if err != nil {
		return err
	}
	if len(logins) > 0 {
		return denied("they sign in themselves, and only they can make a token for themselves")
	}
	role, teams, err := tx.MembershipOf(ctx, tenant, user)
	if err != nil {
		return err
	}
	if _, err := s.mayGive(ctx, tx, c, tenant, "", role); err != nil {
		return err
	}
	grants, err := tx.GrantsOf(ctx, tenant, []string{user})
	if err != nil {
		return err
	}
	for _, g := range grants {
		if _, err := s.mayGive(ctx, tx, c, tenant, g.Namespace, g.Role); err != nil {
			return err
		}
	}
	return s.mayJoin(ctx, tx, c, tenant, teams)
}

// maker is somebody who gave rights away before, as a caller, to find out what they may give now.
func (s *Service) maker(id string) caller {
	return caller{User: store.User{ID: id}, operator: s.Operator != nil && id == operatorID}
}

// outgrown ends the tokens of whoever just got some roles that were made by people who could not give those roles.
// Whoever made a token may have kept a copy, and must not get more with it than they had.
func (s *Service) outgrown(ctx context.Context, tx store.Tx, c caller, tenant string, got []access.Grant) error {
	if len(got) == 0 {
		return nil
	}
	teams, err := tx.Teams(ctx, tenant)
	if err != nil {
		return err
	}
	for _, g := range got {
		users := []string{g.SubjectID}
		if g.SubjectKind == access.SubjectTeam {
			users = nil
			if i := slices.IndexFunc(teams, func(t store.Team) bool { return t.ID == g.SubjectID }); i >= 0 {
				users = teams[i].Members
			}
		}
		for _, user := range users {
			if err := s.outgrownBy(ctx, tx, c, tenant, user, g); err != nil {
				return err
			}
		}
	}
	return nil
}

// outgrownBy ends the tokens of one person whose makers could not give them a role.
func (s *Service) outgrownBy(ctx context.Context, tx store.Tx, c caller, tenant, user string, g access.Grant) error {
	ks, err := tx.Tokens(ctx, tenant, user)
	if err != nil {
		return err
	}
	for _, k := range ks {
		if k.CreatedBy == user {
			continue
		}
		_, err := s.mayGive(ctx, tx, s.maker(k.CreatedBy), tenant, g.Namespace, g.Role)
		if err == nil {
			continue
		}
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			return err
		}
		err = errors.Join(tx.DeleteToken(ctx, k.ID), tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID,
			Action: "token.revoked", TargetKind: "user", TargetID: user, Summary: "ended an access token of " +
				nameOf(ctx, tx, user) + ", whose maker may not give their new role",
			Details: details(map[string]any{"token": k.ID, "name": k.Name})}))
		if err != nil {
			return err
		}
	}
	return nil
}

// RevokeToken ends a token: one's own, or one that works in a workspace whose people the caller manages.
func (s *Service) RevokeToken(ctx context.Context, req *connect.Request[accessv1.RevokeTokenRequest]) (
	*connect.Response[accessv1.RevokeTokenResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	tenant, id := req.Msg.GetTenant(), req.Msg.GetId()
	err = s.inTenant(ctx, c, tenant, access.WorkspaceRead, func(tx store.Tx) error {
		k, err := tx.TokenByID(ctx, id)
		if err != nil || (k.Tenant != tenant && (k.Tenant != "" || c.Tenant != "" || k.User != c.ID)) {
			return orNotFound(err)
		}
		if k.User != c.ID {
			if err := s.require(ctx, tx, c, tenant, "", access.MembersManage); err != nil {
				return err
			}
		}
		if err := tx.DeleteToken(ctx, id); err != nil {
			return err
		}
		return tx.Audit(ctx, tenant, store.AuditEvent{ActorID: c.ID, Action: "token.revoked", TargetKind: "user",
			TargetID: k.User, Summary: "revoked an access token of " + nameOf(ctx, tx, k.User),
			Details: details(map[string]any{"token": id, "name": k.Name})})
	})
	return connect.NewResponse(&accessv1.RevokeTokenResponse{}), err
}

// ListLogins lists how a member signs in.
func (s *Service) ListLogins(ctx context.Context, req *connect.Request[accessv1.ListLoginsRequest]) (
	*connect.Response[accessv1.ListLoginsResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ListLoginsResponse{}
	err = s.about(ctx, c, req.Msg.GetTenant(), req.Msg.GetUserId(), func(tx store.Tx, user string) error {
		ls, err := tx.Logins(ctx, []string{user})
		for _, l := range ls {
			out.Logins = append(out.Logins, &accessv1.Login{Provider: l.Provider, Email: l.Email,
				LastSeenAt: timestamppb.New(l.LastSeen)})
		}
		return err
	})
	return connect.NewResponse(out), err
}

// LinkLogin gives the caller's sign-in to the person whose access token they hold, so that somebody who was added by
// hand can sign in from now on. The caller must be nobody yet: two people who both work here are never made one.
func (s *Service) LinkLogin(ctx context.Context, req *connect.Request[accessv1.LinkLoginRequest]) (
	*connect.Response[accessv1.LinkLoginResponse], error) {
	c, err := s.authenticate(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if c.Login == nil {
		return nil, precondition("sign in with your identity provider first, then give the token")
	}
	k, u, err := s.readToken(ctx, req.Msg.GetToken())
	if err != nil {
		return nil, s.internal(err)
	}
	if u.Kind == store.Agent || u.ID == c.ID {
		return nil, invalid("this is not the access token of another person")
	}
	if k.ExpiresAt != nil {
		return nil, denied("this access token ends and a sign-in does not: ask for one without an end")
	}
	err = s.DB.Tx(ctx, store.Bind{User: c.ID}, func(tx store.Tx) error {
		ws, err := tx.MyWorkspaces(ctx, c.ID)
		if err == nil && len(ws) > 0 {
			err = precondition("you are a member of a workspace already, as somebody else")
		}
		return err
	})
	if err == nil {
		err = s.DB.Tx(ctx, store.Bind{Tenant: k.Tenant, User: u.ID}, func(tx store.Tx) error {
			return link(ctx, tx, c, k, u)
		})
	}
	if err == nil {
		err = s.moveSession(ctx, req.Header(), u.ID)
	}
	if err == nil {
		err = s.followAll(ctx, u.ID)
	}
	return connect.NewResponse(&accessv1.LinkLoginResponse{User: userOut(u)}), s.internal(err)
}

// link moves the caller's login to the holder of a token. A token for one workspace may have been made by somebody who
// manages people there, so it proves nothing about a person who signs in already or who is in other workspaces. The
// first login of a person ends the ways in that they had before.
func link(ctx context.Context, tx store.Tx, c caller, k store.Token, u store.User) error {
	logins, err := tx.Logins(ctx, []string{u.ID})
	if err != nil {
		return err
	}
	if k.Tenant != "" {
		ws, err := tx.MyWorkspaces(ctx, u.ID)
		if err != nil {
			return err
		}
		other := slices.ContainsFunc(ws, func(w store.Workspace) bool { return w.Tenant != k.Tenant })
		if len(logins) > 0 || other {
			return denied("this takes a token for every workspace, which only the person can make")
		}
		err = tx.Audit(ctx, k.Tenant, store.AuditEvent{ActorID: u.ID, Action: "login.linked", TargetKind: "user",
			TargetID: u.ID, Summary: "signs in with " + c.Login.Provider + " from now on"})
		if err != nil {
			return err
		}
	}
	if len(logins) == 0 {
		if err := endOldWays(ctx, tx, u.ID); err != nil {
			return err
		}
	}
	if c.Verified {
		u.Email, u.Verified = c.Email, true
		if err := tx.UpsertUser(ctx, u); err != nil {
			return err
		}
	}
	l := *c.Login
	l.User = u.ID
	return tx.PutLogin(ctx, l)
}

// Me, workspaces and the role helpers every other call uses.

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
	if b, ok := Builtin(role); ok {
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
	if role == RoleOwner {
		if mine, err := isOwner(ctx, tx, c, tenant); err != nil || !mine {
			return nil, cmp.Or(err, denied("only an owner can make someone an owner"))
		}
	}
	scoped := ScopedActions(actions, ns != "")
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
	return role == RoleOwner, err
}

// put stores the grant of a role with what the role allows on its scope.
func put(ctx context.Context, tx store.Tx, tenant, by string, g access.Grant, actions []string) (store.Grant, error) {
	g.Actions = ScopedActions(actions, g.Namespace != "")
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
// the name they were given, with a number when it is taken. The operator gets one once they are named.
func takeHandle(ctx context.Context, tx store.Tx, tenant string, u store.User) error {
	had, err := tx.Handle(ctx, tenant, u.ID)
	if err != nil || had != "" || u.ID == operatorID && (u.Name == "" || u.Name == operatorName) {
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
		return w.Tenant == scope.DefaultTenant && w.MyRole == RoleOwner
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
		return m.User.ID == c.ID || m.Role == RoleOwner && m.User.ID != operatorID
	}) {
		return false, err
	}
	owner, _ := Builtin(RoleOwner)
	if err := addMember(ctx, tx, scope.DefaultTenant, c.User, RoleOwner, c.ID, owner.Actions); err != nil {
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
	owner, _ := Builtin(RoleOwner)
	if err := addMember(ctx, tx, tenant, c.User, RoleOwner, c.ID, owner.Actions); err != nil {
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
		w.MyRole = RoleOwner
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

// Policy is what a role means: the built-in roles, and which actions of the catalogue (ports/access) a role
// gives on a namespace.

// Role is a named set of actions.
type Role struct {
	ID          string
	Name        string
	Description string
	Actions     []string
	Builtin     bool
	Rank        int
}

// Built-in role ids, highest first.
const (
	RoleOwner       = "owner"
	RoleAdmin       = "admin"
	RoleEditor      = "editor"
	RoleReviewer    = "reviewer"
	RoleContributor = "contributor"
	RoleViewer      = "viewer"
	RoleMember      = "member"
)

// viewer, contributor, reviewer, editor and admin each add to the role below.
var (
	viewer      = []string{access.WorkspaceRead, access.OntologyRead, access.AskQuery, access.ExportRun}
	contributor = append(slices.Clone(viewer), access.FactsSuggest)
	reviewer    = append(slices.Clone(contributor), access.ReviewDecide)
	editor      = append(slices.Clone(reviewer), access.OntologyEdit, access.SourcesUpload, access.SourcesDelete,
		access.RulesManage)
	admin = append(slices.Clone(editor), access.SettingsManage, access.MembersManage, access.RolesManage,
		access.AuditRead)
)

// builtins are the roles, highest first. The actions of an owner are filled in by Builtins.
var builtins = []Role{
	{ID: RoleOwner, Name: "Owner", Builtin: true, Rank: 6,
		Description: "Everything, including deleting the workspace. A workspace always keeps one."},
	{ID: RoleAdmin, Name: "Admin", Builtin: true, Rank: 5, Actions: admin,
		Description: "Everything but deleting the workspace: people, roles, settings and all knowledge work"},
	{ID: RoleEditor, Name: "Editor", Builtin: true, Rank: 4, Actions: editor,
		Description: "Add sources, edit the ontology, review and write automations"},
	{ID: RoleReviewer, Name: "Reviewer", Builtin: true, Rank: 3, Actions: reviewer,
		Description: "Review the agents' output and read everything"},
	{ID: RoleContributor, Name: "Contributor", Builtin: true, Rank: 2, Actions: contributor,
		Description: "Read, ask, and suggest facts that wait for a person"},
	{ID: RoleViewer, Name: "Viewer", Builtin: true, Rank: 1, Actions: viewer,
		Description: "Read, ask and export"},
	{ID: RoleMember, Name: "Member", Builtin: true, Rank: 0, Actions: []string{access.WorkspaceRead},
		Description: "Only what a role on a namespace or a team gives"},
}

// Builtins are the roles every workspace has, highest first. An owner has every action there is.
func Builtins() []Role {
	out := slices.Clone(builtins)
	all := access.Catalogue()
	out[0].Actions = make([]string, len(all))
	for i, a := range all {
		out[0].Actions[i] = a.ID
	}
	return out
}

// Builtin finds a built-in role.
func Builtin(id string) (Role, bool) {
	all := Builtins()
	i := slices.IndexFunc(all, func(r Role) bool { return r.ID == id })
	if i < 0 {
		return Role{}, false
	}
	return all[i], true
}

// ValidActions reports the first id that is not in the catalogue, or "" when all are.
func ValidActions(ids []string) string {
	for _, id := range ids {
		if _, ok := access.ActionByID(id); !ok {
			return id
		}
	}
	return ""
}

// ScopedActions keeps the actions that mean something on a namespace when the grant is on one.
func ScopedActions(actions []string, onNamespace bool) []string {
	if !onNamespace {
		return slices.Clone(actions)
	}
	out := make([]string, 0, len(actions))
	for _, id := range actions {
		if a, ok := access.ActionByID(id); ok && !a.WorkspaceOnly {
			out = append(out, id)
		}
	}
	return out
}

// Guard asks the access domain about every request, whichever way it comes in: as a call, for a file or
// from an agent that runs a tool. A request is asked about once per right, in the scope it really works in, and one
// that stays open is asked about again while it runs.

// recheck is how often a request that is still running is asked about.
const recheck = 30 * time.Second

// Guard answers for the requests of one process. Again is how often one that stays open is asked about, half a minute
// when zero.
type Guard struct {
	Access *Service
	Again  time.Duration
}

// Guard is what the calls over the contracts ask, too.
var (
	_ access.Authenticator = (*Guard)(nil)
	_ access.Authorizer    = (*Guard)(nil)
)

// right is an action on a namespace.
type right struct{ namespace, action string }

// answer is what the access domain said about a right.
type answer struct {
	ok  bool
	why string
}

// request is what is known about one request: who makes it, and what they were asked about.
type request struct {
	header http.Header
	mu     sync.Mutex
	found  *Found
	known  map[right]answer
}

// requestKey is the context key of the request.
type requestKey struct{}

// of is the request of a context, nil when it came in without the guard.
func of(ctx context.Context) *request {
	r, _ := ctx.Value(requestKey{}).(*request)
	return r
}

// Wrap has every request of next known to the guard. It refuses nothing itself: who serves a request asks.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := &request{header: r.Header.Clone(), known: map[right]answer{}}
		ctx, stop := g.watch(context.WithValue(r.Context(), requestKey{}, req), req)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Who says who makes the request of a context, in the workspace the request names.
func (g *Guard) Who(ctx context.Context) (Found, error) {
	req := of(ctx)
	if req == nil {
		return Found{}, connect.NewError(connect.CodeUnauthenticated, errors.New("sign in first"))
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	return g.who(ctx, req)
}

// who is Who for a caller that holds the lock.
func (g *Guard) who(ctx context.Context, req *request) (Found, error) {
	if req.found != nil {
		return *req.found, nil
	}
	f, err := g.Access.Find(ctx, req.header)
	if err == nil {
		req.found = &f
	}
	return f, err
}

// May answers whether the request of a context may take an action in a scope, and says why not.
func (g *Guard) May(ctx context.Context, action string, s scope.Scope) (bool, string, error) {
	req := of(ctx)
	if req == nil {
		return false, "sign in first", nil
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	f, err := g.who(ctx, req)
	if err != nil {
		return false, "", err
	}
	if s.Tenant != f.Tenant && action != access.Anyone {
		return false, "you were let in to the workspace " + f.Tenant + ": name another one in the " +
			TenantHeader + " header", nil
	}
	k := right{s.Namespace, action}
	if a, ok := req.known[k]; ok {
		return a.ok, a.why, nil
	}
	var a answer
	if a.ok, a.why, err = g.Access.May(ctx, f, s.Namespace, action); err == nil {
		req.known[k] = a
	}
	return a.ok, a.why, err
}

// OnlyThere tells whether the request of a context is for a namespace that is there already. Any other request may name
// a new one: reading in it finds nothing, and writing makes it.
func (g *Guard) OnlyThere(ctx context.Context) bool {
	req := of(ctx)
	return req != nil && req.header.Get(ThereHeader) != ""
}

// Enter lets the request of a context into a namespace of its workspace, when it may take an action there. What is
// asked further on goes to the guard too, about the same caller.
func (g *Guard) Enter(ctx context.Context, namespace, action string) (context.Context, Found, error) {
	f, err := g.Who(ctx)
	if err != nil {
		return ctx, f, err
	}
	s, err := scope.New(f.Tenant, namespace)
	if err != nil {
		return ctx, f, connect.NewError(connect.CodeInvalidArgument, err)
	}
	ok, why, err := g.May(ctx, action, s)
	if err != nil {
		return ctx, f, err
	}
	if !ok {
		return ctx, f, connect.NewError(connect.CodePermissionDenied, errors.New(why))
	}
	return scope.With(access.WithAuthorizer(access.WithPrincipal(ctx, Principal(f)), g), s), f, nil
}

// Authenticate names the caller to the rest of the program. Somebody who proved who they are is a person, or an agent
// for whom the same holds: what belongs to one of them is out of reach for the others. Whoever runs the program says
// whom they act for.
func (g *Guard) Authenticate(ctx context.Context, _ http.Header) (access.Principal, error) {
	f, err := g.Who(ctx)
	if err != nil {
		return access.Principal{}, err
	}
	return Principal(f), nil
}

// Principal is somebody as the rest of the program sees them.
func Principal(f Found) access.Principal {
	p := access.Principal{Subject: f.Name, Kind: f.Kind, Tenant: f.Tenant, Unverified: !f.Signed}
	if !f.Signed && p.Subject == "" {
		p.Subject = "local"
	}
	return p
}

// Check answers for a call.
func (g *Guard) Check(ctx context.Context, _ access.Principal, action string, r access.Resource) (bool, string,
	error) {
	return g.May(ctx, action, scope.Scope{Tenant: r.Tenant, Namespace: r.Namespace})
}

// watch is a context that ends once a request has lost a right it was let in with. An access domain that does not
// answer ends nothing. The caller stops the asking when the request is over.
func (g *Guard) watch(ctx context.Context, req *request) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	every := g.Again
	if every <= 0 {
		every = recheck
	}
	var next *time.Timer
	var mu sync.Mutex
	ask := func() {
		if err := g.still(ctx, req); err != nil {
			cancel(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() == nil {
			next.Reset(every)
		}
	}
	mu.Lock()
	next = time.AfterFunc(every, ask)
	mu.Unlock()
	return ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		next.Stop()
		cancel(nil)
	}
}

// still asks afresh about every right a request was given, and returns the refusal of the first that is gone.
func (g *Guard) still(ctx context.Context, req *request) error {
	req.mu.Lock()
	defer req.mu.Unlock()
	if req.found == nil {
		return nil
	}
	f, err := g.Access.Find(ctx, req.header)
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return err
	}
	if err != nil {
		return nil
	}
	for k, was := range req.known {
		if !was.ok {
			continue
		}
		ok, why, err := g.Access.May(ctx, f, k.namespace, k.action)
		if err == nil && !ok {
			return errors.New(why)
		}
	}
	req.found = &f
	return nil
}

// Follow tells a host's copy of the grants (access.Follower) about their changes. A change is kept in the
// transaction that makes it, so none is lost, and only the newest of each grant is sent. One that fails is tried again
// later. Until a workspace has none left, whoever decides is told that the copy is behind (access.Question.Synced).

const (
	// batch is the most changes one pass sends.
	batch = 20
	// every is how long a pass that found nothing waits before the next.
	every = time.Second
)

// Relay sends the changes in DB to To.
type Relay struct {
	DB store.Store
	To access.Follower
}

// Run sends changes until ctx ends.
func (r Relay) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := r.Once(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "could not send the changes of grants", "err", err)
		}
		if n > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once sends the changes that are due and returns how many arrived.
func (r Relay) Once(ctx context.Context) (int, error) {
	arrived := 0
	err := r.DB.Outbox(ctx, func(o store.Outbox) error {
		changes, err := o.Due(ctx, batch)
		if err != nil {
			return err
		}
		for _, c := range changes {
			err := r.send(ctx, o, c)
			report(c, err)
			if err == nil {
				arrived++
				continue
			}
			slog.WarnContext(ctx, "the change of a grant did not arrive", "tenant", c.Tenant, "grant",
				c.Grant.ID, "err", err)
			if err := o.Failed(ctx, c, wait(c.Attempts), err.Error()); err != nil {
				return err
			}
		}
		return nil
	})
	return arrived, err
}

// send sends one change and drops it, with the older ones of its grant.
func (r Relay) send(ctx context.Context, o store.Outbox, c store.Change) error {
	id, err := o.FollowedAs(ctx, c.Tenant, c.Grant.ID)
	if err != nil {
		return err
	}
	if c.Op == "put" {
		id, err = r.To.Put(ctx, c.Tenant, c.Grant, id)
	} else if id != "" {
		err, id = r.To.Delete(ctx, id), ""
	}
	if err != nil {
		return err
	}
	return o.Applied(ctx, c, id)
}

// report counts one change.
func report(c store.Change, err error) {
	outcome := "applied"
	if err != nil {
		outcome = "failed"
	}
	telemetry.Count("argus.access.policy_changes", 1, map[string]string{"op": c.Op, "outcome": outcome})
}

// wait is how long a change waits after it failed again: 5 seconds, then twice as long each time, at most 10 minutes.
func wait(attempts int) time.Duration {
	return min(5*time.Second<<min(attempts, 7), 10*time.Minute)
}

// Gauges reports how many changes wait, and for how long the oldest has.
func (r Relay) Gauges(ctx context.Context) error {
	n, age, err := r.DB.Waiting(ctx)
	if err != nil {
		return err
	}
	telemetry.Gauge("argus.access.outbox.pending", float64(n), nil)
	telemetry.Gauge("argus.access.outbox.oldest_age_seconds", age, nil)
	return nil
}

// Signin takes people through signing in with their browser: with a username and password, or to a provider and
// back again, and into a session. The access domain knows the passwords and keeps the session, and a provider says who
// somebody is (ports/identity.Browser).

// Path is where people sign in. OutPath ends their session.
const (
	Path    = "/sign-in"
	OutPath = "/sign-out"
)

const (
	underwayCookie = "argus_sign_in"
	// underwayFor is how long somebody may take at the provider.
	underwayFor = 10 * time.Minute
	// maxKeep is the most a provider may keep in the browser, since a cookie holds 4 KB with everything in it.
	maxKeep = 2 << 10
)

// Pages serves everything under Path and OutPath.
type Pages struct {
	Access *Service
	// Public is the address people open Argus at. Empty takes it from their request.
	Public string
	// Lasts is how long a session does.
	Lasts time.Duration
	Log   *slog.Logger
}

// underway is a sign-in between Start and Finish, kept in a cookie of the person's browser.
type underway struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Keep     []byte `json:"k,omitempty"`
	Back     string `json:"b"`
}

// Register adds the routes to a mux.
func (p *Pages) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+Path, p.ways)
	mux.HandleFunc("POST "+Path, p.enter)
	mux.HandleFunc("GET "+Path+"/{provider}", p.start)
	mux.HandleFunc("GET "+Path+"/{provider}/callback", p.finish)
	mux.HandleFunc("POST "+OutPath, p.out)
}

// offer is one way to sign in.
type offer struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

// ways lists the ways to sign in, for the page that asks. While admin has the password every installation starts with,
// it says so, because whoever set the program up has to find it, and nobody else has to look for it either way.
func (p *Pages) ways(w http.ResponseWriter, r *http.Request) {
	standard, err := p.Access.StandardOpen(r.Context())
	if err != nil {
		http.Error(w, "signing in does not work right now", http.StatusBadGateway)
		return
	}
	out := struct {
		Passwords bool    `json:"passwords"`
		Standard  bool    `json:"standard"`
		Providers []offer `json:"providers"`
	}{Passwords: p.Access.Passwords, Standard: standard, Providers: []offer{}}
	for _, i := range p.Access.Providers {
		if b, ok := i.(identity.Browser); ok {
			out.Providers = append(out.Providers, offer{b.Name(), b.Title()})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// maxForm is the most a username and password may take.
const maxForm = 4 << 10

// enter signs somebody in with the username and password in the body, as JSON.
func (p *Pages) enter(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct{ Username, Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxForm)).Decode(&in); err != nil {
		refuse(w, http.StatusBadRequest, "send a username and a password")
		return
	}
	if openToAll(in.Password) && rebound(r, p.Public) {
		refuse(w, http.StatusForbidden, notByName)
		return
	}
	session, err := p.Access.PasswordSession(r.Context(), in.Username, in.Password, p.Lasts)
	var ce *connect.Error
	switch {
	case err == nil:
		p.cookie(w, r, SessionCookie, session, "/", p.Lasts)
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &ce) && ce.Code() != connect.CodeInternal:
		refuse(w, codes[ce.Code()], ce.Message())
	default:
		refuse(w, http.StatusBadGateway, "signing in does not work right now")
	}
}

// codes are the statuses of the ways a password can be refused.
var codes = map[connect.Code]int{connect.CodeUnauthenticated: http.StatusUnauthorized,
	connect.CodeResourceExhausted: http.StatusTooManyRequests, connect.CodeFailedPrecondition: http.StatusNotFound}

// refuse says why somebody was not signed in, as JSON.
func refuse(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": why})
}

// named finds the provider a path names.
func (p *Pages) named(r *http.Request) (identity.Browser, bool) {
	for _, i := range p.Access.Providers {
		if b, ok := i.(identity.Browser); ok && b.Name() == r.PathValue("provider") {
			return b, true
		}
	}
	return nil, false
}

// secure tells whether the browser of a request talks to Argus over HTTPS.
func (p *Pages) secure(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(p.Public, "https://") ||
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// callback is the address a provider sends people back to.
func (p *Pages) callback(r *http.Request, provider string) string {
	base := strings.TrimRight(p.Public, "/")
	if base == "" {
		base = "http://" + r.Host
		if p.secure(r) {
			base = "https://" + r.Host
		}
	}
	return base + Path + "/" + provider + "/callback"
}

// cookie sets a cookie that no script reads and no other site sends along with a change. A negative age removes it.
func (p *Pages) cookie(w http.ResponseWriter, r *http.Request, name, value, path string, lasts time.Duration) {
	//nolint:gosec // on http://localhost a cookie that is Secure would be lost
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: p.secure(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(lasts.Seconds())})
}

// local is where in Argus somebody goes on after signing in, the start page for anything that is not a path in Argus.
func local(to string) string {
	u, err := url.Parse(to)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") ||
		strings.ContainsAny(to, "\\\r\n\t") {
		return "/"
	}
	return to
}

// start sends somebody to a provider.
func (p *Pages) start(w http.ResponseWriter, r *http.Request) {
	b, ok := p.named(r)
	if !ok {
		p.fail(w, http.StatusNotFound, "There is no such way to sign in.")
		return
	}
	to, keep, err := b.Start(r.Context(), p.callback(r, b.Name()))
	u, bad := url.Parse(to)
	if err != nil || bad != nil || u.Host == "" || len(keep) > maxKeep {
		p.broken(w, b.Name(), errors.Join(err, bad, tooMuch(keep)))
		return
	}
	at := underway{Provider: b.Name(), State: rand.Text(), Keep: keep, Back: local(r.URL.Query().Get("to"))}
	raw, _ := json.Marshal(at)
	p.cookie(w, r, underwayCookie, base64.RawURLEncoding.EncodeToString(raw), Path, underwayFor)
	q := u.Query()
	q.Set("state", at.State)
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// tooMuch is the error of a provider that keeps more than a cookie holds.
func tooMuch(keep []byte) error {
	if len(keep) > maxKeep {
		return errors.New("the provider keeps more than fits in a cookie")
	}
	return nil
}

// begun reads the sign-in a browser is in the middle of.
func begun(r *http.Request) (underway, bool) {
	var at underway
	c, err := r.Cookie(underwayCookie)
	if err != nil {
		return at, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	return at, err == nil && json.Unmarshal(raw, &at) == nil && at.State != ""
}

// finish takes somebody back from a provider and signs them in.
func (p *Pages) finish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	b, ok := p.named(r)
	at, mine := begun(r)
	answer := r.URL.Query()
	if !ok || !mine || at.Provider != b.Name() ||
		subtle.ConstantTimeCompare([]byte(at.State), []byte(answer.Get("state"))) != 1 {
		p.fail(w, http.StatusBadRequest, "This sign-in took too long, or was started in another browser.")
		return
	}
	p.cookie(w, r, underwayCookie, "", Path, -time.Second)
	l, err := b.Finish(r.Context(), p.callback(r, b.Name()), answer, at.Keep)
	if errors.Is(err, identity.ErrRefused) {
		p.fail(w, http.StatusForbidden, b.Title()+" did not let you in.")
		return
	}
	if err != nil {
		p.broken(w, b.Name(), err)
		return
	}
	session, err := p.Access.OpenSession(r.Context(), b.Name(), l, p.Lasts)
	if err != nil {
		p.broken(w, b.Name(), err)
		return
	}
	p.cookie(w, r, SessionCookie, session, "/", p.Lasts)
	http.Redirect(w, r, local(at.Back), http.StatusSeeOther)
}

// out ends a session.
func (p *Pages) out(w http.ResponseWriter, r *http.Request) {
	if err := p.Access.CloseSession(r.Context(), r.Header); err != nil {
		p.broken(w, "", err)
		return
	}
	p.cookie(w, r, SessionCookie, "", "/", -time.Second)
	w.WriteHeader(http.StatusNoContent)
}

// broken is the answer when signing in does not work, with the reason in the log.
func (p *Pages) broken(w http.ResponseWriter, provider string, err error) {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error("signing in does not work", "provider", provider, "err", err)
	p.fail(w, http.StatusBadGateway, "Signing in does not work right now.")
}

// page is what somebody sees who was not signed in.
var page = template.Must(template.New("").Parse(`<!DOCTYPE html><html lang="en"><meta charset="utf-8">
<meta name="viewport" content="width=device-width"><title>Not signed in</title>
<body style="font:1rem/1.5 system-ui;margin:15vh auto;max-width:32rem;padding:0 1.5rem">
<h1 style="font-size:1.5rem">You are not signed in</h1><p>{{.}}</p><p><a href="/">Try again</a></p></body></html>`))

// fail tells a person why they were not signed in.
func (p *Pages) fail(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(code)
	_ = page.Execute(w, why)
}

// Protect refuses a change that another site makes a browser send. A browser brings a session, a password and the
// cookie of a proxy in front by itself, and where nobody signs in it needs none of them. An access token is never
// brought that way, so whoever sends one means it. It also refuses the password of a new installation where the page
// that sends it may be another site's (rebound). public is the address people open Argus at, or empty.
func Protect(next http.Handler, public string) http.Handler {
	var own http.CrossOriginProtection
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "bearer") && own.Check(r) != nil {
			http.Error(w, "this request came from another site", http.StatusForbidden)
			return
		}
		if _, password, ok := r.BasicAuth(); ok && openToAll(password) && rebound(r, public) {
			http.Error(w, notByName, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// notByName tells somebody why the password admin does not work at the address they used.
const notByName = "the password admin works only at localhost or an IP address, set another one first: " +
	"argus access password admin <new password>"

// openToAll tells whether a password is the one that every new installation starts with, which any site knows.
func openToAll(password string) bool { return password == StandardPassword }

// rebound tells whether a request names a host that anybody on the internet could own. A site can have its own name
// lead to the machine of whoever visits it (DNS rebinding). Its page then counts as a page of the Argus there, and may
// sign in with a password it knows. Names without a dot, those of a private network and public belong to nobody else.
func rebound(r *http.Request, public string) bool {
	at := url.URL{Host: r.Host}
	host := strings.TrimSuffix(strings.ToLower(at.Hostname()), ".")
	if u, err := url.Parse(public); err == nil && strings.EqualFold(u.Hostname(), host) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") {
		return false
	}
	return !slices.ContainsFunc([]string{".localhost", ".local", ".internal"}, func(private string) bool {
		return strings.HasSuffix(host, private)
	})
}

// Dial connects to the plug-ins at some addresses, and fails when two providers have one name.
func Dial(ctx context.Context, providers []identity.Provider, addresses []string) ([]identity.Provider, error) {
	for _, at := range addresses {
		p, err := identity.Dial(ctx, nil, at)
		if err != nil {
			return nil, err
		}
		providers = append(providers, p)
	}
	seen := map[string]bool{}
	for _, p := range providers {
		if name := p.Name(); !identity.NamePattern.MatchString(name) || seen[name] {
			return nil, errors.New("an identity provider needs a name of its own in lower case: " + name)
		}
		seen[p.Name()] = true
	}
	return providers, nil
}
