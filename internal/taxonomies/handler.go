// TaxonomiesService over the domain.

package taxonomies

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1/taxonomiesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ taxonomiesv1connect.TaxonomiesServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return taxonomiesv1connect.NewTaxonomiesServiceHandler(h, opts...)
}

// ListTaxonomies lists the taxonomies.
func (h *Handler) ListTaxonomies(ctx context.Context, r *connect.Request[pb.ListTaxonomiesRequest]) (
	*connect.Response[pb.ListTaxonomiesResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ListTaxonomiesRequest) (*pb.ListTaxonomiesResponse,
		error) {
		return h.S.All(ctx, sc)
	})
}

// CreateTaxonomy starts a taxonomy.
func (h *Handler) CreateTaxonomy(ctx context.Context, r *connect.Request[pb.CreateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CreateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Create(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// GetTaxonomy reads a taxonomy.
func (h *Handler) GetTaxonomy(ctx context.Context, r *connect.Request[pb.GetTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.One(ctx, sc, m.Id)
	})
}

// UpdateTaxonomy changes how a taxonomy is kept.
func (h *Handler) UpdateTaxonomy(ctx context.Context, r *connect.Request[pb.UpdateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UpdateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Update(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// DeleteTaxonomy removes a taxonomy.
func (h *Handler) DeleteTaxonomy(ctx context.Context, r *connect.Request[pb.DeleteTaxonomyRequest]) (
	*connect.Response[pb.DeleteTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.DeleteTaxonomyRequest) (*pb.DeleteTaxonomyResponse,
		error) {
		return &pb.DeleteTaxonomyResponse{}, h.S.Delete(ctx, sc, m.Id, rpc.By(ctx, m.Author))
	})
}

// GetSubject reads a subject.
func (h *Handler) GetSubject(ctx context.Context, r *connect.Request[pb.GetSubjectRequest]) (
	*connect.Response[pb.GetSubjectResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetSubjectRequest) (*pb.GetSubjectResponse,
		error) {
		return h.S.Subject(ctx, sc, m)
	})
}

// GetDocumentSubjects lists the subjects of a document.
func (h *Handler) GetDocumentSubjects(ctx context.Context, r *connect.Request[pb.GetDocumentSubjectsRequest]) (
	*connect.Response[pb.GetDocumentSubjectsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.GetDocumentSubjectsRequest) (*pb.GetDocumentSubjectsResponse, error) {
		return h.S.OfDocument(ctx, sc, m.DocumentId)
	})
}

// ChangeTaxonomy changes a tree.
func (h *Handler) ChangeTaxonomy(ctx context.Context, r *connect.Request[pb.ChangeTaxonomyRequest]) (
	*connect.Response[pb.ChangeTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ChangeTaxonomyRequest) (*pb.ChangeTaxonomyResponse,
		error) {
		return h.S.Change(ctx, sc, m, rpc.By(ctx, m.Author))
	})
}

// PlaceDocument decides about one document.
func (h *Handler) PlaceDocument(ctx context.Context, r *connect.Request[pb.PlaceDocumentRequest]) (
	*connect.Response[pb.PlaceDocumentResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PlaceDocumentRequest) (*pb.PlaceDocumentResponse,
		error) {
		id, err := h.S.Place(ctx, sc, m, rpc.By(ctx, m.Author))
		return &pb.PlaceDocumentResponse{ChangeId: id}, err
	})
}

// ListSuggestions lists suggestions.
func (h *Handler) ListSuggestions(ctx context.Context, r *connect.Request[pb.ListSuggestionsRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ListSuggestionsRequest) (*pb.ListSuggestionsResponse, error) {
		got, err := h.S.Suggestions(ctx, sc, m.TaxonomyId, m.Decided)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// DecideSuggestion makes a suggested change or turns it down.
func (h *Handler) DecideSuggestion(ctx context.Context, r *connect.Request[pb.DecideSuggestionRequest]) (
	*connect.Response[pb.DecideSuggestionResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.DecideSuggestionRequest) (*pb.DecideSuggestionResponse, error) {
		id, err := h.S.Decide(ctx, sc, m.Id, m.Accept, rpc.By(ctx, m.Author))
		return &pb.DecideSuggestionResponse{ChangeId: id}, err
	})
}

// AskForChanges looks for changes now.
func (h *Handler) AskForChanges(ctx context.Context, r *connect.Request[pb.AskForChangesRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.AskForChangesRequest) (*pb.ListSuggestionsResponse,
		error) {
		got, err := h.S.Look(ctx, sc, m)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// ListChanges lists what was done.
func (h *Handler) ListChanges(ctx context.Context, r *connect.Request[pb.ListChangesRequest]) (
	*connect.Response[pb.ListChangesResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListChangesRequest) (*pb.ListChangesResponse,
		error) {
		got, err := h.S.Changes(ctx, sc, m.TaxonomyId, int(m.Limit))
		return &pb.ListChangesResponse{Changes: got}, err
	})
}

// UndoChange takes a change back.
func (h *Handler) UndoChange(ctx context.Context, r *connect.Request[pb.UndoChangeRequest]) (
	*connect.Response[pb.UndoChangeResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UndoChangeRequest) (*pb.UndoChangeResponse,
		error) {
		return &pb.UndoChangeResponse{}, h.S.Undo(ctx, sc, m.Id, rpc.By(ctx, m.Author))
	})
}

// ExportTaxonomy writes a taxonomy as a file.
func (h *Handler) ExportTaxonomy(ctx context.Context, r *connect.Request[pb.ExportTaxonomyRequest]) (
	*connect.Response[pb.ExportTaxonomyResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ExportTaxonomyRequest) (*pb.ExportTaxonomyResponse,
		error) {
		return h.S.Export(ctx, sc, m.Id, m.Format)
	})
}
