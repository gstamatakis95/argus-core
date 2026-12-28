// The scope a request message names. A message may carry its own scope beside the headers' (a caller that works in
// many namespaces sets it per call), so it is checked like the headers': it must be of the caller's tenant, and the
// authorizer is asked about it. The checked scope is written back, so that a handler reading the message and one
// reading the context see the same.

package rpc

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// scopeDepth is how deep a request may carry a scope: in itself, or in its call context. A test walks every request.
const scopeDepth = 2

// scopesIn finds the scopes a message carries in its singular fields.
func scopesIn(m protoreflect.Message, depth int) []*commonv1.Scope {
	var out []*commonv1.Scope
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Message() == nil || f.IsList() || f.IsMap() {
			return true
		}
		if s, ok := v.Message().Interface().(*commonv1.Scope); ok {
			out = append(out, s)
		} else if depth > 1 {
			out = append(out, scopesIn(v.Message(), depth-1)...)
		}
		return true
	})
	return out
}

// settle checks every scope a message names, puts the caller's name on what they write, and binds the one the call
// works in to the context: the message's, else cur. Parts the message leaves empty are cur's.
func (i *Interceptor) settle(ctx context.Context, procedure string, msg any, cur scope.Scope) (context.Context,
	error) {
	m, ok := msg.(proto.Message)
	if !ok {
		return scope.With(ctx, cur), nil
	}
	p, _ := PrincipalOf(ctx)
	signed(p, msg)
	out := cur
	for _, s := range scopesIn(m.ProtoReflect(), scopeDepth) {
		if s.GetTenant() == "" {
			s.Tenant = cur.Tenant
		}
		if s.GetNamespace() == "" {
			s.Namespace = cur.Namespace
		}
		want, err := scope.New(s.GetTenant(), s.GetNamespace())
		if err != nil {
			return ctx, connect.NewError(connect.CodeInvalidArgument, err)
		}
		if p.Tenant != "" && want.Tenant != p.Tenant {
			return ctx, connect.NewError(connect.CodePermissionDenied, errTenant)
		}
		if want != cur {
			if err := i.authorize(ctx, p, procedure, want); err != nil {
				return ctx, err
			}
			if err := mayOverride(scope.With(ctx, want), settings.OverridesOf(ctx)); err != nil {
				return ctx, connect.NewError(overrideCode(err), err)
			}
		}
		out = want
	}
	if ctx = scope.With(ctx, out); i.Entered == nil {
		return ctx, nil
	}
	return i.Entered(ctx, procedure)
}

// checkedConn checks the scope of every message a streaming handler receives.
type checkedConn struct {
	connect.StreamingHandlerConn
	check func(msg any) error
}

// Receive reads a message and checks its scope.
func (c checkedConn) Receive(msg any) error {
	if err := c.StreamingHandlerConn.Receive(msg); err != nil {
		return err
	}
	return c.check(msg)
}
