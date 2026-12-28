// ClustersService over the domain.

package clusters

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1/clustersv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ clustersv1connect.ClustersServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return clustersv1connect.NewClustersServiceHandler(h, opts...)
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
	return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: p.Subject}
}

// GetClusters groups the documents.
func (h *Handler) GetClusters(ctx context.Context, r *connect.Request[pb.GetClustersRequest]) (
	*connect.Response[pb.Clusters], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClustersRequest) (*pb.Clusters, error) {
		return h.S.All(ctx, sc, m.View)
	})
}

// GetCluster reads one cluster.
func (h *Handler) GetCluster(ctx context.Context, r *connect.Request[pb.GetClusterRequest]) (
	*connect.Response[pb.Cluster], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterRequest) (*pb.Cluster, error) {
		return h.S.One(ctx, sc, m)
	})
}

// PinCluster keeps a cluster in the graph.
func (h *Handler) PinCluster(ctx context.Context, r *connect.Request[pb.PinClusterRequest]) (
	*connect.Response[pb.Pin], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PinClusterRequest) (*pb.Pin, error) {
		return h.S.Pin(ctx, sc, m, by(ctx, m.Author))
	})
}

// UnpinCluster takes a cluster out of the graph.
func (h *Handler) UnpinCluster(ctx context.Context, r *connect.Request[pb.UnpinClusterRequest]) (
	*connect.Response[pb.UnpinClusterResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UnpinClusterRequest) (
		*pb.UnpinClusterResponse, error) {
		kept, err := h.S.Unpin(ctx, sc, m.PinId, by(ctx, m.Author))
		return &pb.UnpinClusterResponse{EntityKept: kept}, err
	})
}
