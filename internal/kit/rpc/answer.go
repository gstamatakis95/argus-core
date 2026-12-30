// What the handlers of the domains share: the scope and the author a message names, the answer of a call, and the code
// of a refusal.

package rpc

import (
	"cmp"
	"context"
	"errors"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// ScopeOf is the scope a message names, and the context's for the parts it leaves out. The interceptor has checked
// both for a call from outside. A call in the process may not leave the caller's tenant either.
func ScopeOf(ctx context.Context, m *commonv1.Scope) (scope.Scope, error) {
	cur := scope.Of(ctx)
	sc, err := scope.New(cmp.Or(m.GetTenant(), cur.Tenant), cmp.Or(m.GetNamespace(), cur.Namespace))
	if err != nil {
		return sc, fault.As(fault.ErrInvalid, err)
	}
	if p, ok := PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != sc.Tenant {
		return sc, fault.As(fault.ErrForbidden, errTenant)
	}
	return sc, nil
}

// By is who a message names, else the caller.
func By(ctx context.Context, a *commonv1.Author) *commonv1.Author {
	if a.GetId() != "" {
		return a
	}
	p, _ := PrincipalOf(ctx)
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if access.ByAgent(ctx) {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: p.Subject}
}

// Answer runs a call in the scope that its message names.
func Answer[Q any, A any](ctx context.Context, r *connect.Request[Q], m *commonv1.Scope,
	do func(sc scope.Scope, m *Q) (*A, error)) (*connect.Response[A], error) {
	sc, err := ScopeOf(ctx, m)
	if err != nil {
		return nil, err
	}
	return Reply(do(sc, r.Msg))
}

// Reply wraps a message, unless there is an error.
func Reply[A any](m *A, err error) (*connect.Response[A], error) {
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(m), nil
}

// codes are the codes of the kinds of refusals.
var codes = map[error]connect.Code{fault.ErrNotFound: connect.CodeNotFound,
	fault.ErrInvalid: connect.CodeInvalidArgument, fault.ErrForbidden: connect.CodePermissionDenied,
	fault.ErrConflict: connect.CodeFailedPrecondition, fault.ErrTooLarge: connect.CodeResourceExhausted,
	fault.ErrUnavailable: connect.CodeUnavailable}

// Coded gives a refusal the code of its kind. The interceptor does it for every call, so that no handler has to.
func Coded(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*connect.Error](err); ok {
		return err
	}
	if code, ok := codes[fault.KindOf(err)]; ok {
		return connect.NewError(code, err)
	}
	return err
}

// CodeOf is the code that an error of a handler gets.
func CodeOf(err error) connect.Code { return connect.CodeOf(Coded(err)) }
