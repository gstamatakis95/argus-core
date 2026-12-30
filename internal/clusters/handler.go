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
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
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
	kind := commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	if access.ByAgent(ctx) {
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	}
	return &commonv1.Author{Kind: kind, Id: p.Subject}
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

// ChangePin takes documents out of a pin or puts them back.
func (h *Handler) ChangePin(ctx context.Context, r *connect.Request[pb.ChangePinRequest]) (*connect.Response[pb.Pin],
	error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ChangePinRequest) (*pb.Pin, error) {
		return h.S.Change(ctx, sc, m, by(ctx, m.Author))
	})
}

// ReadPattern makes records of the documents of a pattern.
func (h *Handler) ReadPattern(ctx context.Context, r *connect.Request[pb.ReadPatternRequest]) (
	*connect.Response[pb.Pin], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ReadPatternRequest) (*pb.Pin, error) {
		return h.S.ReadPattern(ctx, sc, m, by(ctx, m.Author))
	})
}

// FindClusters says which patterns documents follow.
func (h *Handler) FindClusters(ctx context.Context, r *connect.Request[pb.FindClustersRequest]) (
	*connect.Response[pb.FindClustersResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.FindClustersRequest) (*pb.FindClustersResponse,
		error) {
		return h.S.Find(ctx, sc, m)
	})
}

// ExplainCluster sums a cluster up.
func (h *Handler) ExplainCluster(ctx context.Context, r *connect.Request[pb.ExplainClusterRequest]) (
	*connect.Response[pb.Explanation], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ExplainClusterRequest) (*pb.Explanation, error) {
		return h.S.Explain(ctx, sc, m)
	})
}

// CheckClusters suggests what to change.
func (h *Handler) CheckClusters(ctx context.Context, r *connect.Request[pb.CheckClustersRequest]) (
	*connect.Response[pb.CheckClustersResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CheckClustersRequest) (*pb.CheckClustersResponse,
		error) {
		return h.S.Check(ctx, sc, m)
	})
}

// RegroupClusters puts topics into groups.
func (h *Handler) RegroupClusters(ctx context.Context, r *connect.Request[pb.RegroupClustersRequest]) (
	*connect.Response[pb.RegroupClustersResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.RegroupClustersRequest) (
		*pb.RegroupClustersResponse, error) {
		return h.S.Regroup(ctx, sc, m)
	})
}

// GetClusterNews says what came.
func (h *Handler) GetClusterNews(ctx context.Context, r *connect.Request[pb.GetClusterNewsRequest]) (
	*connect.Response[pb.ClusterNews], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterNewsRequest) (*pb.ClusterNews, error) {
		return h.S.News(ctx, sc, m)
	})
}

// GetClusterMap places clusters on a plane.
func (h *Handler) GetClusterMap(ctx context.Context, r *connect.Request[pb.GetClusterMapRequest]) (
	*connect.Response[pb.ClusterMap], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterMapRequest) (*pb.ClusterMap, error) {
		return h.S.Map(ctx, sc, m)
	})
}

// GetClusterGrowth counts documents over time.
func (h *Handler) GetClusterGrowth(ctx context.Context, r *connect.Request[pb.GetClusterGrowthRequest]) (
	*connect.Response[pb.ClusterGrowth], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterGrowthRequest) (*pb.ClusterGrowth, error) {
		return h.S.Growth(ctx, sc, m)
	})
}

// ListClusterSources says what documents can be grouped by.
func (h *Handler) ListClusterSources(ctx context.Context, r *connect.Request[pb.ListClusterSourcesRequest]) (
	*connect.Response[pb.ListClusterSourcesResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListClusterSourcesRequest) (
		*pb.ListClusterSourcesResponse, error) {
		return h.S.Sources(ctx, sc)
	})
}

// GetClusterLevels compares numbers of topics.
func (h *Handler) GetClusterLevels(ctx context.Context, r *connect.Request[pb.GetClusterLevelsRequest]) (
	*connect.Response[pb.ClusterLevels], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetClusterLevelsRequest) (*pb.ClusterLevels, error) {
		return h.S.Levels(ctx, sc, m)
	})
}

// PlanLabelling says how many calls labelling takes.
func (h *Handler) PlanLabelling(ctx context.Context, r *connect.Request[pb.PlanLabellingRequest]) (
	*connect.Response[pb.LabellingPlan], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PlanLabellingRequest) (*pb.LabellingPlan, error) {
		return h.S.PlanLabels(ctx, sc, m)
	})
}

// StartLabelling has a language model label the documents.
func (h *Handler) StartLabelling(ctx context.Context, r *connect.Request[pb.StartLabellingRequest]) (
	*connect.Response[pb.Labelling], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.StartLabellingRequest) (*pb.Labelling, error) {
		return h.S.StartLabels(ctx, sc, m, by(ctx, m.Author))
	})
}

// ChangeLabelling stops a labelling or has it go on.
func (h *Handler) ChangeLabelling(ctx context.Context, r *connect.Request[pb.ChangeLabellingRequest]) (
	*connect.Response[pb.Labelling], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ChangeLabellingRequest) (*pb.Labelling, error) {
		return h.S.ChangeLabels(ctx, sc, m)
	})
}

// DeleteLabelling forgets a labelling.
func (h *Handler) DeleteLabelling(ctx context.Context, r *connect.Request[pb.DeleteLabellingRequest]) (
	*connect.Response[pb.DeleteLabellingResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteLabellingRequest) (
		*pb.DeleteLabellingResponse, error) {
		return &pb.DeleteLabellingResponse{}, h.S.DeleteLabels(ctx, sc, m.Id)
	})
}

// ListLabellings lists the labellings.
func (h *Handler) ListLabellings(ctx context.Context, r *connect.Request[pb.ListLabellingsRequest]) (
	*connect.Response[pb.ListLabellingsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListLabellingsRequest) (
		*pb.ListLabellingsResponse, error) {
		return h.S.ListLabels(ctx, sc)
	})
}
