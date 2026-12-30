// RecordsService over the domain.

package records

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1/recordsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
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

// FindRecords filters the records.
func (h *Handler) FindRecords(ctx context.Context, r *connect.Request[pb.FindRecordsRequest]) (
	*connect.Response[pb.FindRecordsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.FindRecordsRequest) (*pb.FindRecordsResponse,
		error) {
		return h.S.Find(ctx, sc, m)
	})
}

// GetFields lists the fields of the records.
func (h *Handler) GetFields(ctx context.Context, r *connect.Request[pb.GetFieldsRequest]) (
	*connect.Response[pb.GetFieldsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetFieldsRequest) (*pb.GetFieldsResponse, error) {
		return h.S.Fields(ctx, sc, m)
	})
}

// GetRecord reads one record.
func (h *Handler) GetRecord(ctx context.Context, r *connect.Request[pb.GetRecordRequest]) (
	*connect.Response[pb.Record], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetRecordRequest) (*pb.Record, error) {
		return h.S.Get(ctx, sc, m.Id)
	})
}

// ListKinds lists the kinds.
func (h *Handler) ListKinds(ctx context.Context, r *connect.Request[pb.ListKindsRequest]) (
	*connect.Response[pb.ListKindsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListKindsRequest) (*pb.ListKindsResponse, error) {
		return h.S.Kinds(ctx, sc)
	})
}

// SetKind changes or makes a kind.
func (h *Handler) SetKind(ctx context.Context, r *connect.Request[pb.SetKindRequest]) (
	*connect.Response[pb.SetKindResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.SetKindRequest) (*pb.SetKindResponse, error) {
		return h.S.Set(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}
