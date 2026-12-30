// Package service implements argus.access.v1.AccessService: who calls, the workspaces they are in, the people, agents,
// teams, roles and grants of a workspace, invites, access tokens, the audit log, and Check. Every change and its audit
// event are one transaction, and every call is decided by the engine that Check asks too.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1/accessv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/policy"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/identity"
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
	for _, r := range policy.Builtins() {
		actions[r.ID] = r.Actions
	}
	for _, r := range custom {
		actions[r.ID] = r.Actions
	}
	for i, g := range grants {
		grants[i].Actions = policy.ScopedActions(actions[g.Role], g.Namespace != "")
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
	}
	s.logger().Error("access call failed", "err", err)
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
