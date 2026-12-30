// RecordsService over the domain.

package records

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1/recordsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ recordsv1connect.RecordsServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return recordsv1connect.NewRecordsServiceHandler(h, opts...)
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
		return sc, refuse(ErrInvalid, "%s", err.Error())
	}
	return sc, nil
}

// answer runs a call in the scope its message names and gives its error a code.
func answer[Q any, A any](ctx context.Context, r *connect.Request[Q], m *commonv1.Scope,
	do func(sc scope.Scope, m *Q) (*A, error)) (*connect.Response[A], error) {
	sc, err := scopeOf(ctx, m)
	if err != nil {
		return nil, coded(err)
	}
	out, err := do(sc, r.Msg)
	if err != nil {
		return nil, coded(err)
	}
	return connect.NewResponse(out), nil
}

// by is who a request names, else the caller.
func by(ctx context.Context, a *commonv1.Author) *commonv1.Author {
	if a.GetId() != "" {
		return a
	}
	p, _ := rpc.PrincipalOf(ctx)
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if access.ByAgent(ctx) {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: p.Subject}
}

// FindRecords filters the records.
func (h *Handler) FindRecords(ctx context.Context, r *connect.Request[pb.FindRecordsRequest]) (
	*connect.Response[pb.FindRecordsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.FindRecordsRequest) (*pb.FindRecordsResponse,
		error) {
		return h.S.Find(ctx, sc, m)
	})
}

// GetFields lists the fields of the records.
func (h *Handler) GetFields(ctx context.Context, r *connect.Request[pb.GetFieldsRequest]) (
	*connect.Response[pb.GetFieldsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetFieldsRequest) (*pb.GetFieldsResponse, error) {
		return h.S.Fields(ctx, sc, m)
	})
}

// GetRecord reads one record.
func (h *Handler) GetRecord(ctx context.Context, r *connect.Request[pb.GetRecordRequest]) (
	*connect.Response[pb.Record], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetRecordRequest) (*pb.Record, error) {
		return h.S.Get(ctx, sc, m.Id)
	})
}

// ListKinds lists the kinds.
func (h *Handler) ListKinds(ctx context.Context, r *connect.Request[pb.ListKindsRequest]) (
	*connect.Response[pb.ListKindsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListKindsRequest) (*pb.ListKindsResponse, error) {
		return h.S.Kinds(ctx, sc)
	})
}

// SetKind changes or makes a kind.
func (h *Handler) SetKind(ctx context.Context, r *connect.Request[pb.SetKindRequest]) (
	*connect.Response[pb.SetKindResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.SetKindRequest) (*pb.SetKindResponse, error) {
		return h.S.Set(ctx, sc, m, by(ctx, m.Author))
	})
}
