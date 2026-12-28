// Package search is hybrid search over the knowledge graph and its sources (the port of Python's search). Retrieval
// runs in this order: anchor in Postgres (ids, names, aliases, trigrams), fall back to
// the index for anchors only when nothing anchors, expand in Postgres with a bitemporal recursive CTE at the
// question's point, rank inside the expanded subgraph (BM25, vectors and graph distance, fused by reciprocal
// rank), put what was found in order with a reranker (ports/rerank), and hydrate from the store. Core keeps the index
// in process, the platform plugs OpenSearch in behind the Index port. Every result carries why it ranked.
package search

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ErrInvalid marks a request that cannot be searched as asked.
var ErrInvalid = errors.New("invalid search")

// invalid wraps ErrInvalid with the message the Python service gives.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// searchable are the kinds a search may ask for.
var searchable = []string{"entities", "facts", "chunks", "schema", "documents"}

// Options are the seams of a Service.
type Options struct {
	Knowledge *knowledge.Knowledge
	Registry  Registry
	Docs      docs.Reader
	Index     Index
	DB        db.DB
	Embed     llmgateway.Embedder
	Gen       llmgateway.Generator
	Reranker  rerank.Reranker
	Graph     func(*store.Store) Graph
}

// Service is the search domain.
type Service struct {
	o       Options
	follow  *follower
	mu      sync.Mutex
	embeds  map[scope.Scope]Embedder
	past    []pastIndex
	graphs  map[scope.Scope]Graph
	scopes  seenScopes
	failing failingScopes
}

// New makes the search domain. A nil index is the in-process one, a nil registry an empty ontology.
func New(o Options) *Service {
	if o.Index == nil {
		o.Index = index.NewLocal()
	}
	if o.Registry == nil {
		o.Registry = StaticRegistry{}
	}
	if o.Graph == nil {
		o.Graph = func(st *store.Store) Graph { return RowGraph{St: st} }
	}
	return &Service{o: o, follow: newFollower(o.Index, o.DB), embeds: map[scope.Scope]Embedder{},
		graphs:  map[scope.Scope]Graph{},
		scopes:  seenScopes{seen: map[scope.Scope]time.Time{}},
		failing: failingScopes{since: map[scope.Scope]time.Time{}}}
}

// Bound is the search domain bound to one scope.
type Bound struct {
	s *Service
	K *knowledge.Knowledge
	P *Projector
}

// For binds the domain to the context's scope (its own when the context has none).
func (s *Service) For(ctx context.Context) (*Bound, error) {
	k := s.o.Knowledge
	if sc, ok := scope.From(ctx); ok {
		var err error
		if k, err = k.For(ctx, sc); err != nil {
			return nil, err
		}
	}
	x := &Explorer{K: k.Store(), Review: k.Review(), Docs: s.o.Docs, Registry: s.o.Registry}
	b := &Bound{s: s, K: k, P: &Projector{X: x}}
	emb, err := s.embedder(ctx, k.Store().Scope())
	if err != nil {
		return nil, err
	}
	b.P.Embedder = emb
	return b, nil
}

// Explorer is the bound read models.
func (b *Bound) Explorer() *Explorer {
	return b.P.X
}

// embedder returns the scope's embedder, rebuilding the index when the setting named another one. It
// fails while the settings cannot be read, since the embedder that needs no model would replace the vectors of the one
// the namespace wants.
func (s *Service) embedder(ctx context.Context, sc scope.Scope) (Embedder, error) {
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	spec := kset.Effective(ctx).GetSearch().GetEmbedder()
	e, err := MakeEmbedder(ctx, spec, s.o.Embed, nil)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.embeds[sc]; ok && old.Name() == e.Name() {
		return old, nil
	}
	if _, ok := s.embeds[sc]; ok {
		s.follow.forget(sc)
	}
	s.embeds[sc] = e
	return e, nil
}

// graph returns the scope's graph.
func (b *Bound) graph() Graph {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	sc := b.K.Store().Scope()
	g, ok := b.s.graphs[sc]
	if !ok {
		g = b.s.o.Graph(b.K.Store())
		b.s.graphs[sc] = g
	}
	return g
}

