// The AlignService handler. Unknown elements and terms are not found, refused decisions are invalid arguments, and
// writes under a time-travel view fail a precondition.

package align

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1/alignv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// Edits changes the ontology for Take, together with the matches of what it added.
type Edits interface {
	// Together keeps all that fn writes, or nothing when it fails.
	Together(ctx context.Context, fn func(ctx context.Context) error) error
	// Edit applies ops and names the change set, the elements that were added and the ops that were refused.
	Edit(ctx context.Context, ops []registry.Op, by, why string) (changeset string, added []string, failed []Refused,
		err error)
}

// Service implements AlignService over an aligner.
type Service struct {
	Al    *Aligner
	Edits Edits
}

var _ alignv1connect.AlignServiceHandler = (*Service)(nil)

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return alignv1connect.NewAlignServiceHandler(s, opts...)
	}
}

// in is the aligner of the scope of a call.
func (s *Service) in(ctx context.Context) (*Aligner, error) {
	return s.Al.For(ctx, scope.Of(ctx))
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
	return cmp.Or(r, "reviewer")
}

// View returns every class and property with its slots.
func (s *Service) View(ctx context.Context, req *connect.Request[alignv1.ViewRequest]) (
	*connect.Response[alignv1.ViewResponse], error) {
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	v, err := a.View(store.At(ctx, registry.Point(req.Msg.GetAt())))
	return rpc.As[alignv1.ViewResponse](v, rpcErr(err))
}

// Refresh runs the matcher again. Decided rows are kept.
func (s *Service) Refresh(ctx context.Context, req *connect.Request[alignv1.RefreshRequest]) (
	*connect.Response[alignv1.RefreshResponse], error) {
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	st, err := a.Refresh(ctx, reviewer(req.Msg.GetReviewer()))
	return rpc.As[alignv1.RefreshResponse](map[string]any{"state": st}, rpcErr(err))
}

// Decide applies one person's decision on a slot.
func (s *Service) Decide(ctx context.Context, req *connect.Request[alignv1.DecideRequest]) (
	*connect.Response[alignv1.DecideResponse], error) {
	m := req.Msg
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	d, err := a.Decide(ctx, Decision{ElementID: m.GetId(), Vocab: m.GetVocab(), Action: m.GetAction(),
		Term: m.GetTerm(), Relation: m.GetRelation(), By: reviewer(m.GetReviewer()), Note: m.GetNote()})
	return rpc.As[alignv1.DecideResponse](d, rpcErr(err))
}

// BulkAccept accepts every strong undecided suggestion.
func (s *Service) BulkAccept(ctx context.Context, req *connect.Request[alignv1.BulkAcceptRequest]) (
	*connect.Response[alignv1.BulkAcceptResponse], error) {
	m := req.Msg
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	sure := 0.9
	if m.MinConfidence != nil {
		sure = m.GetMinConfidence()
	}
	b, err := a.BulkAccept(ctx, sure, m.GetVocab(), m.GetKind(), reviewer(m.GetReviewer()))
	return rpc.As[alignv1.BulkAcceptResponse](b, rpcErr(err))
}

// SearchTerms finds standard terms by name or by words of their definition.
func (s *Service) SearchTerms(_ context.Context, req *connect.Request[alignv1.SearchTermsRequest]) (
	*connect.Response[alignv1.SearchTermsResponse], error) {
	m := req.Msg
	ix, err := GetIndex("none")
	if err != nil {
		return nil, rpcErr(err)
	}
	limit := 12
	if m.GetLimit() > 0 {
		limit = min(int(m.GetLimit()), 40)
	}
	out := []TermBrief{}
	for _, t := range ix.SearchTerms(m.GetQ(), m.GetKind(), m.GetVocab(), limit) {
		out = append(out, t.Brief())
	}
	return rpc.As[alignv1.SearchTermsResponse](map[string]any{"terms": out}, nil)
}

// GetTerm returns one standard term with where it sits.
func (s *Service) GetTerm(_ context.Context, req *connect.Request[alignv1.GetTermRequest]) (
	*connect.Response[alignv1.GetTermResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, rpcErr(err)
	}
	d, err := TermInfo(reg, req.Msg.GetId())
	return rpc.As[alignv1.GetTermResponse](d, rpcErr(err))
}

// ListVocabularies lists every known vocabulary.
func (s *Service) ListVocabularies(context.Context, *connect.Request[alignv1.ListVocabulariesRequest]) (
	*connect.Response[alignv1.ListVocabulariesResponse], error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, rpcErr(err)
	}
	out := []VocabMeta{}
	for _, v := range reg.List() {
		out = append(out, v.Meta())
	}
	return rpc.As[alignv1.ListVocabulariesResponse](map[string]any{"vocabularies": out}, nil)
}

// Mappings returns the rows an export carries.
func (s *Service) Mappings(ctx context.Context, req *connect.Request[alignv1.MappingsRequest]) (
	*connect.Response[alignv1.MappingsResponse], error) {
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	statuses := []string{"accepted"}
	if req.Msg.GetMappings() == "all" {
		statuses = append(statuses, "suggested")
	}
	rows, err := a.Mappings(store.At(ctx, registry.Point(req.Msg.GetAt())), statuses...)
	return rpc.As[alignv1.MappingsResponse](map[string]any{"mappings": rows}, rpcErr(err))
}

// History returns the decisions about the match of an element.
func (s *Service) History(ctx context.Context, req *connect.Request[alignv1.HistoryRequest]) (
	*connect.Response[alignv1.HistoryResponse], error) {
	if req.Msg.GetId() == "" {
		return nil, rpcErr(&ValueError{Msg: "id is required"})
	}
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	es, err := a.History(ctx, req.Msg.GetId(), req.Msg.GetVocab())
	return rpc.As[alignv1.HistoryResponse](map[string]any{"events": es}, rpcErr(err))
}

// Offers returns what the matched standard class has for one of ours.
func (s *Service) Offers(ctx context.Context, req *connect.Request[alignv1.OffersRequest]) (
	*connect.Response[alignv1.OffersResponse], error) {
	if req.Msg.GetId() == "" || req.Msg.GetVocab() == "" {
		return nil, rpcErr(&ValueError{Msg: "id and vocab are required"})
	}
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	x, err := a.Offers(ctx, req.Msg.GetId(), req.Msg.GetVocab())
	return rpc.As[alignv1.OffersResponse](x, rpcErr(err))
}

// Take adds what was picked from the offers to the ontology as one change, each matched to the term it comes from.
func (s *Service) Take(ctx context.Context, req *connect.Request[alignv1.TakeRequest]) (
	*connect.Response[alignv1.TakeResponse], error) {
	m := req.Msg
	if m.GetId() == "" || m.GetVocab() == "" || len(m.GetTerms()) == 0 {
		return nil, rpcErr(&ValueError{Msg: "id, vocab and terms are required"})
	}
	a, err := s.in(ctx)
	if err != nil {
		return nil, err
	}
	picks := make([]Take, len(m.GetTerms()))
	for i, t := range m.GetTerms() {
		picks[i] = Take{Term: t.GetTerm(), Label: t.GetLabel(), Range: t.GetRange()}
	}
	var out *Taken
	err = s.Edits.Together(ctx, func(ctx context.Context) error {
		out, err = a.take(ctx, s.Edits, m.GetId(), m.GetVocab(), reviewer(m.GetReviewer()), picks)
		return err
	})
	return rpc.As[alignv1.TakeResponse](out, rpcErr(err))
}
