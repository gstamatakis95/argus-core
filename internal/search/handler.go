// The argus.search.v1.SearchService handler: each call is bound to its scope (the request's, else the call's) and
// answered from the domain. The whole result travels in result_json so the gateway serves the REST paths unchanged.

package search

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"sort"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	searchv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1/searchv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// DBSchema is the name of the search domain's Postgres schema.
const DBSchema = "search"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns the search schema's SQL migrations. The store's own come first.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Handler serves SearchService over a Service.
type Handler struct {
	S *Service
}

var _ searchv1connect.SearchServiceHandler = (*Handler)(nil)

// Mount returns the service's path and handler.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return searchv1connect.NewSearchServiceHandler(h, opts...)
}

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, knowledge.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	}
	return err
}

// bind returns the domain for the request's scope, else the call's.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (context.Context, *Bound, error) {
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		s, err := scope.New(sc.GetTenant(), sc.GetNamespace())
		if err != nil {
			return ctx, nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ctx = scope.With(ctx, s)
	}
	b, err := h.S.For(ctx)
	return ctx, b, err
}

// kindOf maps a kind as the API names it (entity, fact, term, passage, document, or the plural) to the index's.
func kindOf(k string) string {
	switch strings.ToLower(k) {
	case "entity", "entities":
		return "entities"
	case "fact", "facts":
		return "facts"
	case "term", "terms", "schema":
		return "schema"
	case "passage", "passages", "chunk", "chunks":
		return "chunks"
	case "document", "documents":
		return "documents"
	}
	return k
}

// WhenOf reads a time point: a valid time at midnight UTC is a day, any other an instant.
func WhenOf(t *commonv1.TimePoint) When {
	w := When{}
	if t == nil {
		return w
	}
	if v := t.GetValidAt(); v != nil {
		w.ValidAt = dayOrInstant(v)
	}
	if k := t.GetKnownAt(); k != nil {
		w.TxAt = bitemporal.Micros(k.AsTime())
	}
	return w
}

// dayOrInstant writes a timestamp as a day when it is midnight UTC.
func dayOrInstant(t *timestamppb.Timestamp) string {
	u := t.AsTime().UTC()
	if u.Hour() == 0 && u.Minute() == 0 && u.Second() == 0 && u.Nanosecond() == 0 {
		return u.Format("2006-01-02")
	}
	return bitemporal.Micros(u)
}