// Refresh brings the index up to date with the version log.
func (b *Bound) Refresh(ctx context.Context, force bool) (map[string]int, error) {
	return b.s.follow.Refresh(store.Live(ctx), b.P, force)
}

// Reindex rebuilds documents from the rows, every kind when none is named.
func (b *Bound) Reindex(ctx context.Context, kinds []string) (map[string]int, error) {
	ctx = store.Live(ctx)
	var own []string
	for _, k := range kinds {
		if !ofDocuments(k) {
			own = append(own, k)
		}
	}
	out := map[string]int{}
	if len(kinds) == 0 || len(own) > 0 {
		got, err := b.s.follow.Rebuild(ctx, b.P, own)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, got)
	}
	if len(kinds) > 0 && len(own) == len(kinds) {
		return out, nil
	}
	if b.P.X.Docs.Store == nil {
		return out, nil
	}
	got, err := b.P.X.Docs.Reindex(ctx)
	maps.Copy(out, got)
	return out, err
}

// Status says how many documents are indexed, how far behind the log the index is, and what ranks them.
func (b *Bound) Status(ctx context.Context) (map[string]any, error) {
	if _, err := b.Refresh(ctx, false); err != nil {
		return nil, err
	}
	counts, err := b.s.o.Index.Counts(ctx, b.K.Store().Scope())
	if err != nil {
		return nil, err
	}
	if b.P.X.Docs.Store != nil {
		sources, err := b.P.X.Docs.Indexed(ctx)
		if err != nil {
			return nil, err
		}
		maps.Copy(counts, sources)
	}
	lag, err := b.s.follow.Lag(ctx, b.P)
	if err != nil {
		return nil, err
	}
	return map[string]any{"engine": b.s.o.Index.Name(), "embedder": b.P.Embedder.Name(), "documents": counts,
		"lag_seconds": lag, "store": b.K.Store().DB().Engine()}, nil
}

// Request is one search.
type Request struct {
	Q            string
	Kinds        []string
	Mode         string
	Limit        int
	Filters      map[string]map[string]any
	When         When
	BudgetTokens int
	Trace        bool
	Recipe       string
	Reranker     string // the reranker by name, which wins over the settings and the recipe
	Center       string
	Models       *commonv1.Models
	ForAsk       bool
	RunID        string  // what the spend of a reranker is booked on
	BudgetUSD    float64 // the most that run may spend, 0 for the gateway's own cap
	VectorWeight *float64
}

