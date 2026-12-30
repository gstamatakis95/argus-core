// AnswerTestsService over the domain.

package answertests

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1/answertestsv1connect"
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

// PutDataset creates or renames a dataset.
func (h *Handler) PutDataset(ctx context.Context, r *connect.Request[pb.PutDatasetRequest]) (
	*connect.Response[pb.Dataset], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutDatasetRequest) (*pb.Dataset, error) {
		return h.S.PutDataset(ctx, sc.Tenant, &pb.Dataset{Id: m.Id, Name: m.Name, Description: m.Description,
			OnlyIn: m.OnlyIn, By: rpc.By(ctx, m.Author)})
	})
}

// ListDatasets lists the datasets that a namespace shares with the others and its own.
func (h *Handler) ListDatasets(ctx context.Context, r *connect.Request[pb.ListDatasetsRequest]) (
	*connect.Response[pb.ListDatasetsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListDatasetsRequest) (*pb.ListDatasetsResponse,
		error) {
		ds, err := h.S.Datasets(ctx, sc)
		return &pb.ListDatasetsResponse{Datasets: ds}, err
	})
}

// DeleteDataset removes a dataset with everything under it.
func (h *Handler) DeleteDataset(ctx context.Context, r *connect.Request[pb.DeleteDatasetRequest]) (
	*connect.Response[pb.DeleteDatasetResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteDatasetRequest) (*pb.DeleteDatasetResponse,
		error) {
		qs, rs, err := h.S.DeleteDataset(ctx, sc.Tenant, m.Id, rpc.By(ctx, m.Author))
		return &pb.DeleteDatasetResponse{Questions: int32(qs), Runs: int32(rs)}, err
	})
}

// PutQuestions adds and replaces questions.
func (h *Handler) PutQuestions(ctx context.Context, r *connect.Request[pb.PutQuestionsRequest]) (
	*connect.Response[pb.PutQuestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutQuestionsRequest) (*pb.PutQuestionsResponse,
		error) {
		qs, err := h.S.PutQuestions(ctx, sc.Tenant, m.DatasetId, m.Questions, rpc.By(ctx, m.Author))
		return &pb.PutQuestionsResponse{Questions: qs}, err
	})
}

// ListQuestions lists the questions of a dataset.
func (h *Handler) ListQuestions(ctx context.Context, r *connect.Request[pb.ListQuestionsRequest]) (
	*connect.Response[pb.ListQuestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListQuestionsRequest) (*pb.ListQuestionsResponse,
		error) {
		qs, hidden, err := h.S.Questions(ctx, sc.Tenant, m.DatasetId)
		return &pb.ListQuestionsResponse{Questions: qs, Hidden: int32(hidden)}, err
	})
}

// DeleteQuestions removes questions.
func (h *Handler) DeleteQuestions(ctx context.Context, r *connect.Request[pb.DeleteQuestionsRequest]) (
	*connect.Response[pb.DeleteQuestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteQuestionsRequest) (
		*pb.DeleteQuestionsResponse, error) {
		n, err := h.S.DeleteQuestions(ctx, sc.Tenant, m.DatasetId, m.Ids, rpc.By(ctx, m.Author))
		return &pb.DeleteQuestionsResponse{Deleted: int32(n)}, err
	})
}

// Import reads questions from a file into a dataset.
func (h *Handler) Import(ctx context.Context, r *connect.Request[pb.ImportRequest]) (
	*connect.Response[pb.PutQuestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ImportRequest) (*pb.PutQuestionsResponse, error) {
		qs, err := parse(m.Filename, m.Data)
		if err != nil {
			return nil, err
		}
		qs, err = h.S.PutQuestions(ctx, sc.Tenant, m.DatasetId, qs, rpc.By(ctx, m.Author))
		return &pb.PutQuestionsResponse{Questions: qs}, err
	})
}

// StartRun queues a run.
func (h *Handler) StartRun(ctx context.Context, r *connect.Request[pb.StartRunRequest]) (
	*connect.Response[pb.Run], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.StartRunRequest) (*pb.Run, error) {
		m.Author = rpc.By(ctx, m.Author)
		return h.S.StartRun(ctx, sc, m)
	})
}

// GetRun reads a run.
func (h *Handler) GetRun(ctx context.Context, r *connect.Request[pb.GetRunRequest]) (
	*connect.Response[pb.Run], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetRunRequest) (*pb.Run, error) {
		return h.S.Run(ctx, sc.Tenant, m.Id)
	})
}

// ListRuns lists runs.
func (h *Handler) ListRuns(ctx context.Context, r *connect.Request[pb.ListRunsRequest]) (
	*connect.Response[pb.ListRunsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListRunsRequest) (*pb.ListRunsResponse, error) {
		rs, err := h.S.Runs(ctx, sc.Tenant, m.DatasetId, int(m.Limit))
		return &pb.ListRunsResponse{Runs: rs}, err
	})
}

// ListResults lists the results of a run.
func (h *Handler) ListResults(ctx context.Context, r *connect.Request[pb.ListResultsRequest]) (
	*connect.Response[pb.ListResultsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListResultsRequest) (*pb.ListResultsResponse,
		error) {
		rs, hidden, err := h.S.Results(ctx, sc.Tenant, m.RunId)
		return &pb.ListResultsResponse{Results: rs, Hidden: int32(hidden)}, err
	})
}

// CancelRun stops a run.
func (h *Handler) CancelRun(ctx context.Context, r *connect.Request[pb.CancelRunRequest]) (
	*connect.Response[pb.Run], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CancelRunRequest) (*pb.Run, error) {
		return h.S.Cancel(ctx, sc.Tenant, m.Id)
	})
}

// CompareRuns compares two runs.
func (h *Handler) CompareRuns(ctx context.Context, r *connect.Request[pb.CompareRunsRequest]) (
	*connect.Response[pb.CompareRunsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CompareRunsRequest) (*pb.CompareRunsResponse,
		error) {
		return h.S.Compare(ctx, sc.Tenant, m.BeforeId, m.AfterId)
	})
}

// CorrectVerdict puts a person's verdict on a result.
func (h *Handler) CorrectVerdict(ctx context.Context, r *connect.Request[pb.CorrectVerdictRequest]) (
	*connect.Response[pb.Result], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CorrectVerdictRequest) (*pb.Result, error) {
		m.Author = rpc.By(ctx, m.Author)
		return h.S.Correct(ctx, sc.Tenant, m)
	})
}