// Search runs one hybrid search.
func (h *Handler) Search(ctx context.Context, r *connect.Request[searchv1.SearchRequest]) (
	*connect.Response[searchv1.SearchResponse], error) {
	m := r.Msg
	ctx, b, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	req := Request{Q: m.GetQuery(), Mode: m.GetMode(), Limit: int(m.GetLimit()), When: WhenOf(m.GetAt()),
		Recipe: m.GetRecipe(), Center: m.GetCenter(), Models: m.GetModels(), Trace: true,
		Reranker: m.GetReranker(), BudgetTokens: int(m.GetBudgetTokens())}
	if req.Limit <= 0 {
		req.Limit = int(kset.Effective(ctx).GetSearch().GetLimit())
	}
	if m.GetVectorWeight() > 0 {
		w := m.GetVectorWeight()
		req.VectorWeight = &w
	}
	for _, k := range m.GetKinds() {
		req.Kinds = append(req.Kinds, kindOf(k))
	}
	out, err := b.Search(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(responseOf(out)), nil
}

// responseOf turns a result into the response message.
func responseOf(out map[string]any) *searchv1.SearchResponse {
	rows, _ := out["results"].([]map[string]any)
	resp := &searchv1.SearchResponse{Total: int64(len(rows)), Recipe: loose.String(out["recipe"])}
	resp.Anchors = append(resp.Anchors, anchorsOf(out)...)
	for _, r := range rows {
		resp.Hits = append(resp.Hits, hitOf(r))
	}
	if b, err := json.Marshal(out); err == nil {
		resp.ResultJson = string(b)
	}
	return resp
}

// anchorsOf lists the anchor ids of a result.
func anchorsOf(out map[string]any) []string {
	as, _ := out["anchors"].([]map[string]any)
	ids := make([]string, len(as))
	for i, a := range as {
		ids[i] = loose.String(a["id"])
	}
	return ids
}

// hitOf turns one result into a hit.
func hitOf(r map[string]any) *searchv1.Hit {
	h := &searchv1.Hit{Kind: loose.String(r["kind"]), Id: loose.String(r["id"]), Title: Text(r["label"]),
		Snippet: Text(r["text"]),
		Fields:  map[string]string{}}
	h.Score, _ = r["score"].(float64)
	ks := make([]string, 0, len(r))
	for k := range r {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		switch k {
		case "kind", "id", "label", "text", "score", "explain", "ranks":
			continue
		}
		if s, ok := r[k].(string); ok {
			h.Fields[k] = s
		} else if r[k] != nil {
			if b, err := json.Marshal(r[k]); err == nil {
				h.Fields[k] = string(b)
			}
		}
	}
	if e, ok := r["explain"].(*Explain); ok && e != nil {
		h.Explanation = explanationOf(e)
	}
	return h
}

// explanationOf turns an explanation into its message.
func explanationOf(e *Explain) *searchv1.Explanation {
	out := &searchv1.Explanation{Methods: map[string]*searchv1.MethodScore{}, Fused: e.Fused, Reranker: e.Reranker,
		Recipe: e.Recipe, Anchor: e.Anchor, Hops: int32(e.Hops), Path: e.Path, Boosts: e.Boosts, Relevance: e.Relevance}
	for m, s := range e.Methods {
		out.Methods[m] = &searchv1.MethodScore{Score: s.Score, Rank: int32(s.Rank)}
	}
	return out
}

// Similar lists the entities that may be the same thing as one, by name and by vector.
func (h *Handler) Similar(ctx context.Context, r *connect.Request[searchv1.SimilarRequest]) (
	*connect.Response[searchv1.SearchResponse], error) {
	ctx, b, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	limit := int(r.Msg.GetLimit())
	if limit <= 0 {
		limit = 10
	}
	out, err := b.Similar(ctx, r.Msg.GetEntityId(), limit, r.Msg.GetModels())
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(responseOf(map[string]any{"results": out, "recipe": "flat"})), nil
}

// Similar lists the entities that may be the same thing as one, at the time that the context views.
func (b *Bound) Similar(ctx context.Context, id string, limit int, models *commonv1.Models) ([]map[string]any,
	error) {
	e, err := b.K.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, knowledge.ErrNotFound
	}
	q := strings.Join(append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...), " ")
	res, err := b.Search(ctx, Request{Q: q, Kinds: []string{"entities"}, Mode: "hybrid", Limit: limit + 1,
		Recipe: "flat", Models: models})
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range res["results"].([]map[string]any) {
		if loose.String(x["id"]) != store.Str(e, "id") && len(out) < limit {
			out = append(out, x)
		}
	}
	return out, nil
}

// Status says where the index stands.
func (h *Handler) Status(ctx context.Context, r *connect.Request[searchv1.StatusRequest]) (
	*connect.Response[searchv1.StatusResponse], error) {
	ctx, b, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	return h.status(ctx, b)
}

// status builds the status response.
func (h *Handler) status(ctx context.Context, b *Bound) (*connect.Response[searchv1.StatusResponse], error) {
	st, err := b.Status(ctx)
	if err != nil {
		return nil, codeOf(err)
	}
	resp := &searchv1.StatusResponse{Backend: loose.String(st["engine"]), Embedder: loose.String(st["embedder"]),
		Lag: map[string]int64{"seconds": int64(st["lag_seconds"].(float64))}}
	for _, n := range st["documents"].(map[string]int) {
		resp.Documents += int64(n)
	}
	return connect.NewResponse(resp), nil
}

// Reindex rebuilds the index from the rows.
func (h *Handler) Reindex(ctx context.Context, r *connect.Request[searchv1.ReindexRequest]) (
	*connect.Response[searchv1.StatusResponse], error) {
	ctx, b, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	if _, err := b.Reindex(ctx, nil); err != nil {
		return nil, codeOf(err)
	}
	return h.status(ctx, b)
}

// Embed embeds texts with the hashing embedder, or with the model the spec names through the LLM domain.
func (h *Handler) Embed(ctx context.Context, r *connect.Request[searchv1.EmbedRequest]) (
	*connect.Response[searchv1.EmbedResponse], error) {
	spec := kset.Effective(ctx).GetSearch().GetEmbedder()
	if m := r.Msg.GetModel(); m.GetModel() != "" || m.GetProvider() != "" {
		spec = "llm"
	}
	var models *commonv1.Models
	if m := r.Msg.GetModel(); m != nil {
		models = &commonv1.Models{All: m}
	}
	e, err := MakeEmbedder(ctx, spec, h.S.o.Embed, models)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	vs, err := e.Embed(ctx, r.Msg.GetTexts())
	if err != nil {
		return nil, err
	}
	resp := &searchv1.EmbedResponse{Model: e.Name()}
	for _, v := range vs {
		resp.Vectors = append(resp.Vectors, &searchv1.EmbedResponse_Vector{Values: v})
	}
	return connect.NewResponse(resp), nil
}
