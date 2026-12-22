// Package access is the access port: who is calling (Authenticator, Principal) and whether they may do what they
// ask (Authorizer). Core's defaults trust the local machine and allow everything, the platform plugs in its own
// token check and permission model. The RPC interceptor authenticates every call, names its action and resource,
// and asks the Authorizer before the handler runs.
package access

import (
	"context"
	"net/http"
	"sync"
)

// Service is the Kind of a caller that is a machine and not a person. It may say whom it acts for.
const Service = "service"

// Principal is who is calling. What belongs to one person, such as their alerts, is reached by the Subject of a
// person, so it is the name they have on the team. Unverified says that nobody checked who calls.
type Principal struct {
	Subject    string
	Kind       string
	Roles      []string
	Tenant     string
	Unverified bool
}

// IsPerson tells whether the caller is a person somebody checked, who may act for nobody else. Any Kind but Service
// is a person.
func (p Principal) IsPerson() bool {
	return !p.Unverified && p.Kind != Service
}

// Authenticator turns a call's headers into a principal.
type Authenticator interface {
	Authenticate(ctx context.Context, h http.Header) (Principal, error)
}

// Local accepts every caller as the local user, the default of a single-user run.
type Local struct{}

// Authenticate returns the local user, unverified.
func (Local) Authenticate(context.Context, http.Header) (Principal, error) {
	return Principal{Subject: "local", Kind: "human", Roles: []string{"admin"}, Unverified: true}, nil
}

// Resource is what a call acts on: one namespace of one tenant.
type Resource struct {
	Tenant    string
	Namespace string
}

// Authorizer decides whether a principal may take an action on a resource. A refusal carries a reason that is
// safe to show the caller. An error means the decision could not be made.
type Authorizer interface {
	Check(ctx context.Context, p Principal, action string, r Resource) (allowed bool, reason string, err error)
}

// AllowAll allows every call, core's default.
type AllowAll struct{}

// Check allows the call.
func (AllowAll) Check(context.Context, Principal, string, Resource) (bool, string, error) {
	return true, "", nil
}

// principalKey is the context key of the caller.
type principalKey struct{}

// WithPrincipal returns a context that carries the caller.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalOf returns the caller bound to ctx.
func PrincipalOf(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// authorizerKey is the context key of the authorizer that admitted a call.
type authorizerKey struct{}

// WithAuthorizer returns a context whose later questions go to a.
func WithAuthorizer(ctx context.Context, a Authorizer) context.Context {
	return context.WithValue(ctx, authorizerKey{}, a)
}

// May asks whether the caller of ctx may take an action that only becomes clear from the content of a call, such as
// which agent tool it runs. Every action is allowed when no authorizer is bound.
func May(ctx context.Context, action string, r Resource) (bool, string, error) {
	a, ok := ctx.Value(authorizerKey{}).(Authorizer)
	if !ok || a == nil {
		return true, "", nil
	}
	p, _ := PrincipalOf(ctx)
	return a.Check(ctx, p, action, r)
}

var (
	actionsMu sync.RWMutex
	actions   = map[string]string{}
)

// Register names the action of RPC procedures, as "/argus.settings.v1.SettingsService/Put" -> "settings.manage".
// Domains register their procedures when their package loads, later registrations win.
func Register(byProcedure map[string]string) {
	actionsMu.Lock()
	defer actionsMu.Unlock()
	for p, a := range byProcedure {
		actions[p] = a
	}
}

// ActionOf returns the action registered for a procedure, else the procedure itself.
func ActionOf(procedure string) string {
	actionsMu.RLock()
	defer actionsMu.RUnlock()
	if a, ok := actions[procedure]; ok {
		return a
	}
	return procedure
}
