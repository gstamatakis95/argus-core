// The scope a gate in front of the calls has checked the caller in. A gate that reads only the headers cannot answer
// for a scope that the message names, so the call keeps to the one it checked.

package rpc

import (
	"context"
	"net/http"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// pinKey is the context key of the checked scope.
type pinKey struct{}

// WithPin returns a context whose call may work in one scope only, the one its caller was checked in.
func WithPin(ctx context.Context, s scope.Scope) context.Context {
	return context.WithValue(ctx, pinKey{}, s)
}

// memberKey is the context key of what the signed-in member may do.
type memberKey struct{}

// WithMember returns a context whose call is also decided by a, which knows what the member a gate checked may do.
func WithMember(ctx context.Context, a access.Authorizer) context.Context {
	return context.WithValue(ctx, memberKey{}, a)
}

// Both allows what two authorizers allow. The second may be nil.
func Both(first, second access.Authorizer) access.Authorizer {
	return both{first, second}
}

// both is what Both returns.
type both struct{ first, second access.Authorizer }

// Check asks the first, then the second.
func (b both) Check(ctx context.Context, who access.Principal, action string, r access.Resource) (bool, string,
	error) {
	if ok, why, err := b.first.Check(ctx, who, action, r); err != nil || !ok || b.second == nil {
		return ok, why, err
	}
	return b.second.Check(ctx, who, action, r)
}

// pinned is an authorizer that refuses every scope but the checked one before it asks the next.
type pinned struct {
	in   scope.Scope
	next access.Authorizer
}

// Check refuses another scope, else asks the next authorizer.
func (p pinned) Check(ctx context.Context, who access.Principal, action string, r access.Resource) (bool, string,
	error) {
	if r.Tenant != p.in.Tenant || r.Namespace != p.in.Namespace {
		return false, "you were checked in " + p.in.Key() + ": name another namespace in the " + namespaceHeader +
			" header, with a token of its team", nil
	}
	if p.next == nil {
		return true, "", nil
	}
	return p.next.Check(ctx, who, action, r)
}

// authorizer is who decides about a call: the interceptor's and what is known of the member, kept to the checked scope
// when there is one.
func (i *Interceptor) authorizer(ctx context.Context) access.Authorizer {
	next := i.Authz
	if m, ok := ctx.Value(memberKey{}).(access.Authorizer); ok {
		next = Both(m, next)
	}
	if s, ok := ctx.Value(pinKey{}).(scope.Scope); ok {
		return pinned{s, next}
	}
	return next
}

// HeaderScope is the scope that a call without a principal of its own names in its headers. A gate checks this one, as
// the interceptor reads nothing else of the request.
func HeaderScope(h http.Header) (scope.Scope, error) {
	return scopeOf(h, Principal{})
}
