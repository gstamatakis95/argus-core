// The NamespacesService handler.

package namespaces

import (
	"context"
	"errors"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	namespacesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1/namespacesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Handler serves the domain over RPC.
type Handler struct {
	S *Service
}

var _ namespacesv1connect.NamespacesServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return namespacesv1connect.NewNamespacesServiceHandler(h, opts...)
}

// scopeOf is the scope a message names, which the interceptor has checked, else the caller's.
func scopeOf(ctx context.Context, m *commonv1.Scope) (scope.Scope, error) {
	cur, ok := scope.From(ctx)
	if !ok {
		cur = scope.Default
	}
	if m.GetTenant() != "" {
		cur.Tenant = m.GetTenant()
	}
	if m.GetNamespace() != "" {
		cur.Namespace = m.GetNamespace()
	}
	sc, err := scope.New(cur.Tenant, cur.Namespace)
	if err != nil {
		return sc, connect.NewError(connect.CodeInvalidArgument, err)
	}
	return sc, nil
}

// coded gives a refusal its RPC code.
func coded(err error) error {
	switch {
	case errors.Is(err, ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, ErrTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	}
	return err
}

// stamp reads a stored time as a message field, nil when it has none.
func stamp(v string) *timestamppb.Timestamp {
	t, err := time.Parse("2006-01-02T15:04:05.999999-07:00", v)
	if err != nil {
		return nil
	}
	return timestamppb.New(t)
}

// states names the states on the wire, where a sample that is being loaded is a namespace being filled like a clone,
// and one that is being deleted is no more to be used than a clone that failed.
var states = map[State]namespacesv1.State{Ready: namespacesv1.State_STATE_READY,
	Cloning: namespacesv1.State_STATE_CLONING, Loading: namespacesv1.State_STATE_CLONING,
	Failed: namespacesv1.State_STATE_FAILED, Leaving: namespacesv1.State_STATE_FAILED}

// message is an entry on the wire.
func message(n Namespace) *namespacesv1.Namespace {
	out := &namespacesv1.Namespace{Name: n.Name, Title: n.Title, CreatedAt: stamp(n.CreatedAt), State: states[n.State],
		Error: n.Error}
	if n.ClonedFrom != "" {
		out.Origin = &namespacesv1.Origin{Namespace: n.ClonedFrom, KnownAt: stamp(n.AsOf),
			By: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: n.ClonedBy}}
	}
	return out
}

// messages are entries on the wire.
func messages(ns []Namespace) []*namespacesv1.Namespace {
	out := make([]*namespacesv1.Namespace, len(ns))
	for i, n := range ns {
		out[i] = message(n)
	}
	return out
}

// caller is who asks: the author a request names, else the principal.
func caller(ctx context.Context, by *commonv1.Author) string {
	if by.GetId() != "" {
		return by.GetId()
	}
	p, _ := rpc.PrincipalOf(ctx)
	return p.Subject
}

// List lists the namespaces of the tenant.
func (h *Handler) List(ctx context.Context, r *connect.Request[namespacesv1.ListRequest]) (
	*connect.Response[namespacesv1.ListResponse], error) {
	sc, err := scopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	ns, err := h.S.List(ctx, sc.Tenant)
	if err != nil {
		return nil, coded(err)
	}
	return connect.NewResponse(&namespacesv1.ListResponse{Namespaces: messages(ns)}), nil
}

// Create adds an empty namespace.
func (h *Handler) Create(ctx context.Context, r *connect.Request[namespacesv1.CreateRequest]) (
	*connect.Response[namespacesv1.Namespace], error) {
	sc, err := scopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	n, err := h.S.Create(ctx, sc.Tenant, r.Msg.GetName(), r.Msg.GetTitle(), caller(ctx, nil))
	if err != nil {
		return nil, coded(err)
	}
	return connect.NewResponse(message(n)), nil
}

// Clone starts copying the scope's namespace.
func (h *Handler) Clone(ctx context.Context, r *connect.Request[namespacesv1.CloneRequest]) (
	*connect.Response[namespacesv1.CloneResponse], error) {
	sc, err := scopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	targets := make([]Target, len(r.Msg.GetTargets()))
	for i, t := range r.Msg.GetTargets() {
		targets[i] = Target{Name: t.GetName(), Title: t.GetTitle()}
		if t.GetKnownAt() != nil {
			targets[i].AsOf = bitemporal.Micros(t.GetKnownAt().AsTime())
		}
	}
	ns, err := h.S.Clone(ctx, sc, targets, caller(ctx, r.Msg.GetAuthor()))
	if err != nil {
		return nil, coded(err)
	}
	return connect.NewResponse(&namespacesv1.CloneResponse{Namespaces: messages(ns)}), nil
}
