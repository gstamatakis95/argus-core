// The suggestions of agents over ReviewService. Agents make them with the agent tools, so there is no call to add one.

package review

import (
	"context"

	"connectrpc.com/connect"

	reviewv1 "github.com/gstamatakis95/argus-core/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// suggestionPage is how many suggestions a page holds when the caller names no limit.
const suggestionPage = 20

// ListSuggestions reads a page of suggestions.
func (h *Handler) ListSuggestions(ctx context.Context, req *connect.Request[reviewv1.ListSuggestionsRequest]) (
	*connect.Response[reviewv1.ListSuggestionsResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	limit := int(m.GetLimit())
	if limit <= 0 {
		limit = suggestionPage
	}
	l, err := r.SuggestionsList(ctx, m.GetState(), int(m.GetOffset()), limit)
	if err != nil {
		return nil, codeOf(err)
	}
	out := &reviewv1.ListSuggestionsResponse{Total: int32(l.Total), Counts: map[string]int32{}}
	for k, n := range l.Counts {
		out.Counts[k] = int32(n)
	}
	for _, s := range l.Items {
		out.Suggestions = append(out.Suggestions, &reviewv1.Suggestion{Id: store.Str(s, "id"),
			Kind: store.Str(s, "kind"), Status: store.Str(s, "status"), Agent: store.Str(s, "agent"),
			Why: store.Str(s, "why"), Times: int32(store.Int(s, "times")), FactId: store.Str(s, "fact_id"),
			ResultId: store.Str(s, "result_id"), DecidedBy: store.Str(s, "decided_by"), Note: store.Str(s, "note"),
			CreatedAt: tsOf(store.Str(s, "created_at")), Detail: toStruct(s)})
	}
	return connect.NewResponse(out), nil
}

// DecideSuggestion accepts or rejects a suggestion.
func (h *Handler) DecideSuggestion(ctx context.Context, req *connect.Request[reviewv1.DecideSuggestionRequest]) (
	*connect.Response[reviewv1.DecideSuggestionResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	status, fact, err := r.DecideSuggestion(ctx, m.GetSuggestionId(), m.GetAction(), m.GetNote(), who(m.GetAuthor()))
	return reply(&reviewv1.DecideSuggestionResponse{Status: status, FactId: fact}, err)
}
