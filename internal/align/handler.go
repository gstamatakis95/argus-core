// The AlignService handler: every call is bound to the caller's scope. Unknown elements and terms are not found,
// refused decisions are invalid arguments, and writes under a time-travel view fail a precondition.

package align

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1/alignv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Service implements AlignService over an aligner.
type Service struct {
	Al *Aligner
}

var _ alignv1connect.AlignServiceHandler = (*Service)(nil)

// NewService makes the handler.
func NewService(al *Aligner) *Service {
	return &Service{Al: al}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return alignv1connect.NewAlignServiceHandler(s, opts...)
	}
}

// bind binds the aligner to the scope of a call: the request's when it names one (a caller bound to a tenant may
// not name another), else the context's. The returned context carries that scope.
func (s *Service) bind(ctx context.Context, sc *commonv1.Scope) (*Aligner, context.Context, error) {
	cur, ok := scope.From(ctx)
	if !ok {
		cur = scope.Default
	}
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		want, err := scope.New(sc.GetTenant(), sc.GetNamespace())
		if err != nil {
			return nil, ctx, connect.NewError(connect.CodeInvalidArgument, err)
		}
		if p, ok := rpc.PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != want.Tenant {
			return nil, ctx, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
		}
		cur = want
	}
	a, err := s.Al.For(ctx, cur)
	return a, scope.With(ctx, cur), err
}

// rpcErr maps an error to its RPC code.
func rpcErr(err error) error {
	var ke *KeyError
	var ve *ValueError
	var ce *connect.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.As(err, &ke):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.As(err, &ve):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

// reviewer is the reviewer of a request, "reviewer" when unset.
func reviewer(r string) string {
	return orStr(r, "reviewer")
}

// View returns every class and property with its slots.
func (s *Service) View(ctx context.Context, req *connect.Request[alignv1.ViewRequest]) (
	*connect.Response[alignv1.ViewResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := a.View(store.WithView(ctx, registry.Point(req.Msg.GetAt())))
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(viewMsg(v)), nil
}

// Refresh runs the matcher again. Decided rows are kept.
func (s *Service) Refresh(ctx context.Context, req *connect.Request[alignv1.RefreshRequest]) (
	*connect.Response[alignv1.RefreshResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	st, err := a.Refresh(ctx, reviewer(req.Msg.GetReviewer()))
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(&alignv1.RefreshResponse{State: stateMsg(st)}), nil
}

// Decide applies one person's decision on a slot.
func (s *Service) Decide(ctx context.Context, req *connect.Request[alignv1.DecideRequest]) (
	*connect.Response[alignv1.DecideResponse], error) {
	m := req.Msg
	a, ctx, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	d, err := a.Decide(ctx, Decision{ElementID: m.GetId(), Vocab: m.GetVocab(), Action: m.GetAction(),
		Term: m.GetTerm(), Relation: m.GetRelation(), By: reviewer(m.GetReviewer()), Note: m.GetNote()})
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(&alignv1.DecideResponse{State: d.State, Term: d.Term, Relation: d.Relation}), nil
}

// BulkAccept accepts every strong undecided suggestion.
func (s *Service) BulkAccept(ctx context.Context, req *connect.Request[alignv1.BulkAcceptRequest]) (
	*connect.Response[alignv1.BulkAcceptResponse], error) {
	m := req.Msg
	a, ctx, err := s.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	minConf := 0.9
	if m.MinConfidence != nil {
		minConf = m.GetMinConfidence()
	}
	b, err := a.BulkAccept(ctx, minConf, m.GetVocab(), m.GetKind(), reviewer(m.GetReviewer()))
	if err != nil {
		return nil, rpcErr(err)
	}
	out := &alignv1.BulkAcceptResponse{Accepted: i32(b.Accepted)}
	for _, it := range b.Items {
		out.Items = append(out.Items, &alignv1.BulkItem{Element: it.Element, Term: it.Term})
	}
	return connect.NewResponse(out), nil
}

// SearchTerms finds standard terms by name or by words of their definition.
func (s *Service) SearchTerms(_ context.Context, req *connect.Request[alignv1.SearchTermsRequest]) (
	*connect.Response[alignv1.SearchTermsResponse], error) {
	m := req.Msg
	ix, err := GetIndex("none")
	if err != nil {
		return nil, rpcErr(err)
	}
	limit := int(m.GetLimit())
	if m.GetLimit() <= 0 {
		limit = 12
	}
	out := &alignv1.SearchTermsResponse{}
	for _, t := range ix.SearchTerms(m.GetQ(), m.GetKind(), m.GetVocab(), min(limit, 40)) {
		out.Terms = append(out.Terms, termMsg(t.Brief()))
	}
	return connect.NewResponse(out), nil
}

// GetTerm returns one standard term with where it sits.
func (s *Service) GetTerm(_ context.Context, req *connect.Request[alignv1.GetTermRequest]) (
	*connect.Response[alignv1.GetTermResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, rpcErr(err)
	}
	d, err := TermInfo(reg, req.Msg.GetId())
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(termDetailMsg(d)), nil
}

// ListVocabularies lists every known vocabulary.
func (s *Service) ListVocabularies(context.Context, *connect.Request[alignv1.ListVocabulariesRequest]) (
	*connect.Response[alignv1.ListVocabulariesResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, rpcErr(err)
	}
	out := &alignv1.ListVocabulariesResponse{}
	for _, v := range reg.List() {
		out.Vocabularies = append(out.Vocabularies, vocabMsg(v.Meta()))
	}
	return connect.NewResponse(out), nil
}

// Mappings returns the rows an export carries.
func (s *Service) Mappings(ctx context.Context, req *connect.Request[alignv1.MappingsRequest]) (
	*connect.Response[alignv1.MappingsResponse], error) {
	a, ctx, err := s.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	statuses := []string{"accepted"}
	if req.Msg.GetMappings() == "all" {
		statuses = append(statuses, "suggested")
	}
	rows, err := a.Mappings(store.WithView(ctx, registry.Point(req.Msg.GetAt())), statuses...)
	if err != nil {
		return nil, rpcErr(err)
	}
	out := &alignv1.MappingsResponse{}
	for _, r := range rows {
		out.Mappings = append(out.Mappings, &alignv1.Mapping{ElementId: r.ElementID, ElementKind: r.ElementKind,
			Term: slotTermMsg(&r.SlotTerm)})
	}
	return connect.NewResponse(out), nil
}