// check validates a request the way the Python service does, and writes its times the way stored ones are written. What
// will be believed later cannot be told, so a transaction time that is not over yet is the latest belief, which the
// live index answers. A request without a time on an axis looks at the time that the context views.
func (r *Request) check(ctx context.Context) error {
	if r.Mode == "" {
		r.Mode = "hybrid"
	}
	if r.Mode != "hybrid" && r.Mode != "lexical" && r.Mode != "vector" {
		return invalid("mode is one of hybrid, lexical, vector")
	}
	var kinds []string
	for _, k := range r.Kinds {
		if !slices.Contains(searchable, k) {
			return invalid("unknown kind '%s' (entities, facts, chunks, schema, documents)", k)
		}
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	r.Kinds = kinds
	r.When = viewed(ctx, r.When)
	var err error
	if r.When, err = r.When.Norm(); err != nil {
		return invalid("%s", err.Error())
	}
	if r.When.TxFrom != "" || r.When.TxTo != "" {
		return invalid("transaction time is searched at a point: give tx_at (and optionally valid_at)")
	}
	if r.When.TxAt >= bitemporal.Today() {
		r.When.TxAt = ""
	}
	return nil
}

// viewed is the time of a request, with the time that the context views on an axis for which the request names none.
func viewed(ctx context.Context, w When) When {
	p := store.ViewOf(ctx)
	if p == nil {
		return w
	}
	if w.ValidAt == "" && w.ValidFrom == "" && w.ValidTo == "" {
		w.ValidAt = p.ValidAt
	}
	if w.TxAt == "" && w.TxFrom == "" && w.TxTo == "" {
		w.TxAt = p.TxAt
	}
	return w
}

// plan is what one search works with once anchored and expanded.
type plan struct {
	r       recipe
	order   rerank.Reranker
	req     Request
	ix      Index
	past    *pastIndex // what a search of an earlier transaction time reads, nil for the present
	sc      scope.Scope
	qvec    []float32
	anchors []Anchor
	reach   *Reach
	near    map[string]bool
	weights map[string]float64
}

// Search runs one search: one ranked list per kind, merged into one list.
func (b *Bound) Search(ctx context.Context, req Request) (map[string]any, error) {
	t0 := time.Now()
	if err := req.check(ctx); err != nil {
		return nil, err
	}
	ctx, end := telemetry.Span(ctx, "argus.search", req.Mode, map[string]string{"mode": req.Mode})
	out, err := b.search(ctx, req, t0)
	end(err)
	telemetry.Timed("argus.search.latency", t0, map[string]string{"mode": req.Mode})
	if err == nil {
		telemetry.Count("argus.search.queries", 1, map[string]string{"mode": req.Mode})
		telemetry.Histogram("argus.search.results", float64(len(out["results"].([]map[string]any))),
			map[string]string{"mode": req.Mode})
	}
	return out, err
}

// search is Search without the telemetry.
func (b *Bound) search(ctx context.Context, req Request, t0 time.Time) (map[string]any, error) {
	r, err := forCall(ctx, req.Recipe, req.ForAsk)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	if len(req.Kinds) == 0 {
		req.Kinds = r.Scopes
	}
	if req.Limit <= 0 {
		req.Limit = r.Limit
	}
	req.Q = strings.TrimSpace(req.Q)
	tr := map[string]any{"mode": req.Mode, "engine": b.s.o.Index.Name(), "embedder": b.P.Embedder.Name(),
		"retrievers": []map[string]any{}, "recipe": r.Name}
	if req.Q == "" {
		out := map[string]any{"query": req.Q, "results": []map[string]any{}, "by_kind": map[string]any{}}
		if req.Trace {
			out["trace"] = tr
		}
		return out, nil
	}
	p, err := b.prepare(ctx, r, req)
	if err != nil {
		return nil, err
	}
	if req.When.TxAt != "" {
		tr["engine"] = "in-process"
	}
	return b.run(ctx, p, tr, t0)
}

// prepare picks the index for the time asked, embeds the query, anchors and expands.
func (b *Bound) prepare(ctx context.Context, r recipe, req Request) (*plan, error) {
	p := &plan{r: r, req: req, sc: b.K.Store().Scope(), ix: b.s.o.Index}
	var err error
	if p.order, err = b.s.reranker(ctx, r, req.Reranker); err != nil {
		return nil, invalid("%s", err.Error())
	}
	if req.When.TxAt != "" {
		if p.past, err = b.pastIndex(ctx, req.When); err != nil {
			return nil, err
		}
		p.ix = p.past.ix
	} else if _, err := b.Refresh(ctx, false); err != nil {
		return nil, err
	}
	w := r.VectorWeight
	if req.VectorWeight != nil {
		w = *req.VectorWeight
	}
	p.weights = map[string]float64{"lexical": 2 * (1 - w), "vector": 2 * w, "graph": r.GraphWeight}
	if req.Mode != "lexical" && w > 0 {
		vs, err := b.P.Embedder.Embed(ctx, []string{req.Q})
		if err != nil {
			return nil, err
		}
		if len(vs) != 1 {
			return nil, fmt.Errorf("the embedder %s gave %d vectors for one text", b.P.Embedder.Name(), len(vs))
		}
		p.qvec = vs[0]
	}
	if err := b.anchor(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// anchor finds the anchors (Postgres first, the index only when nothing anchors) and walks from them.
func (b *Bound) anchor(ctx context.Context, p *plan) error {
	if !p.r.Anchor && p.req.Center == "" {
		return nil
	}
	var err error
	if p.r.Anchor {
		if p.anchors, err = b.named(ctx, p); err != nil {
			return err
		}
		if len(p.anchors) == 0 {
			if p.anchors, err = b.fallbackAnchors(ctx, p); err != nil {
				return err
			}
		}
	}
	ids := make([]string, 0, len(p.anchors)+1)
	for _, a := range p.anchors {
		ids = append(ids, a.ID)
	}
	if p.req.Center != "" && !slices.Contains(ids, p.req.Center) {
		ids = append(ids, p.req.Center)
	}
	if len(ids) == 0 {
		return nil
	}
	pt := bitemporal.Point{ValidAt: p.req.When.ValidAt, TxAt: p.req.When.TxAt}
	if p.reach, err = b.graph().Expand(ctx, ids, pt, max(0, p.r.MaxHops), max(1, p.r.FanOut)); err != nil {
		return err
	}
	if len(p.anchors) > 0 {
		p.near = map[string]bool{}
		for n := range p.reach.Nodes {
			p.near[n] = true
		}
	}
	return nil
}

// maxAnchors is how many entities that a query names a search starts from.
const maxAnchors = 5

// named are the entities a query names: those of today, or for an earlier transaction time those known then, under the
// names they had.
func (b *Bound) named(ctx context.Context, p *plan) ([]Anchor, error) {
	if p.past != nil {
		return anchorsAmong(p.past.ents, p.req.Q, maxAnchors), nil
	}
	return b.graph().Anchor(ctx, p.req.Q, maxAnchors)
}

// fallbackAnchors asks the index for entities that match the query strongly: a lexical hit, or a vector at least
// half-way similar. It returns anchor ids and nothing else.
func (b *Bound) fallbackAnchors(ctx context.Context, p *plan) ([]Anchor, error) {
	got, err := p.ix.Rank(ctx, p.sc, query{Kind: "entities", Text: p.req.Q, Vec: p.qvec, Size: 3})
	if err != nil {
		return nil, err
	}
	var out []Anchor
	seen := map[string]bool{}
	for _, m := range []string{"lexical", "vector"} {
		for _, id := range got.Lists[m] {
			if seen[id] || (m == "vector" && got.Scores[m][id] < 0.5) {
				continue
			}
			seen[id] = true
			out = append(out, Anchor{ID: id, Name: got.Docs[id].Str("name"), Score: got.Scores[m][id], Via: "index"})
		}
	}
	return out[:min(3, len(out))], nil
}

// run finds candidates of every kind, puts all of them in one order and shows the best, together and per kind.
func (b *Bound) run(ctx context.Context, p *plan, tr map[string]any, t0 time.Time) (map[string]any, error) {
	var cands []candidate
	retrievers := []map[string]any{}
	for _, kind := range p.req.Kinds {
		got, rs, err := b.find(ctx, p, kind)
		if err != nil {
			return nil, err
		}
		cands, retrievers = append(cands, got...), append(retrievers, rs...)
	}
	cands, used := reorder(ctx, p, cands)
	merged, byKind := p.rows(cands)
	out := map[string]any{"query": p.req.Q, "results": merged, "by_kind": byKind, "anchors": anchorList(p.anchors),
		"recipe": p.r.Name}
	if p.req.BudgetTokens > 0 {
		kept, used := budget(merged, p.req.BudgetTokens)
		out["results"], out["tokens"], out["budget_tokens"] = kept, used, p.req.BudgetTokens
	}
	if p.req.Trace {
		tr["retrievers"] = retrievers
		tr["took_ms"] = float64(time.Since(t0).Microseconds()/100) / 10
		tr["fusion"] = map[string]any{"method": "reciprocal rank", "k": rrfk}
		tr["reranker"] = used
		out["trace"] = tr
	}
	return out, nil
}

// rows presents the best candidates: the first of all kinds in one list, and the first of each kind.
func (p *plan) rows(cands []candidate) ([]map[string]any, map[string]any) {
	merged, by := []map[string]any{}, map[string][]map[string]any{}
	for _, c := range cands {
		if len(merged) == p.req.Limit && len(by[c.kind]) == p.req.Limit {
			continue
		}
		row := present(c.kind, c.doc)
		row["score"], row["explain"] = c.Score, c.Explain
		if p.req.Trace {
			row["ranks"] = c.Ranks
		}
		if len(merged) < p.req.Limit {
			merged = append(merged, row)
		}
		if len(by[c.kind]) < p.req.Limit {
			by[c.kind] = append(by[c.kind], row)
		}
	}
	byKind := map[string]any{}
	for _, k := range p.req.Kinds {
		byKind[k] = append([]map[string]any{}, by[k]...)
	}
	return merged, byKind
}

// anchorList is the anchors as JSON values.
func anchorList(as []Anchor) []map[string]any {
	out := make([]map[string]any, len(as))
	for i, a := range as {
		out[i] = map[string]any{"id": a.ID, "name": a.Name, "score": a.Score, "via": a.Via}
	}
	return out
}

// budget keeps results until their text would pass the token budget (four characters a token), always one.
func budget(rows []map[string]any, tokens int) ([]map[string]any, int) {
	used := 0
	kept := []map[string]any{}
	for _, r := range rows {
		cost := max(1, len([]rune(str(r["text"])+str(r["table_header"])+str(r["label"])))/4)
		if len(kept) > 0 && used+cost > tokens {
			break
		}
		kept = append(kept, r)
		used += cost
	}
	return kept, used
}

// find lists the candidates of one kind, best first: the methods, their fusion and the boosts of the recipe.
func (b *Bound) find(ctx context.Context, p *plan, kind string) ([]candidate, []map[string]any, error) {
	q := query{Kind: kind, Text: p.req.Q, Vec: p.qvec, Size: p.r.pool(kind), Filters: p.req.Filters[kind],
		When: p.req.When.Valid(), Methods: p.r.Methods, Vectors: p.order.Info().Vectors}
	if p.near != nil && p.r.Subgraph[kind] {
		q.Near = p.near
	}
	got, err := b.rank(ctx, p, q)
	if err != nil {
		return nil, nil, err
	}
	order := make([]string, 0, 3)
	lists := map[string][]string{}
	var rs []map[string]any
	for _, m := range got.Order {
		if p.req.Mode == "hybrid" || p.req.Mode == m {
			order, lists[m] = append(order, m), got.Lists[m]
			rs = append(rs, map[string]any{"kind": kind, "retriever": m, "hits": len(got.Lists[m])})
		}
	}
	if p.reach != nil && slices.Contains(p.r.Methods, "graph") && p.req.Mode == "hybrid" {
		lists["graph"] = graphList(kind, got, lists, p.reach)
		order = append(order, "graph")
		rs = append(rs, map[string]any{"kind": kind, "retriever": "graph", "hits": len(lists["graph"])})
	}
	fused := RRF(order, lists, p.weights)
	b.explain(fused, got, kind, p)
	out := make([]candidate, len(fused))
	for i, f := range fused {
		out[i] = candidate{Fused: f, kind: kind, doc: got.Docs[f.ID]}
	}
	return out, rs, nil
}

// rank asks whoever holds a kind: the document store for passages and documents, the index for the rest.
func (b *Bound) rank(ctx context.Context, p *plan, q query) (ranked, error) {
	if ofDocuments(q.Kind) {
		return b.rankDocuments(ctx, p, q)
	}
	return p.ix.Rank(ctx, p.sc, q)
}

// graphList orders the candidates the other methods found by hops from the anchors, and those as far away by their best
// place in the other lists.
func graphList(kind string, got ranked, lists map[string][]string, reach *Reach) []string {
	best := map[string]int{}
	var ids []string
	for _, l := range lists {
		for i, id := range l {
			if at, seen := best[id]; seen {
				best[id] = min(at, i)
				continue
			}
			best[id] = i
			if _, ok := hopsOf(kind, got.Docs[id], reach); ok {
				ids = append(ids, id)
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, _ := hopsOf(kind, got.Docs[ids[i]], reach)
		c, _ := hopsOf(kind, got.Docs[ids[j]], reach)
		if a != c {
			return a < c
		}
		if a, c := best[ids[i]], best[ids[j]]; a != c {
			return a < c
		}
		return ids[i] < ids[j]
	})
	return ids
}

// hopsOf is how many hops from the anchors a document is: an entity's own, a fact's nearest end's.
func hopsOf(kind string, d Doc, reach *Reach) (int, bool) {
	if reach == nil || d == nil {
		return 0, false
	}
	switch kind {
	case "entities":
		h, ok := reach.Nodes[d.Str("id")]
		return h, ok
	case "facts":
		best, found := 0, false
		for _, e := range d.Strings("ends") {
			if h, ok := reach.Nodes[e]; ok && (!found || h < best) {
				best, found = h, true
			}
		}
		return best, found
	}
	return 0, false
}
