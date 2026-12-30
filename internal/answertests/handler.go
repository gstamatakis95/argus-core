// AnswerTestsService over the domain.

package answertests

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1/answertestsv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ answertestsv1connect.AnswerTestsServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return answertestsv1connect.NewAnswerTestsServiceHandler(h, opts...)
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
	p, _ := rpc.PrincipalOf(ctx)
	return author(a, p.Subject)
}

// PutDataset creates or renames a dataset.
func (h *Handler) PutDataset(ctx context.Context, r *connect.Request[pb.PutDatasetRequest]) (
	*connect.Response[pb.Dataset], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutDatasetRequest) (*pb.Dataset, error) {
		return h.S.PutDataset(ctx, sc.Tenant, &pb.Dataset{Id: m.Id, Name: m.Name, Description: m.Description,
			OnlyIn: m.OnlyIn, By: by(ctx, m.Author)})
	})
}

// ListDatasets lists the datasets that a namespace shares with the others and its own.
func (h *Handler) ListDatasets(ctx context.Context, r *connect.Request[pb.ListDatasetsRequest]) (
	*connect.Response[pb.ListDatasetsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListDatasetsRequest) (*pb.ListDatasetsResponse,
		error) {
		ds, err := h.S.Datasets(ctx, sc)
		return &pb.ListDatasetsResponse{Datasets: ds}, err
	})
}

// DeleteDataset removes a dataset with everything under it.
func (h *Handler) DeleteDataset(ctx context.Context, r *connect.Request[pb.DeleteDatasetRequest]) (
	*connect.Response[pb.DeleteDatasetResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteDatasetRequest) (*pb.DeleteDatasetResponse,
		error) {
		qs, rs, err := h.S.DeleteDataset(ctx, sc.Tenant, m.Id, by(ctx, m.Author))
		return &pb.DeleteDatasetResponse{Questions: int32(qs), Runs: int32(rs)}, err
	})
}

// PutQuestions adds and replaces questions.
func (h *Handler) PutQuestions(ctx context.Context, r *connect.Request[pb.PutQuestionsRequest]) (
	*connect.Response[pb.PutQuestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutQuestionsRequest) (*pb.PutQuestionsResponse,
		error) {
		qs, err := h.S.PutQuestions(ctx, sc.Tenant, m.DatasetId, m.Questions, by(ctx, m.Author))
		return &pb.PutQuestionsResponse{Questions: qs}, err
	})
}

// ListQuestions lists the questions of a dataset.
func (h *Handler) ListQuestions(ctx context.Context, r *connect.Request[pb.ListQuestionsRequest]) (
	*connect.Response[pb.ListQuestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListQuestionsRequest) (*pb.ListQuestionsResponse,
		error) {
		qs, hidden, err := h.S.Questions(ctx, sc.Tenant, m.DatasetId)
		return &pb.ListQuestionsResponse{Questions: qs, Hidden: int32(hidden)}, err
	})
}

// DeleteQuestions removes questions.
func (h *Handler) DeleteQuestions(ctx context.Context, r *connect.Request[pb.DeleteQuestionsRequest]) (
	*connect.Response[pb.DeleteQuestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteQuestionsRequest) (
		*pb.DeleteQuestionsResponse, error) {
		n, err := h.S.DeleteQuestions(ctx, sc.Tenant, m.DatasetId, m.Ids, by(ctx, m.Author))
		return &pb.DeleteQuestionsResponse{Deleted: int32(n)}, err
	})
}

// Import reads questions from a file into a dataset.
func (h *Handler) Import(ctx context.Context, r *connect.Request[pb.ImportRequest]) (
	*connect.Response[pb.PutQuestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ImportRequest) (*pb.PutQuestionsResponse, error) {
		qs, err := parse(m.Filename, m.Data)
		if err != nil {
			return nil, err
		}
		qs, err = h.S.PutQuestions(ctx, sc.Tenant, m.DatasetId, qs, by(ctx, m.Author))
		return &pb.PutQuestionsResponse{Questions: qs}, err
	})
}

// StartRun queues a run.
func (h *Handler) StartRun(ctx context.Context, r *connect.Request[pb.StartRunRequest]) (
	*connect.Response[pb.Run], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.StartRunRequest) (*pb.Run, error) {
		m.Author = by(ctx, m.Author)
		return h.S.StartRun(ctx, sc, m)
	})
}

// GetRun reads a run.
func (h *Handler) GetRun(ctx context.Context, r *connect.Request[pb.GetRunRequest]) (
	*connect.Response[pb.Run], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetRunRequest) (*pb.Run, error) {
		return h.S.Run(ctx, sc.Tenant, m.Id)
	})
}

// ListRuns lists runs.
func (h *Handler) ListRuns(ctx context.Context, r *connect.Request[pb.ListRunsRequest]) (
	*connect.Response[pb.ListRunsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListRunsRequest) (*pb.ListRunsResponse, error) {
		rs, err := h.S.Runs(ctx, sc.Tenant, m.DatasetId, int(m.Limit))
		return &pb.ListRunsResponse{Runs: rs}, err
	})
}

// ListResults lists the results of a run.
func (h *Handler) ListResults(ctx context.Context, r *connect.Request[pb.ListResultsRequest]) (
	*connect.Response[pb.ListResultsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListResultsRequest) (*pb.ListResultsResponse,
		error) {
		rs, hidden, err := h.S.Results(ctx, sc.Tenant, m.RunId)
		return &pb.ListResultsResponse{Results: rs, Hidden: int32(hidden)}, err
	})
}

// CancelRun stops a run.
func (h *Handler) CancelRun(ctx context.Context, r *connect.Request[pb.CancelRunRequest]) (
	*connect.Response[pb.Run], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CancelRunRequest) (*pb.Run, error) {
		return h.S.Cancel(ctx, sc.Tenant, m.Id)
	})
}

// CompareRuns compares two runs.
func (h *Handler) CompareRuns(ctx context.Context, r *connect.Request[pb.CompareRunsRequest]) (
	*connect.Response[pb.CompareRunsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CompareRunsRequest) (*pb.CompareRunsResponse,
		error) {
		return h.S.Compare(ctx, sc.Tenant, m.BeforeId, m.AfterId)
	})
}

// CorrectVerdict puts a person's verdict on a result.
func (h *Handler) CorrectVerdict(ctx context.Context, r *connect.Request[pb.CorrectVerdictRequest]) (
	*connect.Response[pb.Result], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CorrectVerdictRequest) (*pb.Result, error) {
		m.Author = by(ctx, m.Author)
		return h.S.Correct(ctx, sc.Tenant, m)
	})
}
