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

// pinned is an authorizer that refuses every scope but the checked one before it asks the next.
type pinned struct {
	in   scope.Scope
	next access.Authorizer
}

// Check refuses another scope, else asks the next authorizer.
func (p pinned) Check(ctx context.Context, who access.Principal, action string, r access.Resource) (bool, string,
	error) {
	if r.Tenant != p.in.Tenant || r.Namespace != p.in.Namespace {
		return false, "you were checked in " + p.in.Key() + ": name another namespace in the " + NamespaceHeader +
			" header, with a token of its team", nil
	}
	if p.next == nil {
		return true, "", nil
	}
	return p.next.Check(ctx, who, action, r)
}

// authorizer is who decides about a call: the interceptor's, kept to the checked scope when there is one.
func (i *Interceptor) authorizer(ctx context.Context) access.Authorizer {
	if s, ok := ctx.Value(pinKey{}).(scope.Scope); ok {
		return pinned{s, i.Authz}
	}
	return i.Authz
}

// HeaderScope is the scope that a call without a principal of its own names in its headers. A gate checks this one, as
// the interceptor reads nothing else of the request.
func HeaderScope(h http.Header) (scope.Scope, error) {
	return scopeOf(h, Principal{})
}
