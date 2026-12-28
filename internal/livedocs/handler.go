// LiveDocsService over the domain.

package livedocs

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1/livedocsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ livedocsv1connect.LiveDocsServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return livedocsv1connect.NewLiveDocsServiceHandler(h, opts...)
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

// PutDocument makes or changes a document.
func (h *Handler) PutDocument(ctx context.Context, r *connect.Request[pb.PutDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutDocumentRequest) (*pb.Document, error) {
		return h.S.Put(ctx, sc, m.Id, m.Definition, by(ctx, m.Author))
	})
}

// GetDocument reads a document.
func (h *Handler) GetDocument(ctx context.Context, r *connect.Request[pb.GetDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetDocumentRequest) (*pb.Document, error) {
		return h.S.Get(ctx, sc, m.Id, m.KnownAt)
	})
}

// ListDocuments lists the documents.
func (h *Handler) ListDocuments(ctx context.Context, r *connect.Request[pb.ListDocumentsRequest]) (
	*connect.Response[pb.ListDocumentsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListDocumentsRequest) (
		*pb.ListDocumentsResponse, error) {
		ds, err := h.S.List(ctx, sc)
		return &pb.ListDocumentsResponse{Documents: ds}, err
	})
}

// DeleteDocument deletes a document.
func (h *Handler) DeleteDocument(ctx context.Context, r *connect.Request[pb.DeleteDocumentRequest]) (
	*connect.Response[pb.DeleteDocumentResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteDocumentRequest) (
		*pb.DeleteDocumentResponse, error) {
		return &pb.DeleteDocumentResponse{}, h.S.Delete(ctx, sc, m.Id, by(ctx, m.Author))
	})
}

// RefreshDocument has a document written again.
func (h *Handler) RefreshDocument(ctx context.Context, r *connect.Request[pb.RefreshDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.RefreshDocumentRequest) (*pb.Document, error) {
		return h.S.Refresh(ctx, sc, m.Id, m.SectionId)
	})
}

// EditSection puts a person's words in the place of a section.
func (h *Handler) EditSection(ctx context.Context, r *connect.Request[pb.EditSectionRequest]) (
	*connect.Response[pb.Document], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.EditSectionRequest) (*pb.Document, error) {
		return h.S.Edit(ctx, sc, m.Id, m.SectionId, m.OwnWords, by(ctx, m.Author))
	})
}

// ListVersions lists the texts of a document.
func (h *Handler) ListVersions(ctx context.Context, r *connect.Request[pb.ListVersionsRequest]) (
	*connect.Response[pb.ListVersionsResponse], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListVersionsRequest) (
		*pb.ListVersionsResponse, error) {
		vs, err := h.S.Versions(ctx, sc, m.Id)
		return &pb.ListVersionsResponse{Versions: vs}, err
	})
}

// PreviewDocument writes a document without keeping it.
func (h *Handler) PreviewDocument(ctx context.Context, r *connect.Request[pb.PreviewDocumentRequest]) (
	*connect.Response[pb.Text], error) {
	return answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PreviewDocumentRequest) (*pb.Text, error) {
		return h.S.Preview(ctx, sc, m)
	})
}

// ListTemplates lists descriptions to start from.
func (h *Handler) ListTemplates(context.Context, *connect.Request[pb.ListTemplatesRequest]) (
	*connect.Response[pb.ListTemplatesResponse], error) {
	return connect.NewResponse(&pb.ListTemplatesResponse{Templates: templates()}), nil
}
