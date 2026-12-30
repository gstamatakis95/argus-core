// TaxonomiesService over the domain.

package taxonomies

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1/taxonomiesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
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

// ListTaxonomies lists the taxonomies.
func (h *Handler) ListTaxonomies(ctx context.Context, r *connect.Request[pb.ListTaxonomiesRequest]) (
	*connect.Response[pb.ListTaxonomiesResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListTaxonomiesRequest) (*pb.ListTaxonomiesResponse,
		error) {
		return h.S.All(ctx, sc)
	})
}

// CreateTaxonomy starts a taxonomy.
func (h *Handler) CreateTaxonomy(ctx context.Context, r *connect.Request[pb.CreateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.CreateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Create(ctx, sc, m, by(ctx, m.Author))
	})
}

// GetTaxonomy reads a taxonomy.
func (h *Handler) GetTaxonomy(ctx context.Context, r *connect.Request[pb.GetTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.One(ctx, sc, m.Id)
	})
}

// UpdateTaxonomy changes how a taxonomy is kept.
func (h *Handler) UpdateTaxonomy(ctx context.Context, r *connect.Request[pb.UpdateTaxonomyRequest]) (
	*connect.Response[pb.Taxonomy], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UpdateTaxonomyRequest) (*pb.Taxonomy, error) {
		return h.S.Update(ctx, sc, m, by(ctx, m.Author))
	})
}

// DeleteTaxonomy removes a taxonomy.
func (h *Handler) DeleteTaxonomy(ctx context.Context, r *connect.Request[pb.DeleteTaxonomyRequest]) (
	*connect.Response[pb.DeleteTaxonomyResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteTaxonomyRequest) (*pb.DeleteTaxonomyResponse,
		error) {
		return &pb.DeleteTaxonomyResponse{}, h.S.Delete(ctx, sc, m.Id, by(ctx, m.Author))
	})
}

// GetSubject reads a subject.
func (h *Handler) GetSubject(ctx context.Context, r *connect.Request[pb.GetSubjectRequest]) (
	*connect.Response[pb.GetSubjectResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetSubjectRequest) (*pb.GetSubjectResponse, error) {
		return h.S.Subject(ctx, sc, m)
	})
}

// GetDocumentSubjects lists the subjects of a document.
func (h *Handler) GetDocumentSubjects(ctx context.Context, r *connect.Request[pb.GetDocumentSubjectsRequest]) (
	*connect.Response[pb.GetDocumentSubjectsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.GetDocumentSubjectsRequest) (*pb.GetDocumentSubjectsResponse, error) {
		return h.S.OfDocument(ctx, sc, m.DocumentId)
	})
}

// ChangeTaxonomy changes a tree.
func (h *Handler) ChangeTaxonomy(ctx context.Context, r *connect.Request[pb.ChangeTaxonomyRequest]) (
	*connect.Response[pb.ChangeTaxonomyResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ChangeTaxonomyRequest) (*pb.ChangeTaxonomyResponse,
		error) {
		return h.S.Change(ctx, sc, m, by(ctx, m.Author))
	})
}

// PlaceDocument decides about one document.
func (h *Handler) PlaceDocument(ctx context.Context, r *connect.Request[pb.PlaceDocumentRequest]) (
	*connect.Response[pb.PlaceDocumentResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PlaceDocumentRequest) (*pb.PlaceDocumentResponse,
		error) {
		id, err := h.S.Place(ctx, sc, m, by(ctx, m.Author))
		return &pb.PlaceDocumentResponse{ChangeId: id}, err
	})
}

// ListSuggestions lists suggestions.
func (h *Handler) ListSuggestions(ctx context.Context, r *connect.Request[pb.ListSuggestionsRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.ListSuggestionsRequest) (*pb.ListSuggestionsResponse, error) {
		got, err := h.S.Suggestions(ctx, sc, m.TaxonomyId, m.Decided)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// DecideSuggestion makes a suggested change or turns it down.
func (h *Handler) DecideSuggestion(ctx context.Context, r *connect.Request[pb.DecideSuggestionRequest]) (
	*connect.Response[pb.DecideSuggestionResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope,
		m *pb.DecideSuggestionRequest) (*pb.DecideSuggestionResponse, error) {
		id, err := h.S.Decide(ctx, sc, m.Id, m.Accept, by(ctx, m.Author))
		return &pb.DecideSuggestionResponse{ChangeId: id}, err
	})
}

// AskForChanges looks for changes now.
func (h *Handler) AskForChanges(ctx context.Context, r *connect.Request[pb.AskForChangesRequest]) (
	*connect.Response[pb.ListSuggestionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.AskForChangesRequest) (*pb.ListSuggestionsResponse,
		error) {
		got, err := h.S.Look(ctx, sc, m)
		return &pb.ListSuggestionsResponse{Suggestions: got}, err
	})
}

// ListChanges lists what was done.
func (h *Handler) ListChanges(ctx context.Context, r *connect.Request[pb.ListChangesRequest]) (
	*connect.Response[pb.ListChangesResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListChangesRequest) (*pb.ListChangesResponse, error) {
		got, err := h.S.Changes(ctx, sc, m.TaxonomyId, int(m.Limit))
		return &pb.ListChangesResponse{Changes: got}, err
	})
}

// UndoChange takes a change back.
func (h *Handler) UndoChange(ctx context.Context, r *connect.Request[pb.UndoChangeRequest]) (
	*connect.Response[pb.UndoChangeResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.UndoChangeRequest) (*pb.UndoChangeResponse, error) {
		return &pb.UndoChangeResponse{}, h.S.Undo(ctx, sc, m.Id, by(ctx, m.Author))
	})
}

// ExportTaxonomy writes a taxonomy as a file.
func (h *Handler) ExportTaxonomy(ctx context.Context, r *connect.Request[pb.ExportTaxonomyRequest]) (
	*connect.Response[pb.ExportTaxonomyResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ExportTaxonomyRequest) (*pb.ExportTaxonomyResponse,
		error) {
		return h.S.Export(ctx, sc, m.Id, m.Format)
	})
}
