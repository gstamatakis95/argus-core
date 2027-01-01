// Package search is hybrid search over the knowledge graph and its sources. Retrieval
// runs in this order: anchor in Postgres (ids, names, aliases, trigrams), fall back to
// the index for anchors only when nothing anchors, expand in Postgres with a bitemporal recursive CTE at the
// question's point, rank inside the expanded subgraph (BM25, vectors and graph distance, fused by reciprocal
// rank), put what was found in order with a reranker (ports/rerank), and hydrate from the store. The index is
// behind a port: in Postgres, or in the process. Every result carries why it ranked.
package search

import (
	"cmp"
	"context"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	searchv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/search/v1/searchv1connect"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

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
		o.Index = docs.NewLocalIndex()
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
	Ranking      *settingsv1.Ranking // wins over the settings and the recipe
	Center       string
	Models       *commonv1.Models
	ForAsk       bool
	Timeout      time.Duration // the most it may take, 0 for as long as the context allows
	RunID        string        // what the spend of a reranker is booked on
	BudgetUSD    float64       // the most that run may spend, 0 for the gateway's own cap
	Vectors      bool          // every result carries its vector
}

// check validates a request, and writes its times the way stored ones are written. What
// will be believed later cannot be told, so a transaction time that is not over yet is the latest belief, which the
// live index answers. A request without a time on an axis looks at the time that the context views.
func (r *Request) check(ctx context.Context) error {
	if r.Mode == "" {
		r.Mode = "hybrid"
	}
	if r.Mode != "hybrid" && r.Mode != "lexical" && r.Mode != "vector" {
		return fault.Invalid("mode is one of hybrid, lexical, vector")
	}
	var kinds []string
	for _, k := range r.Kinds {
		if !slices.Contains(searchable, k) {
			return fault.Invalid("unknown kind '%s' (entities, facts, chunks, schema, documents)", k)
		}
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	r.Kinds = kinds
	for _, f := range r.Filters {
		tags, _ := f["review"].([]string)
		if err := CheckTags(tags...); err != nil {
			return err
		}
	}
	r.When = viewed(ctx, r.When)
	var err error
	if r.When, err = r.When.Norm(); err != nil {
		return fault.Invalid("%s", err.Error())
	}
	if r.When.TxFrom != "" || r.When.TxTo != "" {
		return fault.Invalid("transaction time is searched at a point: give tx_at (and optionally valid_at)")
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
	took    map[string]time.Duration // how long each step of the search took, by its name
}

// The steps of a search whose time its trace tells, in order.
const (
	stepQuestion = "question" // what the text names, and its vector
	stepGraph    = "graph"    // the walk from there
	stepFind     = "find"     // words and vectors
	stepJoin     = "join"     // several lists become one
	stepRerank   = "rerank"   // the last order
)

// timed adds the time since a moment to a step.
func (p *plan) timed(step string, since time.Time) { p.took[step] += time.Since(since) }

// steps are the times as the trace shows them.
func (p *plan) steps() []map[string]any {
	out := make([]map[string]any, 0, len(p.took))
	for _, step := range []string{stepQuestion, stepGraph, stepFind, stepJoin, stepRerank} {
		out = append(out, map[string]any{"step": step, "took_ms": millis(p.took[step])})
	}
	return out
}

// millis is a time in milliseconds with two decimals.
func millis(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

// Search runs one search: one ranked list per kind, merged into one list.
func (b *Bound) Search(ctx context.Context, req Request) (map[string]any, error) {
	t0 := time.Now()
	if err := req.check(ctx); err != nil {
		return nil, err
	}
	ctx, stop := fault.Within(ctx, req.Timeout, "The search")
	defer stop()
	ctx, end := telemetry.Span(ctx, "argus.search", req.Mode, map[string]string{"mode": req.Mode})
	out, err := b.search(ctx, req, t0)
	err = fault.InTime(ctx, err)
	end(err)
	telemetry.Timed(ctx, "argus.search.latency", t0, map[string]string{"mode": req.Mode})
	if err == nil {
		telemetry.Count("argus.search.queries", 1, map[string]string{"mode": req.Mode})
		telemetry.Histogram(ctx, "argus.search.results", float64(len(out["results"].([]map[string]any))),
			map[string]string{"mode": req.Mode})
	}
	return out, err
}

// search is Search without the telemetry.
func (b *Bound) search(ctx context.Context, req Request, t0 time.Time) (map[string]any, error) {
	r, err := forCall(ctx, req.Ranking, req.ForAsk)
	if err != nil {
		return nil, err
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
		out := map[string]any{"query": req.Q, "results": []map[string]any{}, "recipe": r.Name}
		if req.Trace {
			out["trace"] = tr
		}
		return out, nil
	}
	p, err := b.prepare(ctx, r, req)
	if err != nil {
		return nil, err
	}
	tr["ranking"] = p.r.ranking()
	if req.When.TxAt != "" {
		tr["engine"] = "in-process"
	}
	return b.run(ctx, p, tr, t0)
}

// prepare picks the index for the time asked, embeds the query, anchors and expands.
func (b *Bound) prepare(ctx context.Context, r recipe, req Request) (*plan, error) {
	p := &plan{r: r, req: req, sc: b.K.Store().Scope(), ix: b.s.o.Index, took: map[string]time.Duration{}}
	start := time.Now()
	var err error
	if p.order, err = b.s.reranker(ctx, r, req.Ranking.GetReranker()); err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	p.r.Reranker = p.order.Info().Name
	if req.When.TxAt != "" {
		if p.past, err = b.pastIndex(ctx, req.When); err != nil {
			return nil, err
		}
		p.ix = p.past.ix
	} else if err := b.catchUp(ctx); err != nil {
		return nil, err
	}
	w := r.VectorWeight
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
	p.took[stepQuestion] = time.Since(start) - p.took[stepGraph]
	return p, nil
}

// catchUp brings the index up to date, and waits for it no longer than the context allows. The work itself goes on:
// building an index can take longer than any search waits, and one that starts over each time would never be done.
func (b *Bound) catchUp(ctx context.Context) error {
	done := make(chan error, 1)
	go func() {
		_, err := b.Refresh(context.WithoutCancel(ctx), false)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// anchor finds the anchors (Postgres first, the index only when nothing anchors) and walks from them.
func (b *Bound) anchor(ctx context.Context, p *plan) error {
	if p.r.Anchors == 0 && p.req.Center == "" {
		return nil
	}
	var err error
	if p.r.Anchors > 0 {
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
	start := time.Now()
	if p.reach, err = b.graph().Expand(ctx, ids, pt, max(0, p.r.MaxHops), max(1, p.r.FanOut)); err != nil {
		return err
	}
	p.timed(stepGraph, start)
	if len(p.anchors) > 0 {
		p.near = map[string]bool{}
		for n := range p.reach.Nodes {
			p.near[n] = true
		}
	}
	return nil
}

// named are the entities a query names: those of today, or for an earlier transaction time those known then, under the
// names they had.
func (b *Bound) named(ctx context.Context, p *plan) ([]Anchor, error) {
	if p.past != nil {
		return anchorsAmong(p.past.ents, p.req.Q, p.r.Anchors), nil
	}
	return b.graph().Anchor(ctx, p.req.Q, p.r.Anchors)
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
	return out[:min(3, p.r.Anchors, len(out))], nil
}

// run finds candidates of every kind, puts all of them in one order and shows the best.
func (b *Bound) run(ctx context.Context, p *plan, tr map[string]any, t0 time.Time) (map[string]any, error) {
	var cands []candidate
	retrievers := []map[string]any{}
	for _, kind := range p.req.Kinds {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		got, rs, err := b.find(ctx, p, kind)
		if err != nil {
			return nil, err
		}
		cands, retrievers = append(cands, got...), append(retrievers, rs...)
	}
	start := time.Now()
	cands, used := reorder(ctx, p, cands)
	p.timed(stepRerank, start)
	merged := p.rows(cands)
	out := map[string]any{"query": p.req.Q, "results": merged, "anchors": anchorList(p.anchors), "recipe": p.r.Name}
	if p.req.BudgetTokens > 0 {
		kept, used := budget(merged, p.req.BudgetTokens)
		out["results"], out["tokens"], out["budget_tokens"] = kept, used, p.req.BudgetTokens
	}
	if p.req.Trace {
		tr["retrievers"] = retrievers
		tr["took_ms"] = float64(time.Since(t0).Microseconds()/100) / 10
		tr["fusion"] = map[string]any{"method": "reciprocal rank", "k": rrfk}
		tr["reranker"], tr["steps"], tr["candidates"] = used, p.steps(), perKind(cands)
		if err := b.traceWalk(ctx, p, tr); err != nil {
			return nil, err
		}
		out["trace"] = tr
	}
	return out, nil
}

// perKind counts the candidates of each kind, before the best are picked.
func perKind(cands []candidate) map[string]any {
	n := map[string]int{}
	for _, c := range cands {
		n[c.kind]++
	}
	out := map[string]any{}
	for kind, k := range n {
		out[kind] = k
	}
	return out
}

// mostWalked is how many entities of a walk the trace names, the nearest first.
const mostWalked = 150

// traceWalk tells where the walk through the graph came: how many entities are how far away, and for the nearest ones
// over which fact and from which entity it got there.
func (b *Bound) traceWalk(ctx context.Context, p *plan, tr map[string]any) error {
	if p.reach == nil {
		return nil
	}
	ids := slices.SortedFunc(maps.Keys(p.reach.Nodes), func(a, c string) int {
		return cmp.Or(cmp.Compare(p.reach.Nodes[a], p.reach.Nodes[c]), strings.Compare(a, c))
	})
	far := make([]int, max(0, p.r.MaxHops)+1)
	for _, id := range ids {
		far[min(p.reach.Nodes[id], len(far)-1)]++
	}
	var over []string
	for _, id := range ids[:min(len(ids), mostWalked)] {
		if path := p.reach.Path[id]; len(path) > 0 {
			over = append(over, path[len(path)-1])
		}
	}
	facts, err := b.P.X.FactsNamed(store.WithView(ctx, bitemporal.Point{TxAt: p.req.When.TxAt}), over)
	if err != nil {
		return err
	}
	by := map[string]knowledge.Cited{}
	for _, f := range facts {
		by[f.ID] = f
	}
	nodes := []map[string]any{}
	for _, id := range ids[:min(len(ids), mostWalked)] {
		nodes = append(nodes, walked(p, id, by))
	}
	tr["walk"] = map[string]any{"entities": far, "facts": len(p.reach.Facts), "nodes": nodes}
	return nil
}

// walked is one entity of a walk: its name, how far it is, and the fact and the entity it was reached from.
func walked(p *plan, id string, by map[string]knowledge.Cited) map[string]any {
	out := map[string]any{"id": id, "hops": p.reach.Nodes[id]}
	for _, a := range p.anchors {
		if a.ID == id {
			out["name"], out["via"] = a.Name, a.Via
		}
	}
	path := p.reach.Path[id]
	if len(path) == 0 {
		return out
	}
	f := by[path[len(path)-1]]
	here, from := f.Object, f.Subject
	if f.Subject != nil && f.Subject.ID == id {
		here, from = f.Subject, f.Object
	}
	out["fact"], out["property"] = f.ID, f.Property.Label
	if here != nil {
		out["name"] = here.Name
	}
	if from != nil {
		out["from"] = from.ID
	}
	return out
}

// rows presents the best candidates of all kinds.
func (p *plan) rows(cands []candidate) []map[string]any {
	out := []map[string]any{}
	for _, c := range cands[:min(len(cands), p.req.Limit)] {
		row := present(c.kind, c.doc)
		row["score"], row["explain"] = c.Score, c.Explain
		if p.req.Trace {
			row["ranks"], row["joined"] = c.Ranks, c.joined
		}
		if p.req.Vectors {
			row["vector"] = c.doc.Vector()
		}
		out = append(out, row)
	}
	return out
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
		cost := max(1, len([]rune(basic.String(r["text"])+basic.String(r["table_header"])+basic.String(r["label"])))/4)
		if len(kept) > 0 && used+cost > tokens {
			break
		}
		kept = append(kept, r)
		used += cost
	}
	return kept, used
}

// find lists the candidates of one kind, best first: the methods, their fusion and the boosts of the recipe. What is
// far from the anchors is left out only when the request names no filter: whoever asks for the facts of one property or
// entity means all of those, and the anchors may be a guess from the words.
func (b *Bound) find(ctx context.Context, p *plan, kind string) ([]candidate, []map[string]any, error) {
	q := query{Kind: kind, Text: p.req.Q, Vec: p.qvec, Size: p.size(kind),
		Filters: p.req.Filters[kind], When: p.req.When.Valid(), Methods: p.r.Methods,
		Vectors: p.req.Vectors || p.order.Info().Vectors}
	if p.near != nil && p.r.confines(kind) && len(q.Filters) == 0 {
		q.Near = p.near
	}
	start := time.Now()
	got, err := b.rank(ctx, p, q)
	if err != nil {
		return nil, nil, err
	}
	p.timed(stepFind, start)
	start = time.Now()
	order := make([]string, 0, 3)
	lists := map[string][]string{}
	var rs []map[string]any
	for _, m := range got.Order {
		if p.req.Mode == "hybrid" || p.req.Mode == m {
			order, lists[m] = append(order, m), got.Lists[m]
			rs = append(rs, map[string]any{"kind": kind, "retriever": m, "hits": len(got.Lists[m])})
		}
	}
	if p.reach != nil && p.r.GraphWeight > 0 && p.req.Mode == "hybrid" {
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
	p.timed(stepJoin, start)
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

// Projected documents and what both layers share to make them (ports/search, internal/kit/docs), under the names this
// package uses.

// Doc is one projected document (ports/search).
type Doc = port.Doc

// query is one ranking request against one kind (ports/search).
type query = port.Query

// ranked is what an index returns (ports/search).
type ranked = port.Ranked

// Index stores and ranks documents (ports/search).
type Index = port.Index

// When is a point or a period on each time axis (ports/search).
type When = port.When

// Embedder turns texts into unit vectors (internal/kit/docs).
type Embedder = docs.Embedder

// Text embedders for the vector half of hybrid search. The default hashes words and needs no model
// (internal/kit/docs), "llm" embeds through the LLM Gateway.

// llmEmbedder embeds through the LLM domain with one model. newLLMEmbedder makes it.
type llmEmbedder struct {
	e     llmgateway.Embedder
	model *commonv1.ModelSpec
	name  string
	dims  atomic.Int64
	runID string  // the run that pays, empty for the calls of the scope that belong to none
	most  float64 // what that run may cost, 0 for the usual limit
}

// newLLMEmbedder settles which model embeds: the one that the request, else the scope and the settings of the process,
// give the embed step.
func newLLMEmbedder(ctx context.Context, e llmgateway.Embedder, models *commonv1.Models) *llmEmbedder {
	l := &llmEmbedder{e: e, model: llmgateway.Resolve(ctx, llmgateway.EmbedStep, models)}
	provider, model := l.model.GetProvider(), l.model.GetModel()
	if n, ok := e.(namer); ok {
		provider, model = n.EmbedsWith(ctx, l.model)
	}
	l.name = "llm"
	for _, part := range []string{provider, model} {
		if part != "" {
			l.name += ":" + part
		}
	}
	return l
}

// ForRun is an embedder whose calls count toward the budget of a run. One that asks no model is returned as it is.
func ForRun(e Embedder, runID string, budgetUSD float64) Embedder {
	l, ok := e.(*llmEmbedder)
	if !ok {
		return e
	}
	return &llmEmbedder{e: l.e, model: l.model, name: l.name, runID: runID, most: budgetUSD}
}

// namer knows which provider and model of its make the vectors when the settings leave that to it. The gateway does.
type namer interface {
	EmbedsWith(ctx context.Context, spec *commonv1.ModelSpec) (provider, model string)
}

// Name is llm with the provider and the model, as far as they are settled. Vectors of two models cannot be compared,
// so an index of vectors under another name is built again.
func (l *llmEmbedder) Name() string { return l.name }

// Dims is the size of the last vectors returned (0 before the first call).
func (l *llmEmbedder) Dims() int {
	return int(l.dims.Load())
}

// mostTexts is how many texts one call embeds. Providers refuse more than 96 to 2,048 at once.
const mostTexts = 96

// Embed asks the LLM domain, in several calls for many texts. It gives one vector for each text or an error.
func (l *llmEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for some := range slices.Chunk(texts, mostTexts) {
		vs, err := l.embed(ctx, some)
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	return out, nil
}

// embed makes the vectors of the texts of one call.
func (l *llmEmbedder) embed(ctx context.Context, texts []string) ([][]float32, error) {
	resp, err := l.e.Embed(ctx, &gatewayv1.EmbedRequest{Model: l.model, Texts: texts,
		Context: &gatewayv1.CallContext{Step: "embed", RunId: l.runID, BudgetUsd: l.most}})
	if err != nil {
		return nil, err
	}
	if n := len(resp.GetVectors()); n != len(texts) {
		return nil, fmt.Errorf("the model gave %d vectors for %d texts", n, len(texts))
	}
	out := make([][]float32, len(resp.GetVectors()))
	for i, v := range resp.GetVectors() {
		out[i] = v.GetValues()
		l.dims.Store(int64(len(out[i])))
	}
	return out, nil
}

// MakeEmbedder makes the embedder a spec names: hash, hash-<dims>, or llm (which falls back to hash when model
// calls are off for the embed step or no LLM is wired).
func MakeEmbedder(ctx context.Context, spec string, e llmgateway.Embedder, models *commonv1.Models) (Embedder, error) {
	switch {
	case spec == "" || spec == "hash":
		return docs.NewHashEmbedder(256), nil
	case strings.HasPrefix(spec, "hash-"):
		n, err := strconv.Atoi(spec[5:])
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
		}
		return docs.NewHashEmbedder(n), nil
	case spec == "llm":
		if e == nil || !kset.LLMOn(ctx, "embed") {
			return docs.NewHashEmbedder(256), nil
		}
		return newLLMEmbedder(ctx, e, models), nil
	}
	return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
}

// Read models of the knowledge graph: a fact joined with its entities, property, review tag and evidence. The fact and
// entity lists with their filters. Every read goes through the knowledge store, so a context that looks at a past point
// reads that point.

// Explorer reads joined views of the graph.
type Explorer struct {
	K        *store.Store
	Review   knowledge.Review
	Docs     docs.Reader
	Registry Registry
	once     *onceRead
}

// onceRead keeps what Load has read, by the point it was read at.
type onceRead struct {
	mu sync.Mutex
	at map[bitemporal.Point]*Lookups
}

// Once is an explorer that reads the names of things once for each point in time. It is made for one question, and does
// not see entities that come later.
func (x *Explorer) Once() *Explorer {
	out := *x
	out.once = &onceRead{at: map[bitemporal.Point]*Lookups{}}
	return &out
}

// Load reads the vocabulary, the entities and the review tags at the context's point. Nobody may change what it
// returns.
func (x *Explorer) Load(ctx context.Context) (*Lookups, error) {
	if x.once == nil {
		return x.load(ctx)
	}
	x.once.mu.Lock()
	defer x.once.mu.Unlock()
	at := bitemporal.Point{}
	if p := store.ViewOf(ctx); p != nil {
		at = *p
	}
	if g := x.once.at[at]; g != nil {
		return g, nil
	}
	g, err := x.load(ctx)
	if err == nil {
		x.once.at[at] = g
	}
	return g, err
}

// load is Load without the memory.
func (x *Explorer) load(ctx context.Context) (*Lookups, error) {
	rows, err := x.K.Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	return x.lookups(ctx, rows)
}

// loadFor is Load for some facts only: it reads the entities they name, and those that took over from a merged one. An
// explorer that reads once has all of them anyway.
func (x *Explorer) loadFor(ctx context.Context, facts []store.Row) (*Lookups, error) {
	if x.once != nil {
		return x.Load(ctx)
	}
	var rows []store.Row
	seen, next := map[string]bool{"": true}, []string{}
	want := func(id string) {
		if !seen[id] {
			seen[id] = true
			next = append(next, id)
		}
	}
	for _, f := range facts {
		want(store.Str(f, "subject_id"))
		want(store.Str(f, "object_id"))
	}
	for len(next) > 0 {
		got, err := x.K.Rows(ctx, knowledge.Entities, store.Query{Where: expr.In("id", next...)})
		if err != nil {
			return nil, err
		}
		next = nil
		for _, e := range got {
			want(store.Str(e, "merged_into"))
		}
		rows = append(rows, got...)
	}
	return x.lookups(ctx, rows)
}

// lookups puts the vocabulary, some entities and the review tags together.
func (x *Explorer) lookups(ctx context.Context, rows []store.Row) (*Lookups, error) {
	o, err := x.Registry.Schema(ctx)
	if err != nil {
		return nil, err
	}
	g := &Lookups{Schema: o, GraphView: knowledge.GraphView{Words: o, Entities: make(map[string]store.Row, len(rows)),
		Tags: map[string]string{}}}
	for _, e := range rows {
		g.Entities[store.Str(e, "id")] = e
	}
	if x.Review != nil {
		if g.Tags, err = x.Review.Tags(ctx); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// Lookups is what one read loads once: the ontology, every entity and the review tags.
type Lookups struct {
	knowledge.GraphView
	Schema *Schema
}

// Active are the entities that are not merged away, oldest first.
func (g *Lookups) Active() []store.Row {
	var out []store.Row
	for _, e := range g.Entities {
		if store.Str(e, "status") == "active" {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b store.Row) int {
		return cmp.Or(cmp.Compare(store.Str(a, "created_at"), store.Str(b, "created_at")),
			cmp.Compare(store.Str(a, "id"), store.Str(b, "id")))
	})
	return out
}

// Evidence reads the evidence of facts in text order, each with its document's title.
func (x *Explorer) Evidence(ctx context.Context, ids []string) (map[string][]knowledge.EvidenceView, error) {
	out := map[string][]knowledge.EvidenceView{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := x.K.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...),
		Order: []expr.Order{expr.Asc("start")}})
	if err != nil || len(rows) == 0 {
		return out, err
	}
	cited := map[string]bool{}
	for _, r := range rows {
		cited[store.Str(r, "doc_id")] = true
	}
	sources, err := titles(ctx, x.Docs, basic.SortedKeys(cited))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		e := knowledge.EvidenceViewOf(r)
		e.DocTitle = e.DocID
		if d, ok := sources[e.DocID]; ok {
			e.DocTitle = d.Title
		}
		out[e.TargetID] = append(out[e.TargetID], e)
	}
	for _, es := range out {
		slices.SortStableFunc(es, func(a, b knowledge.EvidenceView) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start),
				strings.Compare(sources[a.DocID].CreatedAt, sources[b.DocID].CreatedAt), strings.Compare(a.ID, b.ID))
		})
	}
	return out, nil
}

// FactQuery filters the fact list.
type FactQuery struct {
	Q          string
	Review     string
	State      string
	PropertyID string
	ClassID    string
	EntityID   string
	Limit      int
}

// Facts lists the facts that an answer may rest on, newest first, with their evidence. The total counts every match.
func (x *Explorer) Facts(ctx context.Context, q FactQuery) ([]knowledge.Cited, int, error) {
	if err := cmp.Or(CheckTags(q.Review), CheckState(q.State)); err != nil {
		return nil, 0, err
	}
	g, err := x.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	var where []expr.Expr
	if q.PropertyID != "" {
		where = append(where, expr.Eq("property_id", q.PropertyID))
	}
	if q.EntityID != "" {
		where = append(where, expr.Or(expr.Eq("subject_id", q.EntityID), expr.Eq("object_id", q.EntityID)))
	}
	rows, err := x.K.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(where...),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, 0, err
	}
	facts := g.filter(rows, q)
	slices.SortStableFunc(facts, func(a, b knowledge.FactView) int { return cmp.Compare(b.CreatedAt, a.CreatedAt) })
	total := len(facts)
	if q.Limit > 0 && len(facts) > q.Limit {
		facts = facts[:q.Limit]
	}
	out, err := x.Cite(ctx, facts)
	return out, total, err
}

// filter applies the state, class, text and review filters to fact rows.
func (g *Lookups) filter(rows []store.Row, q FactQuery) []knowledge.FactView {
	tags := TagSet(q.Review)
	states, classes := StateSet(q.State, tags), g.Schema.Family(q.ClassID)
	text := textutil.Fold(strings.TrimSpace(q.Q))
	var out []knowledge.FactView
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := g.Fact(a)
		if !f.Aside && f.TouchesClass(classes) && (len(tags) == 0 || tags[f.Review]) && Mentions(f, text) {
			out = append(out, f)
		}
	}
	return out
}

// CheckTags refuses a review tag that does not exist, since a list without a match would read as if there were none.
func CheckTags(tags ...string) error {
	for _, list := range tags {
		for t := range TagSet(list) {
			if !slices.Contains(knowledge.Tags, t) {
				return fault.Invalid("review is one of %s, not %q", strings.Join(knowledge.Tags, ", "), t)
			}
		}
	}
	return nil
}

// states are what a filter by the state of a fact may ask for.
var states = []string{"live", "all", "committed", "pending", "superseded", "rejected", "retracted", "merged"}

// CheckState refuses a state of a fact that does not exist.
func CheckState(state string) error {
	if state != "" && !slices.Contains(states, state) {
		return fault.Invalid("state is one of %s, not %q", strings.Join(states, ", "), state)
	}
	return nil
}

// TagSet reads a list of review tags with commas between them.
func TagSet(list string) map[string]bool {
	out := map[string]bool{}
	for t := range strings.SplitSeq(strings.ToUpper(list), ",") {
		if t = strings.TrimSpace(t); t != "" {
			out[t] = true
		}
	}
	return out
}

// StateSet is the fact states a filter keeps, nil for all of them: "live" (also when empty), "all" or one state. Live
// facts with the tag REJECTED do not exist, so who asks for those means all.
func StateSet(state string, tags map[string]bool) map[string]bool {
	switch {
	case state == "all" || ((state == "" || state == "live") && tags["REJECTED"]):
		return nil
	case state == "" || state == "live":
		return map[string]bool{"committed": true, "pending": true}
	}
	return map[string]bool{state: true}
}

// Mentions tells whether a folded text is in what a fact says.
func Mentions(f knowledge.FactView, folded string) bool {
	if folded == "" {
		return true
	}
	says := docs.Join([]string{f.SubjectName(), f.Property.Label, f.ObjectName(), docs.Text(f.Value)}, " ")
	return strings.Contains(textutil.Fold(says), folded)
}

// Cite adds the evidence of each fact.
func (x *Explorer) Cite(ctx context.Context, facts []knowledge.FactView) ([]knowledge.Cited, error) {
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = f.ID
	}
	evidence, err := x.Evidence(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.Cited, len(facts))
	for i, f := range facts {
		out[i] = f.Cite(evidence[f.ID])
	}
	return out, nil
}

// Fact reads one fact with all its evidence, nil when there is no such fact.
func (x *Explorer) Fact(ctx context.Context, id string) (*knowledge.Cited, error) {
	got, err := x.FactsNamed(ctx, []string{id})
	if err != nil || len(got) == 0 {
		return nil, err
	}
	return &got[0], nil
}

// FactsNamed reads the facts with the given ids, in that order and with all their evidence, without those that do not
// exist.
func (x *Explorer) FactsNamed(ctx context.Context, ids []string) ([]knowledge.Cited, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := x.K.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.In("id", ids...)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	g, err := x.loadFor(ctx, rows)
	if err != nil {
		return nil, err
	}
	evidence, err := x.Evidence(ctx, ids)
	if err != nil {
		return nil, err
	}
	at := map[string]store.Row{}
	for _, a := range rows {
		at[store.Str(a, "id")] = a
	}
	out := make([]knowledge.Cited, 0, len(rows))
	for _, id := range ids {
		if a := at[id]; a != nil {
			out = append(out, g.Fact(a).CiteAll(evidence[id]))
		}
	}
	return out, nil
}

// Entities lists the entities of a class and its subclasses (every class when empty) at a point or within a period of
// the world, by name. The total counts every match, and undated those of them without a date.
func (x *Explorer) Entities(ctx context.Context, classID string, at When, limit int) (out []knowledge.EntityView, total,
	undated int, err error) {
	g, err := x.Load(store.WithView(ctx, bitemporal.Point{ValidAt: at.ValidAt, TxAt: at.TxAt}))
	if err != nil {
		return nil, 0, 0, err
	}
	classes := g.Schema.Family(classID)
	for _, e := range g.Active() {
		from, to := store.Str(e, "valid_from"), store.Str(e, "valid_to")
		if classes != nil && !classes[store.Str(e, "class_id")] ||
			!bitemporal.Overlaps(from, to, at.ValidFrom, at.ValidTo) {
			continue
		}
		out = append(out, *g.Entity(e))
		if from == "" && to == "" {
			undated++
		}
	}
	slices.SortStableFunc(out, func(a, b knowledge.EntityView) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	total = len(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, undated, nil
}

// Following the version log. The knowledge store's version log is its transactional outbox: every write appends
// versions in the same transaction as its rows. A refresh reads the versions that opened or closed since its cursor,
// asks the dependency map which documents they touch and rewrites those. The next cursor is taken once the writes under
// way have ended (store.Patience), so a slow transaction is never missed. When one takes too long the cursor stays and
// the index is behind until a later refresh. The schema carries a stamp, and a new stamp rebuilds the kinds that name
// its elements. Passages are the document store's to follow. The state is kept per scope: in memory, in the search
// schema's kv table when a database is given, and beside the documents when the index is shared by processes
// (ports/search.Keeper), which then take turns through a database lock.

// logPage is how many versions are read from the log at a time.
const logPage = 2000

// follower keeps an index current with the version log.
type follower struct {
	Index Index
	DB    db.DB
	mu    sync.Mutex
	state map[scope.Scope]*followState
}

// followState is where one scope's index stands, mu is held while the scope is refreshed or rebuilt.
type followState struct {
	port.State
	mu      sync.Mutex
	built   bool
	checked time.Time
	log     store.Patience
}

// newFollower makes a follower over an index, d, when set, keeps the cursor in the search schema and the lock that
// lets one process at a time write a shared index.
func newFollower(ix Index, d db.DB) *follower {
	return &follower{Index: ix, DB: d, state: map[scope.Scope]*followState{}}
}

// stateOf returns the state of a scope, creating it.
func (f *follower) stateOf(s scope.Scope) *followState {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state[s]
	if st == nil {
		st = &followState{}
		f.state[s] = st
	}
	return st
}

// forget drops what is known of a scope, so that its next refresh starts over.
func (f *follower) forget(s scope.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.state, s)
}

// Refresh applies what changed since the last refresh. Cheap when nothing did: a new version in the log is seen
// at once (read your own writes), a change of the schema within two seconds, and with force at once.
func (f *follower) Refresh(ctx context.Context, p *Projector, force bool) (map[string]int, error) {
	s := p.X.K.Scope()
	st := f.stateOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.built && !force && time.Since(st.checked) < 2*time.Second {
		cur, err := cursorOf(ctx, p.X.K)
		if err != nil || cur == st.Cursor {
			return nil, err
		}
	}
	var out map[string]int
	err := f.exclusive(ctx, s, func(ctx context.Context) error {
		if err := f.load(ctx, s, p, st); err != nil {
			return err
		}
		var err error
		if !st.built {
			out, err = f.rebuild(ctx, p, st, nil)
			return err
		}
		out, err = f.apply(ctx, p, st)
		return err
	})
	return out, err
}

// apply rewrites the documents that the versions since the cursor touch.
func (f *follower) apply(ctx context.Context, p *Projector, st *followState) (_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "search", "follow")
	defer func() { done(err) }()
	s := p.X.K.Scope()
	st.checked = time.Now()
	before := st.State
	touched, err := f.changed(ctx, p, st)
	if err != nil {
		st.State = before
		return nil, err
	}
	out := map[string]int{}
	for kind, ids := range touched {
		n, err := f.write(ctx, p, s, kind, basic.SortedKeys(ids))
		if err != nil {
			st.State = before
			return nil, err
		}
		out[kind] = n
	}
	if st.State == before {
		return out, nil
	}
	return out, f.save(ctx, s, st)
}

// exclusive runs fn, for a shared index under a database lock of the scope, so that processes take turns writing.
func (f *follower) exclusive(ctx context.Context, s scope.Scope, fn func(ctx context.Context) error) error {
	if _, shared := f.Index.(port.Keeper); !shared || f.DB == nil {
		return fn(ctx)
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "argus_index:"+s.Key(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// load takes over the state a shared index keeps. An index without one, or with vectors of another embedder, is
// built again.
func (f *follower) load(ctx context.Context, s scope.Scope, p *Projector, st *followState) error {
	k, shared := f.Index.(port.Keeper)
	if !shared {
		return nil
	}
	got, ok, err := k.State(ctx, s, port.KnowledgeLayer)
	if err != nil {
		return err
	}
	st.built = ok && got.Embedder == embedderName(p)
	if st.built {
		st.State = got
	}
	return nil
}

// embedderName names the projector's embedder, empty without one.
func embedderName(p *Projector) string {
	if p.Embedder == nil {
		return ""
	}
	return p.Embedder.Name()
}

// Rebuild rebuilds the named kinds (all when empty).
func (f *follower) Rebuild(ctx context.Context, p *Projector, kinds []string) (map[string]int, error) {
	s := p.X.K.Scope()
	st := f.stateOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	var out map[string]int
	err := f.exclusive(ctx, s, func(ctx context.Context) error {
		if err := f.load(ctx, s, p, st); err != nil {
			return err
		}
		if !st.built {
			kinds = nil
		}
		var err error
		out, err = f.rebuild(ctx, p, st, kinds)
		return err
	})
	return out, err
}

// rebuild builds kinds from the rows. The cursor is taken first, so nothing written meanwhile is missed. Building some
// kinds only leaves the cursor where it was, and so does a write under way that takes too long: what came after the old
// cursor is then applied once more. An index that was never built has no cursor to keep and waits.
func (f *follower) rebuild(ctx context.Context, p *Projector, st *followState, kinds []string) (
	_ map[string]int, err error) {
	ctx, done := telemetry.Work(ctx, "search", "rebuild")
	defer func() { done(err) }()
	some, next := len(kinds) > 0, port.State{}
	if !some {
		var err error
		if next, err = f.standing(ctx, p, st); err != nil {
			return nil, err
		}
		kinds = Kinds
	}
	out := map[string]int{}
	for _, kind := range kinds {
		docs, err := p.Build(ctx, kind, nil)
		if err != nil {
			return nil, err
		}
		if err := f.Index.Replace(ctx, p.X.K.Scope(), kind, docs); err != nil {
			return nil, err
		}
		out[kind] = len(docs)
	}
	if some {
		return out, nil
	}
	st.built, st.State, st.checked = true, next, time.Now()
	return out, f.save(ctx, p.X.K.Scope(), st)
}

// standing is the state of an index built from the rows as they are now.
func (f *follower) standing(ctx context.Context, p *Projector, was *followState) (port.State, error) {
	st := port.State{Embedder: embedderName(p), BuiltAt: bitemporal.Today()}
	var err error
	if was.built {
		st.Cursor, err = settledCursor(ctx, p.X.K, was)
	} else {
		err = was.log.Wait(ctx, p.X.K, bookmark(p.X.K, &st.Cursor))
	}
	if err != nil {
		return st, err
	}
	st.Schema, err = schemaStamp(ctx, p)
	return st, err
}

// bookmark notes the newest transaction time in the log. Once the writes under way have ended, no version that is
// committed later begins or ends at or before it.
func bookmark(k *store.Store, cur *string) func(ctx context.Context) error {
	return func(ctx context.Context) (err error) {
		*cur, err = cursorOf(ctx, k)
		return err
	}
}

// settledCursor is the bookmark to go on from: a new one, or the old one when a write under way takes too long.
func settledCursor(ctx context.Context, k *store.Store, st *followState) (string, error) {
	cur := ""
	ok, err := st.log.Settled(ctx, k, bookmark(k, &cur))
	if err != nil || !ok {
		return st.Cursor, err
	}
	return cur, nil
}

// cursorOf is the newest transaction time in the log as it is now. A slow write may still commit behind it, so it says
// whether there is something new and is no place to go on from.
func cursorOf(ctx context.Context, k *store.Store) (string, error) {
	got, err := k.Aggregate(context.WithoutCancel(ctx), store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"},
		store.Agg{Fn: "max", Col: "tx_to"})
	if err != nil {
		return "", err
	}
	cur := ""
	for _, v := range got {
		if s, ok := v.(string); ok && s > cur {
			cur = s
		}
	}
	return cur, nil
}

// touches are the ids of the documents to write again, per kind.
type touches map[string]map[string]bool

// merge adds the documents of another.
func (t touches) merge(m map[string]map[string]bool) {
	for k, ids := range m {
		if t[k] == nil {
			t[k] = map[string]bool{}
		}
		for id := range ids {
			t[k][id] = true
		}
	}
}

// changed reads the versions since the cursor, maps them to the documents they touch and moves the cursor. It waits for
// the writes under way only when the log grew, and reads nothing when they take too long.
func (f *follower) changed(ctx context.Context, p *Projector, st *followState) (touches, error) {
	out, moved := touches{}, 0
	next, err := cursorOf(ctx, p.X.K)
	if err != nil {
		return nil, err
	}
	if next != st.Cursor {
		if next, err = settledCursor(ctx, p.X.K, st); err != nil {
			return nil, err
		}
	}
	if next != st.Cursor {
		if moved, err = readLog(ctx, p, st.Cursor, next, out); err != nil {
			return nil, err
		}
		st.Cursor = next
	}
	telemetry.Count("argus.relay.versions", float64(moved), nil)
	return out, f.stamps(ctx, p, st, out.merge)
}

// readLog adds what the versions touch that began or ended after one transaction time and not after another, and counts
// them.
func readLog(ctx context.Context, p *Projector, after, upto string, out touches) (int, error) {
	opened, err := eachPage(ctx, p, out, func(last store.Row) ([]store.Row, error) {
		return p.X.K.LearnedAfter(ctx, store.MarkOf(last), "", justAfter(after), justAfter(upto), logPage)
	})
	if err != nil || after == "" {
		return opened, err
	}
	closed, err := eachPage(ctx, p, out, func(last store.Row) ([]store.Row, error) {
		where := []expr.Expr{expr.Le("tx_from", after), expr.Gt("tx_to", after), expr.Le("tx_to", upto)}
		if last != nil {
			to := store.Str(last, "tx_to")
			where = append(where, expr.Ge("tx_to", to), expr.Or(expr.Gt("tx_to", to),
				expr.Gt("vid", store.Str(last, "vid"))))
		}
		return p.X.K.RawRows(ctx, store.Versions, store.Query{Where: expr.And(where...),
			Order: []expr.Order{expr.Asc("tx_to"), expr.Asc("vid")}, Limit: logPage})
	})
	return opened + closed, err
}

// justAfter is the next transaction time that there can be, empty for none.
func justAfter(at string) string {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return ""
	}
	return bitemporal.Micros(t.Add(time.Microsecond))
}

// eachPage reads versions page by page, next gets the last row of the page before it, and adds what they touch.
func eachPage(ctx context.Context, p *Projector, out touches, next func(last store.Row) ([]store.Row, error)) (int,
	error) {
	n, last := 0, store.Row(nil)
	for {
		vs, err := next(last)
		if err != nil {
			return n, err
		}
		for _, v := range vs {
			data := store.Map(v, "data")
			if data == nil {
				data = map[string]any{"id": store.Str(v, "id")}
			}
			got, err := p.Affected(ctx, store.Str(v, "kind"), data, nil)
			if err != nil {
				return n, err
			}
			out.merge(got)
		}
		n += len(vs)
		if len(vs) < logPage {
			return n, nil
		}
		last = vs[len(vs)-1]
	}
}

// stamps adds the kinds that carry labels of the ontology when it moved.
func (f *follower) stamps(ctx context.Context, p *Projector, st *followState,
	merge func(map[string]map[string]bool)) error {
	sch, err := schemaStamp(ctx, p)
	if err != nil || sch == st.Schema {
		return err
	}
	st.Schema = sch
	for _, k := range Kinds {
		merge(map[string]map[string]bool{k: {"*": true}})
	}
	return nil
}

// schemaStamp is the version of the ontology.
func schemaStamp(ctx context.Context, p *Projector) (string, error) {
	o, err := p.X.Registry.Schema(ctx)
	if err != nil {
		return "", err
	}
	return o.Version() + "/" + strconv.Itoa(len(o.Classes())) + "/" + strconv.Itoa(len(o.Properties())), nil
}

// write rebuilds named documents of one kind ("*" for all of them) and removes those whose row is gone.
func (f *follower) write(ctx context.Context, p *Projector, s scope.Scope, kind string, ids []string) (int, error) {
	if len(ids) > 0 && ids[0] == "*" {
		docs, err := p.Build(ctx, kind, nil)
		if err != nil {
			return 0, err
		}
		return len(docs), f.Index.Replace(ctx, s, kind, docs)
	}
	docs, err := p.Build(ctx, kind, ids)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	for _, d := range docs {
		keep[d.Str("id")] = true
	}
	var gone []string
	for _, id := range ids {
		if !keep[id] {
			gone = append(gone, id)
		}
	}
	if err := f.Index.Remove(ctx, s, kind, gone); err != nil {
		return 0, err
	}
	return len(docs), f.Index.Put(ctx, s, kind, docs)
}

// save keeps a scope's state: beside the documents of a shared index, and the cursor in the search schema. It keeps
// none for a visit to a scope that nobody made.
func (f *follower) save(ctx context.Context, s scope.Scope, st *followState) error {
	if scope.Visiting(ctx) {
		return nil
	}
	if k, shared := f.Index.(port.Keeper); shared {
		if err := k.Keep(ctx, s, port.KnowledgeLayer, st.State); err != nil {
			return err
		}
	}
	if f.DB == nil {
		return nil
	}
	return f.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		at := map[string]any{"cursor": st.Cursor, "built_at": st.BuiltAt, "engine": f.Index.Name()}
		row := db.Row{"key": stateKey, "value": at}
		if n, err := tx.InsertNew(ctx, kv, kv.Names(), []db.Row{row}); err != nil || n == 1 {
			return err
		}
		_, err := tx.Set(ctx, kv, expr.Eq("key", stateKey), db.Row{"value": at})
		return err
	})
}

// Lag is how long the oldest version the index has not applied has waited, in seconds: 0 when it has all of them, -1
// before the first build.
func (f *follower) Lag(ctx context.Context, p *Projector) (float64, error) {
	st := f.stateOf(p.X.K.Scope())
	st.mu.Lock()
	built, cur := st.built, st.Cursor
	st.mu.Unlock()
	if !built {
		return -1, nil
	}
	newest, err := cursorOf(ctx, p.X.K)
	if err != nil || newest == "" || cur == "" || newest <= cur {
		return 0, err
	}
	since, err := waiting(ctx, p.X.K, cur)
	if err != nil || since == "" {
		return 0, err
	}
	at, err := time.Parse("2006-01-02T15:04:05.999999-07:00", since)
	if err != nil {
		return 0, nil
	}
	return max(0, time.Since(at).Seconds()), nil
}

// waiting is when the first version after a cursor opened or closed, "" when there is none.
func waiting(ctx context.Context, k *store.Store, cur string) (string, error) {
	first := ""
	for _, col := range []string{"tx_from", "tx_to"} {
		got, err := k.Aggregate(context.WithoutCancel(ctx), store.Versions, expr.Gt(col, cur),
			store.Agg{Fn: "min", Col: col})
		if err != nil {
			return "", err
		}
		if s, ok := got[0].(string); ok && s != "" && (first == "" || s < first) {
			first = s
		}
	}
	return first, nil
}

// Fusion. Reciprocal rank fusion joins the methods' lists (score = sum of weight / (k + rank)). Every result keeps the
// record of how it got its place.

// rrfk is the constant of reciprocal rank fusion (internal/kit/docs).
const rrfk = docs.RRFK

// Fused is one result after fusion.
type Fused struct {
	ID      string
	Score   float64
	Ranks   map[string]int
	Explain *Explain
}

// Explain says why a result ranked where it did.
type Explain struct {
	Methods   map[string]MethodScore `json:"methods"`
	Fused     float64                `json:"fused"`
	Reranker  string                 `json:"reranker"`
	Relevance *float64               `json:"relevance,omitempty"`
	Recipe    string                 `json:"recipe"`
	Anchor    string                 `json:"anchor,omitempty"`
	Hops      int                    `json:"hops"`
	Path      []string               `json:"path,omitempty"`
	Boosts    map[string]float64     `json:"boosts,omitempty"`
}

// MethodScore is one method's score and rank for a result.
type MethodScore struct {
	Score float64 `json:"score"`
	Rank  int     `json:"rank"`
}

// round6 rounds to six decimals.
func round6(x float64) float64 {
	return math.Round(x*1e6) / 1e6
}

// RRF fuses ranked lists, each with a weight (1 when missing), in the order given, ties go by id.
func RRF(order []string, lists map[string][]string, weights map[string]float64) []Fused {
	score := map[string]float64{}
	ranks := map[string]map[string]int{}
	for _, name := range order {
		w, ok := weights[name]
		if !ok {
			w = 1
		}
		for i, id := range lists[name] {
			score[id] += w / float64(rrfk+i+1)
			if ranks[id] == nil {
				ranks[id] = map[string]int{}
			}
			ranks[id][name] = i + 1
		}
	}
	out := make([]Fused, 0, len(score))
	for id, s := range score {
		out = append(out, Fused{ID: id, Score: round6(s), Ranks: ranks[id]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// sortFused orders by score, ties by id.
func sortFused(out []Fused) {
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
}

// boost records a multiplier on an explanation.
func boost(e *Explain, name string, f float64) {
	if e.Boosts == nil {
		e.Boosts = map[string]float64{}
	}
	e.Boosts[name] = f
}

// The graph half of retrieval. Anchor finds the entities a query names by id, name or alias, as currently believed (a
// search of the past takes them from its own index).
// Expand walks the live facts between entities from the anchors at the query's point on both axes, capped by hops
// and fan-out. RowGraph does both over the rows of any database. Package graphpg does them in Postgres.

// Anchor is one entity a query names.
type Anchor struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Score float64 `json:"score"`
	Via   string  `json:"via"`
}

// Reach is where the walk from the anchors got: hops per entity and fact, and the facts that led to each entity.
type Reach struct {
	Nodes map[string]int
	Facts map[string]int
	Path  map[string][]string
	From  map[string]string
}

// NewReach is an empty walk.
func NewReach() *Reach {
	return &Reach{Nodes: map[string]int{}, Facts: map[string]int{}, Path: map[string][]string{},
		From: map[string]string{}}
}

// Graph anchors and expands in the store of record.
type Graph interface {
	Anchor(ctx context.Context, text string, limit int) ([]Anchor, error)
	Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach, error)
}

// Phrases are the query's word n-grams of up to four words, longest first, the same normalised, and patterns (with %
// for anything) for the words that may anchor as the start of a word of a name. All are folded (textutil.Fold), so they
// are compared with folded names.
func Phrases(text string) (phrases, normalised, prefixes []string) {
	words := textutil.Words(text)
	var ph, norm, likes []string
	for n := min(4, len(words)); n >= 1; n-- {
		for i := 0; i+n <= len(words); i++ {
			p := strings.Join(words[i:i+n], " ")
			ph, norm = append(ph, p), append(norm, textutil.NormName(p))
		}
	}
	for _, w := range words {
		if utf8.RuneCountInString(w) >= 3 && !stopWords[w] {
			likes = append(likes, w+"%", "% "+w+"%")
		}
	}
	if t := strings.TrimSpace(text); t != "" {
		ph = append(ph, t)
	}
	return ph, norm, likes
}

// stopWords are words that never anchor on their own.
var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "what": true, "which": true,
	"who": true, "how": true, "are": true, "was": true, "has": true, "have": true, "does": true, "did": true,
	"about": true, "from": true, "this": true, "that": true, "there": true, "many": true, "much": true}

// RowGraph is the graph over the rows of a store, on any database. It reads what it needs into memory, which suits
// the amounts a person tries Argus out with.
type RowGraph struct {
	St *store.Store
}

// Anchor finds the entities a query names, and when it names none the ones spelled alike.
func (g RowGraph) Anchor(ctx context.Context, text string, limit int) ([]Anchor, error) {
	ents, err := g.St.RawRows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	return anchorsAmong(ents, text, limit), nil
}

// anchorsAmong finds the entities that a query names among rows in the order of their ids.
func anchorsAmong(ents []store.Row, text string, limit int) []Anchor {
	ph, norm, likes := Phrases(text)
	if len(ph) == 0 {
		return nil
	}
	var out []Anchor
	for _, e := range ents {
		if a, ok := anchorOf(e, ph, norm, likes); ok {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		out = alike(ents, text)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Via != "trigram" && utf8.RuneCountInString(out[i].Name) > utf8.RuneCountInString(out[j].Name)
	})
	return out[:min(len(out), limit)]
}

// anchorOf says whether and how a query names an entity.
func anchorOf(e store.Row, ph, norm, likes []string) (Anchor, bool) {
	a := Anchor{ID: store.Str(e, "id"), Name: store.Str(e, "name")}
	low := textutil.Fold(a.Name)
	switch {
	case slices.Contains(ph, a.ID):
		a.Score, a.Via = 1, "id"
	case slices.Contains(ph, low) || slices.Contains(norm, store.Str(e, "norm")):
		a.Score, a.Via = 0.99, "name"
	case slices.ContainsFunc(store.Strings(e, "aliases"), func(x string) bool {
		return slices.Contains(ph, textutil.Fold(x))
	}):
		a.Score, a.Via = 0.95, "alias"
	case slices.ContainsFunc(likes, func(p string) bool {
		p = strings.TrimSuffix(p, "%")
		if inner, ok := strings.CutPrefix(p, "%"); ok {
			return strings.Contains(low, inner)
		}
		return strings.HasPrefix(low, p)
	}):
		a.Score, a.Via = 0.6, "prefix"
	default:
		return a, false
	}
	return a, true
}

// alike finds the entities whose name shares at least 0.45 of its trigrams with a text, as pg_trgm counts them.
func alike(ents []store.Row, text string) []Anchor {
	want := trigrams(text)
	var out []Anchor
	for _, e := range ents {
		have := trigrams(store.Str(e, "name"))
		both := 0
		for t := range have {
			if want[t] {
				both++
			}
		}
		if all := len(want) + len(have) - both; all > 0 && float64(both)/float64(all) >= 0.45 {
			out = append(out, Anchor{ID: store.Str(e, "id"), Name: store.Str(e, "name"), Via: "trigram",
				Score: float64(both) / float64(all)})
		}
	}
	return out
}

// trigrams are the three-letter runs of a text's words, each word padded with two blanks before and one after.
func trigrams(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range textutil.Words(text) {
		r := []rune("  " + w + " ")
		for i := 0; i+3 <= len(r); i++ {
			out[string(r[i:i+3])] = true
		}
	}
	return out
}

// link is one way along a fact between two entities.
type link struct{ fact, to string }

// links reads the facts between entities that hold at a point, both ways, in order of fact.
func (g RowGraph) links(ctx context.Context, p bitemporal.Point) (map[string][]link, error) {
	validAt := p.ValidAt
	if validAt == "" {
		validAt = bitemporal.Today()[:10]
	}
	live := []string{"committed", "pending"}
	var facts []store.Row
	aside, err := knowledge.AsideIn(store.WithView(ctx, p), g.St)
	if err != nil {
		return nil, err
	}
	if p.IsNow() {
		facts, err = g.St.RawRows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
			expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", bitemporal.Today())),
			expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", validAt))), Order: []expr.Order{expr.Asc("id")}})
	} else {
		live = append(live, "superseded")
		var vs []store.Row
		vs, err = g.St.Snapshot(ctx, knowledge.Assertions.Name, validAt, p.TxAt, true)
		for _, v := range vs {
			f := store.Copy(store.Map(v, "data"))
			f["id"] = v["id"]
			facts = append(facts, f)
		}
	}
	out := map[string][]link{}
	for _, f := range facts {
		id, a, b := store.Str(f, "id"), store.Str(f, "subject_id"), store.Str(f, "object_id")
		if b != "" && a != b && !aside[a] && !aside[b] && slices.Contains(live, store.Str(f, "status")) {
			out[a], out[b] = append(out[a], link{id, b}), append(out[b], link{id, a})
		}
	}
	return out, err
}

// place is where one way through the graph has got to.
type place struct {
	node, anchor string
	path, nodes  []string
}

// walkCap bounds the steps of one walk, for dense graphs.
const walkCap = 20000

// Expand walks from the anchors at a point of the plane, nearest first and never back onto its own path.
func (g RowGraph) Expand(ctx context.Context, anchors []string, p bitemporal.Point, hops, fanOut int) (*Reach,
	error) {
	r := NewReach()
	if len(anchors) == 0 {
		return r, nil
	}
	links, err := g.links(ctx, p)
	if err != nil {
		return nil, err
	}
	var queue []place
	for _, a := range anchors {
		queue = append(queue, place{node: a, anchor: a, nodes: []string{a}})
	}
	for i := 0; i < len(queue); i++ {
		at := queue[i]
		r.Add(at.node, len(at.path), at.path, at.anchor)
		if len(at.path) >= hops {
			continue
		}
		n := 0
		for _, l := range links[at.node] {
			if n == fanOut || len(queue) >= walkCap {
				break
			}
			if slices.Contains(at.nodes, l.to) {
				continue
			}
			n++
			queue = append(queue, place{node: l.to, anchor: at.anchor, path: append(slices.Clone(at.path), l.fact),
				nodes: append(slices.Clone(at.nodes), l.to)})
		}
	}
	return r, nil
}

// Add records one step of the walk, keeping the shortest way to each node and fact.
func (r *Reach) Add(node string, depth int, path []string, anchor string) {
	if d, ok := r.Nodes[node]; !ok || depth < d {
		r.Nodes[node], r.Path[node], r.From[node] = depth, path, anchor
	}
	for i, f := range path {
		if d, ok := r.Facts[f]; !ok || i+1 < d {
			r.Facts[f] = i + 1
			if _, ok := r.Path[f]; !ok || i+1 < len(r.Path[f]) {
				r.Path[f], r.From[f] = path[:i+1], anchor
			}
		}
	}
}

// The argus.search.v1.SearchService handler: each call is bound to its scope (the request's, else the call's) and
// answered from the domain.

// DBSchema is the name of the search domain's Postgres schema.
const DBSchema = "search"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles)
}

// mostResults is how many results one search shows at most.
const mostResults = 200

// The access actions of SearchService: searching and reading the index are ontology.read. A rebuild of the index
// changes nothing anyone can see but costs a scan, so it asks for ontology.edit.

// Calls are the procedures that the domain serves, each with the right it takes.
func (s *Service) Calls() []rpc.Mount {
	edit, read := access.OntologyEdit, access.OntologyRead
	return []rpc.Mount{
		rpc.Call(searchv1connect.SearchServiceSearchProcedure, read, rpc.On(s.in, (*Bound).answer)),
		rpc.Call(searchv1connect.SearchServiceRankingsProcedure, read, rpc.On(s.in, (*Bound).rankings)),
		rpc.Call(searchv1connect.SearchServiceSimilarProcedure, read, rpc.On(s.in, (*Bound).alike)),
		rpc.Call(searchv1connect.SearchServiceStatusProcedure, read, rpc.On(s.in, (*Bound).status)),
		rpc.Call(searchv1connect.SearchServiceEmbedProcedure, read, s.Embed),
		rpc.Call(searchv1connect.SearchServiceReindexProcedure, edit, rpc.On(s.in, (*Bound).rebuilt)),
	}
}

// in opens the domain in a scope.
func (s *Service) in(ctx context.Context, sc scope.Scope) (*Bound, error) {
	return s.For(scope.With(ctx, sc))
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

// answer runs one hybrid search.
func (b *Bound) answer(ctx context.Context, m *searchv1.SearchRequest) (*searchv1.SearchResponse, error) {
	req := Request{Q: m.GetQuery(), Mode: m.GetMode(), Limit: min(int(m.GetLimit()), mostResults),
		Filters: filtersOf(m), Ranking: m.GetRanking(), Center: m.GetCenter(), Models: m.GetModels(),
		Trace: m.GetTrace(), BudgetTokens: int(m.GetBudgetTokens()), When: When{ValidAt: m.GetValidAt(),
			TxAt: m.GetTxAt(), ValidFrom: m.GetValidFrom(), ValidTo: m.GetValidTo()}}
	if req.Limit <= 0 {
		req.Limit = int(kset.Effective(ctx).GetSearch().GetLimit())
	}
	for _, k := range m.GetKinds() {
		req.Kinds = append(req.Kinds, kindOf(k))
	}
	var err error
	if req.Timeout, err = kset.SearchTimeout(ctx, m.GetTimeoutMs()); err != nil {
		return nil, err
	}
	return rpc.As[searchv1.SearchResponse](b.Search(ctx, req))
}

// filtersOf are the exact matches a request asks for, for each kind that has the field.
func filtersOf(m *searchv1.SearchRequest) map[string]map[string]any {
	out := map[string]map[string]any{"entities": {}, "facts": {}, "chunks": {}, "schema": {}}
	if v := m.GetClassId(); v != "" {
		out["entities"]["class_path"], out["facts"]["classes"] = v, v
	}
	if rv := basic.SortedKeys(TagSet(strings.Join(m.GetReview(), ","))); len(rv) > 0 {
		out["entities"]["review"], out["facts"]["review"], out["schema"]["review"] = rv, rv, rv
	}
	if v := m.GetPropertyId(); v != "" {
		out["facts"]["property_id"] = v
	}
	if v := m.GetEntityId(); v != "" {
		out["facts"]["ends"] = v
	}
	if v := m.GetDocId(); v != "" {
		out["facts"]["doc_ids"], out["chunks"]["doc_id"] = v, v
	}
	return out
}

// alike lists the entities that may be the same thing as one, by name and by vector.
func (b *Bound) alike(ctx context.Context, m *searchv1.SimilarRequest) (*searchv1.SearchResponse, error) {
	limit := int(m.GetLimit())
	if limit <= 0 {
		limit = 10
	}
	most, err := kset.SearchTimeout(ctx, m.GetTimeoutMs())
	if err != nil {
		return nil, err
	}
	ctx, stop := fault.Within(ctx, most, "The search")
	defer stop()
	out, err := b.Similar(ctx, m.GetEntityId(), limit, m.GetModels())
	err = fault.InTime(ctx, err)
	return rpc.As[searchv1.SearchResponse](map[string]any{"results": out, "recipe": "flat"}, err)
}

// Similar lists the entities that may be the same thing as one, at the time that the context views.
func (b *Bound) Similar(ctx context.Context, id string, limit int, models *commonv1.Models) ([]map[string]any,
	error) {
	e, err := b.K.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.ErrNotFound
	}
	q := strings.Join(append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...), " ")
	res, err := b.Search(ctx, Request{Q: q, Kinds: []string{"entities"}, Mode: "hybrid", Limit: limit + 1,
		Ranking: &settingsv1.Ranking{Recipe: new("flat")}, Models: models})
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range res["results"].([]map[string]any) {
		if basic.String(x["id"]) != store.Str(e, "id") && len(out) < limit {
			out = append(out, x)
		}
	}
	return out, nil
}

// status says where the index stands.
func (b *Bound) status(ctx context.Context, m *searchv1.StatusRequest) (*searchv1.StatusResponse, error) {
	return rpc.As[searchv1.StatusResponse](b.Status(ctx))
}

// rebuilt rebuilds the index from the rows.
func (b *Bound) rebuilt(ctx context.Context, m *searchv1.ReindexRequest) (*searchv1.ReindexResponse, error) {
	var kinds []string
	for _, k := range m.GetKinds() {
		kinds = append(kinds, kindOf(k))
	}
	built, err := b.Reindex(ctx, kinds)
	return rpc.As[searchv1.ReindexResponse](map[string]any{"documents": built}, err)
}

// Embed embeds texts with the hashing embedder, or with the model the spec names through the LLM domain.
func (s *Service) Embed(ctx context.Context, r *searchv1.EmbedRequest) (*searchv1.EmbedResponse, error) {
	spec := kset.Effective(ctx).GetSearch().GetEmbedder()
	if m := r.GetModel(); m.GetModel() != "" || m.GetProvider() != "" {
		spec = "llm"
	}
	var models *commonv1.Models
	if m := r.GetModel(); m != nil {
		models = &commonv1.Models{All: m}
	}
	e, err := MakeEmbedder(ctx, spec, s.o.Embed, models)
	if err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	vs, err := e.Embed(ctx, r.GetTexts())
	if err != nil {
		return nil, err
	}
	resp := &searchv1.EmbedResponse{Model: e.Name()}
	for _, v := range vs {
		resp.Vectors = append(resp.Vectors, &searchv1.EmbedResponse_Vector{Values: v})
	}
	return resp, nil
}

// The name that keeps the documents of one database apart from those of others in the same search engine.

// What the kv table of the search schema holds.
const (
	nameKey  = "index.name"  // the name, in the default scope
	stateKey = "index.state" // how far the index of a scope follows the graph
)

// kv is that table.
var kv = store.PlainKV.Spec()

// NameOf is the prefix of a database's search indexes. The first process to ask makes it, and it stays.
func NameOf(ctx context.Context, d db.DB) (string, error) {
	name := ""
	err := d.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		fresh := db.Row{"key": nameKey, "value": "argus-" + strings.ToLower(rand.Text()[:12])}
		if _, err := tx.InsertNew(ctx, kv, kv.Names(), []db.Row{fresh}); err != nil {
			return err
		}
		rows, err := tx.Select(ctx, kv, db.Query{Where: expr.Eq("key", nameKey)})
		if err != nil {
			return err
		}
		if len(rows) != 1 || store.Str(rows[0], "value") == "" {
			return errors.New("the search index of this database has no name")
		}
		name = store.Str(rows[0], "value")
		return nil
	})
	return name, err
}

// Passages and documents in a search. The document store ranks them (ports/documents), and here its answer takes the
// shape of the other kinds, so that every kind goes through the same fusion, reranking and presentation.

// ofDocuments tells whether the document store ranks a kind.
func ofDocuments(kind string) bool {
	return slices.Contains(port.DocumentKinds, kind)
}

// rankDocuments asks the document store for passages or documents of the time the search is about.
func (b *Bound) rankDocuments(ctx context.Context, p *plan, q query) (ranked, error) {
	out := ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{}, Docs: map[string]Doc{}}
	r := b.P.X.Docs
	if r.Store == nil {
		return out, nil
	}
	dq := documents.SearchQuery{Text: q.Text, Whole: q.Kind == "documents", Pool: q.Size, Vectors: q.Vectors}
	if q.Wants("bm25") {
		out.Order = append(out.Order, documents.Lexical)
	}
	if q.Vec != nil && q.Wants("vector") && port.HasVector(q.Kind) {
		out.Order = append(out.Order, documents.Vector)
	}
	if len(out.Order) == 0 {
		return out, nil
	}
	dq.Methods = out.Order
	if id, ok := q.Filters["doc_id"].(string); ok {
		dq.DocIDs = []string{id}
	}
	if w := p.req.When; w.ValidAt == "" {
		dq.Since = w.ValidFrom
	}
	got, err := searchAt(ctx, r, dq, documentsAt(p.req.When))
	if err != nil {
		return out, err
	}
	for _, m := range out.Order {
		out.Lists[m], out.Scores[m] = listOf(got, m)
	}
	for _, h := range got {
		out.Docs[idOf(h)] = rowOf(h)
	}
	return out, nil
}

// documentsAt is the point at which documents are looked at. For a period it is the last moment of it, and the start of
// the period goes with the query, so that what ended within the period is found too.
func documentsAt(w When) bitemporal.Point {
	at := bitemporal.Point{ValidAt: w.ValidAt, TxAt: w.TxAt}
	if last := justBefore(w.ValidTo); last != "" && (at.ValidAt == "" || last < at.ValidAt) {
		at.ValidAt = last
	}
	return at
}

// justBefore is the last moment before a normalised date or instant, empty for none.
func justBefore(at string) string {
	c, err := bitemporal.Canon(at)
	if err != nil {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, c)
	if err != nil {
		return ""
	}
	return bitemporal.Micros(t.Add(-time.Microsecond))
}

// searchAt searches the documents of a point. A store without a history knows only the documents it has now: those
// dated later than the valid time asked about are left out, and for an earlier transaction time it finds nothing.
func searchAt(ctx context.Context, r docs.Reader, q documents.SearchQuery, at bitemporal.Point) ([]documents.Hit,
	error) {
	got, err := r.Search(store.WithView(ctx, at), q)
	if !errors.Is(err, documents.ErrUnsupported) {
		return got, err
	}
	if at.IsNow() || at.TxAt != "" {
		return nil, nil
	}
	got, err = r.Search(store.Live(ctx), q)
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, nil
	}
	return slices.DeleteFunc(got, func(h documents.Hit) bool {
		day, err := bitemporal.NormTime(h.Document.Date)
		return err == nil && day > at.ValidAt
	}), err
}

// idOf is the id of what a hit found.
func idOf(h documents.Hit) string {
	if h.Passage != nil {
		return h.Passage.ID
	}
	return h.Document.ID
}

// rowOf is a hit as the projected document the other kinds come as.
func rowOf(h documents.Hit) Doc {
	d := docs.DocumentRow(h.Document)
	if h.Passage != nil {
		d = docs.PassageRow(h.Document, *h.Passage)
	}
	d["vector"] = h.Vector
	return d
}

// listOf is what one method found, in its order, and the scores it gave.
func listOf(hits []documents.Hit, method string) ([]string, map[string]float64) {
	ids, scores, ranks := []string{}, map[string]float64{}, map[string]int{}
	for _, h := range hits {
		if at, ok := h.Methods[method]; ok {
			id := idOf(h)
			ids, scores[id], ranks[id] = append(ids, id), at.Score, at.Rank
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Compare(ranks[a], ranks[b]) })
	return ids, scores
}

// titles are the named documents under their names, without their bodies. A store that keeps no history
// answers for the past with what it holds now.
func titles(ctx context.Context, r docs.Reader, ids []string) (map[string]documents.Document, error) {
	out := map[string]documents.Document{}
	if r.Store == nil {
		return out, nil
	}
	got, err := r.List(ctx, documents.Query{IDs: ids})
	if errors.Is(err, documents.ErrUnsupported) {
		got, err = r.List(store.Live(ctx), documents.Query{IDs: ids})
	}
	if err != nil {
		return nil, err
	}
	for _, d := range got {
		d.Title = d.Name()
		out[d.ID] = d
	}
	return out, nil
}

// Dates are the dates of the named documents, without those that have none.
func (x *Explorer) Dates(ctx context.Context, ids []string) (map[string]string, error) {
	got, err := titles(ctx, x.Docs, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for id, d := range got {
		if d.Date != "" {
			out[id] = d.Date
		}
	}
	return out, nil
}

// Place is a spot in a document.
type Place struct {
	DocID string
	Start int
}

// PassagesAt are the passages that hold some places, each once and in the shape of a result, in the order of the
// places. Documents that the caller may not read, or that did not hold at the time of the context, are left out, and a
// store without a history has none for the past.
func (x *Explorer) PassagesAt(ctx context.Context, places []Place) ([]map[string]any, error) {
	if x.Docs.Store == nil || len(places) == 0 {
		return nil, nil
	}
	var ids []string
	for _, p := range places {
		ids = append(ids, p.DocID)
	}
	open, err := x.Docs.List(ctx, documents.Query{IDs: ids})
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	all, err := x.Docs.Passages(ctx, ids, false)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	seen := map[string]bool{}
	for _, at := range places {
		d := slices.IndexFunc(open, func(d documents.Document) bool { return d.ID == at.DocID })
		p := slices.IndexFunc(all, func(p documents.Passage) bool {
			return p.DocID == at.DocID && p.Start <= at.Start && at.Start < p.End
		})
		if d < 0 || p < 0 || seen[all[p].ID] {
			continue
		}
		seen[all[p].ID] = true
		out = append(out, present("chunks", docs.PassageRow(open[d], all[p])))
	}
	return out, nil
}

// Indexes in memory of what was believed at an earlier transaction time. Making one reads and embeds everything the
// scope held then, so a few are kept: a person who looks at one moment waits for the first search only. A purge erases
// words from the past, in any process, and then the indexes of its scope are dropped.

const (
	// pastKept is how many past indexes are kept at a time.
	pastKept = 4
	// recentFor is how long the index of a recent moment is kept. A write that is under way can still end before that
	// moment. What was believed longer ago does not change, and its index stays until others need the room.
	recentFor = time.Minute
)

// pastIndex is one index that is kept, under the time it is about and what it was made with. purged is when words were
// last erased before it was made, until is when it goes, the zero time for never.
type pastIndex struct {
	key    string
	scope  scope.Scope
	purged string
	ix     *docs.LocalIndex
	ents   []store.Row // the active entities in the order of their ids, which a search of that time anchors on
	until  time.Time
}

// pastIndex is an in-process index of the documents as they were at a point of transaction time.
func (b *Bound) pastIndex(ctx context.Context, w When) (*pastIndex, error) {
	sc := b.K.Store().Scope()
	purged, err := b.K.Store().Redacted(ctx)
	if err != nil {
		return nil, err
	}
	p := pastIndex{key: strings.Join([]string{sc.Key(), w.ValidAt, w.TxAt, embedderName(b.P)}, "|"), scope: sc,
		purged: purged}
	if kept := b.s.pastOf(p.key, sc, purged); kept != nil {
		return kept, nil
	}
	if !store.LongAgo(w.TxAt) {
		p.until = time.Now().Add(recentFor)
	}
	vctx := store.WithView(ctx, bitemporal.Point{ValidAt: w.ValidAt, TxAt: w.TxAt})
	ix := docs.NewLocalIndex()
	for _, kind := range Kinds {
		docs, err := b.P.Build(vctx, kind, nil)
		if err != nil {
			return nil, err
		}
		if err := ix.Put(ctx, sc, kind, docs); err != nil {
			return nil, err
		}
		if kind == "entities" {
			p.ents = activeRows(docs)
		}
	}
	p.ix = ix
	b.s.keepPast(p)
	return &p, nil
}

// activeRows are the entity documents that a query can name.
func activeRows(docs []Doc) []store.Row {
	var out []store.Row
	for _, d := range docs {
		if d.Str("status") == "active" {
			out = append(out, store.Row(d))
		}
	}
	return out
}

// pastOf returns the past index of a key, nil when there is none. It drops those whose time is over, and those of the
// scope that were made before its last purge.
func (s *Service) pastOf(key string, sc scope.Scope, purged string) *pastIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = slices.DeleteFunc(s.past, func(p pastIndex) bool {
		return p.scope == sc && p.purged != purged || !p.until.IsZero() && time.Now().After(p.until)
	})
	for _, p := range s.past {
		if p.key == key {
			return &p
		}
	}
	return nil
}

// keepPast keeps a past index in place of another of its key, and of the oldest when there are too many.
func (s *Service) keepPast(p pastIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = append(slices.DeleteFunc(s.past, func(q pastIndex) bool { return q.key == p.key }), p)
	s.past = s.past[max(0, len(s.past)-pastKept):]
}

// Presenting results: each kind in the shape agents and the search box read (search.core.present), and the
// explanation every result carries.

// present is one search result.
func present(kind string, d Doc) map[string]any {
	t := map[string]any{"valid_from": d["valid_from"], "valid_to": d["valid_to"], "tx_from": d["tx_from"],
		"tx_to": d["tx_to"]}
	var out map[string]any
	switch kind {
	case "facts":
		out = presentFact(d)
	case "entities":
		text := d["summary"]
		if s, _ := text.(string); s == "" {
			text = d["name"]
		}
		out = map[string]any{"kind": "entity", "id": d["id"], "label": d["name"], "text": text, "aliases": d["aliases"],
			"class_id": d["class_id"], "review": d["review"], "facts": d["facts"], "documents": d["documents"]}
	case "chunks":
		out = map[string]any{"kind": "passage", "id": d["id"], "label": d["title"], "text": d["text"],
			"doc_id": d["doc_id"], "start": d["start"], "end": d["end"], "source_type": d["source_type"]}
		if h := d.Str("table_header"); h != "" {
			out["table_header"] = h
		}
	case "schema":
		text := d.Str("definition")
		if text == "" {
			text = d.Str("hint")
		}
		out = map[string]any{"kind": d["kind"], "id": d["id"], "label": d["label"], "text": text,
			"aliases": d["aliases"], "review": d["review"]}
	default:
		body := []rune(d.Str("body"))
		out = map[string]any{"kind": "document", "id": d["id"], "label": d["title"],
			"text": string(body[:min(400, len(body))]), "source_type": d["source_type"]}
	}
	for k, v := range t {
		out[k] = v
	}
	return out
}

// presentFact is a fact result with up to three source quotes.
func presentFact(d Doc) map[string]any {
	view, _ := d["view"].(map[string]any)
	ev := []map[string]any{}
	said := store.List(view, "evidence")
	for _, x := range said[:min(3, len(said))] {
		if e, ok := x.(map[string]any); ok {
			ev = append(ev, map[string]any{"quote": e["quote"], "doc_id": e["doc_id"], "doc_title": e["doc_title"]})
		}
	}
	obj := d["object_name"]
	if s, _ := obj.(string); s == "" {
		obj = d["value_norm"]
	}
	return map[string]any{"kind": "fact", "id": d["id"], "label": d["text"], "text": d["text"],
		"subject": d["subject_name"], "subject_id": d["subject_id"], "property": d["property_label"],
		"property_id": d["property_id"], "object": obj, "object_id": d["object_id"], "confidence": d["confidence"],
		"review": d["review"], "stance": d["stance"], "state": d["state"], "proof_count": d["proof_count"],
		"evidence": ev}
}

// explain records each method's score and rank, the fused score and the path from the anchor, and applies the
// recipe's review-aware and time-aware boosts.
func (b *Bound) explain(fused []Fused, got ranked, kind string, p *plan) {
	for i := range fused {
		f := &fused[i]
		e := &Explain{Methods: map[string]MethodScore{}, Fused: f.Score, Recipe: p.r.Name}
		for m, rank := range f.Ranks {
			e.Methods[m] = MethodScore{Score: round6(got.Scores[m][f.ID]), Rank: rank}
		}
		d := got.Docs[f.ID]
		if h, ok := hopsOf(kind, d, p.reach); ok {
			e.Hops = h
			e.Path, e.Anchor = pathTo(kind, d, p.reach)
		}
		mult := 1.0
		if p.r.ReviewAware {
			mult *= reviewBoost(e, d)
		}
		if p.r.TimeAware && (p.req.When.ValidFrom != "" || p.req.When.ValidTo != "") && kind == "facts" {
			mult *= 1.1
			boost(e, "period", 1.1)
		}
		f.Score = round6(f.Score * mult)
		f.Explain = e
	}
	sortFused(fused)
}

// reviewBoost ranks accepted facts above reviewed ones above unreviewed ones, and a person's above an agent's.
func reviewBoost(e *Explain, d Doc) float64 {
	m := 1.0
	switch d.Str("review") {
	case "ACCEPTED":
		m = 1.1
	case "REVIEWED":
		m = 1.05
	}
	if d.Str("origin") == "human" {
		m *= 1.05
	}
	if m != 1 {
		boost(e, "review", m)
	}
	return m
}

// pathTo is the chain of facts from an anchor to a document's nearest reached end.
func pathTo(kind string, d Doc, reach *Reach) ([]string, string) {
	if kind == "entities" {
		id := d.Str("id")
		return reach.Path[id], reach.From[id]
	}
	best, bestH := "", -1
	for _, end := range d.Strings("ends") {
		if h, ok := reach.Nodes[end]; ok && (bestH < 0 || h < bestH) {
			best, bestH = end, h
		}
	}
	path := append(append([]string{}, reach.Path[best]...), d.Str("id"))
	return path, reach.From[best]
}

// Projection: the denormalised documents search ranks, built from the rows. One builder per kind takes ids (nil for
// all) and returns the documents of the rows that exist. An id that comes back without a document is removed from the
// index. The same builders serve the full build and the refresh that follows the version log, so a document has one
// definition. Rows are read through the stores, so a projection made under a view is of that point. Affected is the
// dependency map: which documents one changed row touches.

// Kinds are the read models of the knowledge layer, in build order. Those of documents belong to the document store.
var Kinds = port.KnowledgeKinds

// Projector builds documents.
type Projector struct {
	X        *Explorer
	Embedder Embedder
}

// Build returns the documents of one kind for the ids (every row when nil).
func (p *Projector) Build(ctx context.Context, kind string, ids []string) ([]Doc, error) {
	var docs []Doc
	var err error
	switch kind {
	case "facts":
		docs, err = p.facts(ctx, ids)
	case "entities":
		docs, err = p.entities(ctx, ids)
	case "schema":
		docs, err = p.schema(ctx, ids)
	}
	if err != nil {
		return nil, err
	}
	return docs, p.vectors(ctx, kind, docs)
}

// idFilter selects rows by id, or every row when ids is nil.
func idFilter(col string, ids []string) expr.Expr {
	if ids == nil {
		return nil
	}
	if len(ids) == 0 {
		return expr.Eq(col, "\x00")
	}
	return expr.In(col, ids...)
}

// facts projects fact rows.
func (p *Projector) facts(ctx context.Context, ids []string) ([]Doc, error) {
	rows, err := p.X.K.Rows(ctx, knowledge.Assertions, store.Query{Where: idFilter("id", ids),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	c, err := p.X.Load(ctx)
	if err != nil {
		return nil, err
	}
	fids := make([]string, len(rows))
	for i, a := range rows {
		fids[i] = store.Str(a, "id")
	}
	ev, err := p.X.Evidence(ctx, fids)
	if err != nil {
		return nil, err
	}
	out := make([]Doc, 0, len(rows))
	for _, a := range rows {
		out = append(out, factDoc(c, a, ev[store.Str(a, "id")]))
	}
	return out, nil
}

// classPath is a class and its ancestors, or just the class when the ontology does not know it.
func classPath(o *Schema, cid string) []string {
	if _, ok := o.Class(cid); ok {
		return append([]string{cid}, o.Ancestors(cid)...)
	}
	return []string{cid}
}

// factDoc projects one fact row.
func factDoc(g *Lookups, a store.Row, evidence []knowledge.EvidenceView) Doc {
	f := g.Fact(a)
	path := func(e *knowledge.EntityView) []string {
		if e == nil {
			return []string{}
		}
		return classPath(g.Schema, e.ClassID)
	}
	sp, op := path(f.Subject), path(f.Object)
	d := Doc{"id": f.ID, "property_id": f.Property.ID, "property_label": f.Property.Label,
		"value_norm": a["value_norm"],
		"stance":     f.AssertionStatus, "confidence": a["confidence"], "state": f.State, "live": f.Live() && !f.Aside,
		"review": f.Review, "flagged": f.Flagged, "flagged_open": f.Flagged && f.Review == "UNREVIEWED",
		"origin": a["origin"], "locked": f.Locked, "run_id": a["run_id"],
		"created_at": basic.NilIfBlank(port.ISO(a["created_at"])), "view": store.Normalize(f.Cite(evidence)),
		"text":               docs.Join([]string{f.SubjectName(), f.Property.Label, docs.Text(f.Says())}, " "),
		"subject_class_path": sp, "object_class_path": op, "classes": sortedSet(slices.Concat(sp, op)),
		"proof_count": len(evidence), "has_source": len(evidence) > 0}
	factEnds(d, a, f)
	quotes, docIDs := []string{}, map[string]bool{}
	if f.Sentence != "" {
		quotes = append(quotes, f.Sentence)
	}
	for _, e := range evidence {
		if e.Quote != "" && len(quotes) < maxQuotes {
			quotes = append(quotes, e.Quote)
		}
		docIDs[e.DocID] = true
	}
	d["quotes"], d["doc_ids"] = quotes, basic.SortedKeys(docIDs)
	maps.Copy(d, docs.Times(Doc(a)))
	return d
}

// maxQuotes is how many quotes of a fact are searched.
const maxQuotes = 20

// factEnds fills in the ends of a fact document, the entities after merges, and the link between two of them.
func factEnds(d Doc, a store.Row, f knowledge.FactView) {
	d["subject_id"], d["object_id"], d["subject_name"], d["object_name"] = a["subject_id"], a["object_id"], nil, nil
	d["subject_class"], d["object_class"], d["link"], d["edge_key"] = nil, nil, false, nil
	var ends []string
	if s := f.Subject; s != nil {
		d["subject_id"], d["subject_name"], d["subject_class"] = s.ID, s.Name, s.ClassID
		ends = append(ends, s.ID)
	}
	if o := f.Object; o != nil {
		d["object_id"], d["object_name"], d["object_class"] = o.ID, o.Name, o.ClassID
		ends = append(ends, o.ID)
	}
	if len(ends) == 0 {
		ends = []string{store.Str(a, "subject_id")}
	}
	d["ends"] = ends
	if f.Subject != nil && f.Object != nil && f.Subject.ID != f.Object.ID {
		d["link"], d["edge_key"] = true, f.Subject.ID+"|"+f.Property.ID+"|"+f.Object.ID
	}
}

// entities projects entity rows.
func (p *Projector) entities(ctx context.Context, ids []string) ([]Doc, error) {
	rows, err := p.X.K.Rows(ctx, knowledge.Entities, store.Query{Where: idFilter("id", ids),
		Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	c, err := p.X.Load(ctx)
	if err != nil {
		return nil, err
	}
	st, err := p.entityStats(ctx, c, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Doc, 0, len(rows))
	for _, e := range rows {
		out = append(out, entityDoc(c, e, st))
	}
	return out, nil
}

// entityStats are the per-entity counts an entity document carries.
type entityStats struct {
	facts     map[string]int
	nbrs      map[string]map[string]bool
	docs      map[string]map[string]bool
	summaries map[string]store.Row
}

// count adds a fact to the counts of its subject and of its object, which is empty when the fact holds a value.
func (st *entityStats) count(subject, object string) {
	st.facts[subject]++
	if object == "" {
		return
	}
	st.facts[object]++
	if subject != object {
		st.link(subject, object)
		st.link(object, subject)
	}
}

// link makes one entity a neighbour of another.
func (st *entityStats) link(id, neighbour string) {
	if st.nbrs[id] == nil {
		st.nbrs[id] = map[string]bool{}
	}
	st.nbrs[id][neighbour] = true
}

// entityStats counts live facts, distinct linked neighbours and documents of the entities with the ids (every one when
// nil), and reads their current summaries.
func (p *Projector) entityStats(ctx context.Context, g *Lookups, ids []string) (*entityStats, error) {
	st := &entityStats{facts: map[string]int{}, nbrs: map[string]map[string]bool{}, docs: map[string]map[string]bool{},
		summaries: map[string]store.Row{}}
	live := expr.In("status", "committed", "pending")
	if ids != nil {
		live = expr.And(live, expr.Or(idFilter("subject_id", ids), idFilter("object_id", ids)))
	}
	facts, err := p.X.K.Rows(ctx, knowledge.Assertions, store.Query{Where: live})
	if err != nil {
		return nil, err
	}
	for _, a := range facts {
		if !g.Aside(a) {
			st.count(store.Str(a, "subject_id"), store.Str(a, "object_id"))
		}
	}
	ms, err := p.X.K.Rows(ctx, knowledge.Mentions, store.Query{Where: idFilter("entity_id", ids)})
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		e := store.Str(m, "entity_id")
		if st.docs[e] == nil {
			st.docs[e] = map[string]bool{}
		}
		st.docs[e][store.Str(m, "doc_id")] = true
	}
	sums, err := p.X.K.Rows(ctx, knowledge.EntitySummaries, store.Query{Where: idFilter("entity_id", ids)})
	if err != nil {
		return nil, err
	}
	for _, s := range sums {
		if s["current"] == nil || store.Bool(s, "current") {
			st.summaries[store.Str(s, "entity_id")] = s
		}
	}
	return st, nil
}

// entityDoc projects one entity row.
func entityDoc(g *Lookups, e store.Row, st *entityStats) Doc {
	id, cid := store.Str(e, "id"), store.Str(e, "class_id")
	aliases := store.Strings(e, "aliases")
	if aliases == nil {
		aliases = []string{}
	}
	d := Doc{"id": id, "name": e["name"], "aliases": aliases, "norm": e["norm"], "class_id": e["class_id"],
		"class_path": classPath(g.Schema, cid), "class_label": basic.NilIfBlank(g.ClassLabel(cid)),
		"status":      e["status"],
		"merged_into": e["merged_into"],
		"review":      g.ReviewTag(e), "locked": store.Bool(e, "locked"), "origin": e["origin"], "facts": st.facts[id],
		"documents": len(st.docs[id]), "degree": len(st.nbrs[id]), "summary": nil, "proof_count": nil,
		"created_at": basic.NilIfBlank(port.ISO(e["created_at"]))}
	if sm, ok := st.summaries[id]; ok {
		d["summary"], d["proof_count"] = sm["text"], sm["proof_count"]
	}
	maps.Copy(d, docs.Times(Doc(e)))
	return d
}

// schema projects the ontology's classes and properties.
func (p *Projector) schema(ctx context.Context, ids []string) ([]Doc, error) {
	o, err := p.X.Registry.Schema(ctx)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	if p.X.Review != nil {
		if tags, err = p.X.Review.Tags(ctx); err != nil {
			return nil, err
		}
	}
	want := basic.SetOf(ids)
	var out []Doc
	for _, c := range o.Classes() {
		if ids == nil || want[c.ID] {
			d := schemaDoc("class", c.ID, c.Label, c.Definition, c.Aliases, c.Status, c.Origin, c.Locked, tags)
			d["parent"], d["class_path"], d["hint"] = basic.NilIfBlank(c.Parent), classPath(o, c.ID), c.Definition
			out = append(out, d)
		}
	}
	for _, pr := range o.Properties() {
		if ids == nil || want[pr.ID] {
			d := schemaDoc("property", pr.ID, pr.Label, pr.Definition, pr.Aliases, pr.Status, pr.Origin, pr.Locked,
				tags)
			dom, rng := "", pr.Range
			if c, ok := o.Class(pr.Domain); ok {
				dom = c.Label
			}
			if c, ok := o.Class(pr.Range); ok {
				rng = c.Label
			}
			d["domain"], d["range"], d["prop_kind"], d["cardinality"] = pr.Domain, pr.Range, pr.Kind, pr.Cardinality
			d["hint"] = dom + " to " + rng
			out = append(out, d)
		}
	}
	return out, nil
}

// schemaDoc is the part of a schema document classes and properties share.
func schemaDoc(kind, id, label, def string, aliases []string, status, origin string, locked bool,
	tags map[string]string) Doc {
	review := tags[id]
	if review == "" {
		review = "UNREVIEWED"
		if origin == "human" || origin == "seed" {
			review = "REVIEWED"
		}
	}
	if aliases == nil {
		aliases = []string{}
	}
	d := Doc{"id": id, "kind": kind, "label": label, "aliases": aliases, "definition": def,
		"active": status == "accepted", "locked": locked, "origin": origin, "review": review}
	maps.Copy(d, docs.Times(Doc{}))
	return d
}

// vectors embeds the documents of a kind that has vectors.
func (p *Projector) vectors(ctx context.Context, kind string, docs []Doc) error {
	if p.Embedder == nil || len(docs) == 0 || !port.HasVector(kind) {
		return nil
	}
	texts := make([]string, len(docs))
	for i, d := range docs {
		texts[i] = vectorText(kind, d)
	}
	vs, err := p.Embedder.Embed(ctx, texts)
	if err != nil {
		return err
	}
	for i, d := range docs {
		if i < len(vs) {
			d["vector"] = vs[i]
		}
	}
	return nil
}

// vectorText is the text a document's vector is made from.
func vectorText(kind string, d Doc) string {
	switch kind {
	case "facts":
		q := d.Strings("quotes")
		return strings.Join(append([]string{d.Str("text")}, q[:min(2, len(q))]...), " ")
	case "entities":
		return strings.Join(append([]string{d.Str("name")}, d.Strings("aliases")...), " ")
	}
	return docs.Join(append(append([]string{d.Str("label")}, d.Strings("aliases")...), d.Str("definition")), " ")
}

// Affected names the documents to rebuild after a row of a table changed, before is the old row when known.
func (p *Projector) Affected(ctx context.Context, table string, row, before map[string]any) (map[string]map[string]bool,
	error) {
	out := map[string]map[string]bool{}
	add := func(kind string, ids ...any) {
		for _, i := range ids {
			if s, ok := i.(string); ok && s != "" {
				if out[kind] == nil {
					out[kind] = map[string]bool{}
				}
				out[kind][s] = true
			}
		}
	}
	for _, r := range []map[string]any{row, before} {
		if r != nil {
			affectedOne(table, r, add)
		}
	}
	return out, p.ripple(ctx, table, row, add)
}

// affectedOne is the direct part of the dependency map for one row.
func affectedOne(table string, r map[string]any, add func(string, ...any)) {
	switch table {
	case "assertions":
		add("facts", r["id"])
		add("entities", r["subject_id"], r["object_id"])
	case "entities":
		add("entities", r["id"], r["merged_into"])
	case "evidence":
		if tk, ok := r["target_kind"].(string); !ok || tk == "assertion" {
			add("facts", r["target_id"])
		}
	case "mentions":
		add("entities", r["entity_id"])
	case "review_tags":
		kind := map[string]string{"assertion": "facts", "fact": "facts",
			"entity": "entities"}[basic.String(r["target_kind"])]
		if kind == "" {
			kind = "schema"
		}
		add(kind, r["target_id"])
	case "review_items":
		add("facts", r["target_id"])
	case "entity_summaries":
		add("entities", r["entity_id"])
	case "fact_links":
		add("facts", r["a_id"], r["b_id"])
	case "class", "property":
		add("schema", r["id"])
	}
}

// ripple adds what a change reaches beyond its own row: an entity's facts carry its name and class.
func (p *Projector) ripple(ctx context.Context, table string, row map[string]any, add func(string, ...any)) error {
	id := basic.String(row["id"])
	if table == "entities" && id != "" {
		rows, err := p.X.K.RawRows(ctx, knowledge.Assertions, store.Query{Where: expr.Or(expr.Eq("subject_id", id),
			expr.Eq("object_id", id)), Cols: []string{"id"}, Limit: 50000})
		if err != nil {
			return err
		}
		for _, r := range rows {
			add("facts", r["id"])
		}
	}
	return nil
}

// sortedSet is the sorted distinct members of a list.
func sortedSet(xs []string) []string {
	return basic.SortedKeys(basic.SetOf(xs))
}

// Search recipes: typed values by name in code, never read from YAML. A recipe says which methods rank
// (bm25, vector, graph distance from the anchors), which scopes are searched and which of them are confined to
// the subgraph expanded from the anchors, which reranker orders what was found, and the limits. A namespace setting
// (search.recipe, ask.recipe) picks the name. What a layer above the defaults sets beside it, the request's own
// Ranking last, overrides the recipe's values.

// recipe is one way of searching.
type recipe struct {
	Name         string
	Methods      []string
	Scopes       []string
	KeepNear     string // what has to be in the neighbourhood of an anchor: none, entities or all (facts too)
	Anchors      int    // how many of the entities that a query names the walk starts from, 0 for no walk
	Reranker     string // an algorithm of the reranker stage, the standard one when empty
	MaxHops      int
	FanOut       int
	Limit        int
	Pool         int // how many candidates each method brings
	FactTimes    int // facts are short and many, so each method brings this many times as many of them
	VectorWeight float64
	GraphWeight  float64 // what being close to an anchor counts beside words and vectors
	TimeAware    bool
	ReviewAware  bool
}

// defaultScopes are the kinds a search covers when none is asked for.
var defaultScopes = []string{"entities", "facts", "chunks", "schema"}

// recipes are the ways of searching by name. The one for Ask keeps only entities near: many facts are about a thing
// that nothing links to its owner, such as the date of "Ann's hike". A question that names Ann has to find them too.
var recipes = map[string]recipe{
	"flat": {Name: "flat", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, Reranker: "none", Limit: 10,
		KeepNear: "none", FanOut: 50, Pool: 50, VectorWeight: 0.5},
	"default": {Name: "default", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, KeepNear: "all",
		Anchors: 5, MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5, TimeAware: true,
		ReviewAware: true},
	"ask": {Name: "ask", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, KeepNear: "entities",
		Anchors: 5, MaxHops: 3, FanOut: 50, Limit: 10, Pool: 50, FactTimes: 3, VectorWeight: 0.5,
		GraphWeight: 0.25, TimeAware: true, ReviewAware: true},
	"diverse": {Name: "diverse", Methods: []string{"bm25", "vector"}, Scopes: defaultScopes, KeepNear: "all",
		Anchors: 5, Reranker: "diverse", MaxHops: 2, FanOut: 50, Limit: 10, Pool: 50, VectorWeight: 0.5,
		ReviewAware: true},
}

// pool is how many candidates each method brings for a kind.
func (r recipe) pool(kind string) int {
	if kind == "facts" {
		return r.Pool * max(r.FactTimes, 1)
	}
	return r.Pool
}

// size is how many candidates each method brings in this search: enough to fill its limit, unless the request itself
// says a number. So a caller can ask for everything that a search looked at without making it look at more.
func (p *plan) size(kind string) int {
	if k := p.req.Ranking; k != nil && k.Candidates != nil {
		return p.r.pool(kind)
	}
	return max(p.r.pool(kind), p.req.Limit)
}

// confines tells whether what the walk did not reach is left out of a kind.
func (r recipe) confines(kind string) bool {
	return kind == "entities" && r.KeepNear != "none" || kind == "facts" && r.KeepNear == "all"
}

// ranking is the recipe as the API shows it, with the value it has for everything.
func (r recipe) ranking() *settingsv1.Ranking {
	return &settingsv1.Ranking{Recipe: &r.Name, Reranker: &r.Reranker,
		MaxHops: new(int32(r.MaxHops)), FanOut: new(int32(r.FanOut)), Anchors: new(int32(r.Anchors)),
		GraphWeight: &r.GraphWeight, VectorWeight: &r.VectorWeight, KeepNear: &r.KeepNear,
		Candidates: new(int32(r.Pool))}
}

// lookup returns a recipe by name.
func lookup(name string) (recipe, error) {
	r, ok := recipes[name]
	if !ok {
		return recipe{}, fmt.Errorf("unknown search recipe %q (known: %v)", name, slices.Sorted(maps.Keys(recipes)))
	}
	return r, nil
}

// given is a name, nil when it is empty.
func given(name *string) *string {
	if name == nil || *name == "" {
		return nil
	}
	return name
}

// settingsOf puts a ranking in the place of the settings it overrides.
func settingsOf(k *settingsv1.Ranking, forAsk bool) *settingsv1.Settings {
	if k == nil {
		return nil
	}
	out := &settingsv1.Settings{Search: &settingsv1.Search{Recipe: given(k.Recipe), Reranker: given(k.Reranker),
		MaxHops: k.MaxHops, FanOut: k.FanOut, Anchors: k.Anchors, GraphWeight: k.GraphWeight,
		VectorWeight: k.VectorWeight,
		KeepNear:     given(k.KeepNear), Candidates: k.Candidates}}
	if forAsk {
		out.Search.Recipe, out.Ask = nil, &settingsv1.Ask{Recipe: given(k.Recipe)}
	}
	return out
}

// forCall returns the recipe a call runs: the one its ranking names, else the namespace's setting (search.recipe, or
// ask.recipe for ask), with what is set above the built-in defaults applied on top.
func forCall(ctx context.Context, k *settingsv1.Ranking, forAsk bool) (recipe, error) {
	if err := CheckRanking(k); err != nil {
		return recipe{}, err
	}
	eff, sources, _ := kset.Current().Resolve(ctx, settingsOf(k, forAsk))
	s, name := eff.GetSearch(), eff.GetSearch().GetRecipe()
	if forAsk {
		name = eff.GetAsk().GetRecipe()
	}
	r, err := lookup(name)
	if err != nil {
		return r, fault.Invalid("%s", err.Error())
	}
	for path, take := range map[string]func(){
		"reranker":      func() { r.Reranker = s.GetReranker() },
		"max_hops":      func() { r.MaxHops = int(s.GetMaxHops()) },
		"fan_out":       func() { r.FanOut = int(s.GetFanOut()) },
		"limit":         func() { r.Limit = int(s.GetLimit()) },
		"anchors":       func() { r.Anchors = int(s.GetAnchors()) },
		"graph_weight":  func() { r.GraphWeight = s.GetGraphWeight() },
		"vector_weight": func() { r.VectorWeight = s.GetVectorWeight() },
		"keep_near":     func() { r.KeepNear = s.GetKeepNear() },
		"candidates":    func() { r.Pool = int(s.GetCandidates()) },
	} {
		if from, ok := sources["search."+path]; ok && from != kset.LayerDefault {
			take()
		}
	}
	return r, nil
}

// RankingOf is what a search with a ranking runs in the context's scope, each value filled in.
func (b *Bound) RankingOf(ctx context.Context, k *settingsv1.Ranking, forAsk bool) (*settingsv1.Ranking, error) {
	r, err := forCall(ctx, k, forAsk)
	if err != nil {
		return nil, err
	}
	order, err := b.s.reranker(ctx, r, k.GetReranker())
	if err != nil {
		return nil, err
	}
	r.Reranker = order.Info().Name
	return r.ranking(), nil
}

// rankings says what a ranking can choose from, and what stands when it chooses nothing.
func (b *Bound) rankings(ctx context.Context, _ *searchv1.RankingsRequest) (*searchv1.RankingsResponse, error) {
	eff := kset.Effective(ctx)
	out := &searchv1.RankingsResponse{Search: eff.GetSearch().GetRecipe(), Ask: eff.GetAsk().GetRecipe(),
		SearchTimeoutMs: eff.GetSearch().GetTimeoutMs(), AskTimeoutMs: eff.GetAsk().GetTimeoutMs()}
	for _, name := range slices.Sorted(maps.Keys(recipes)) {
		r, err := b.RankingOf(ctx, &settingsv1.Ranking{Recipe: &name}, false)
		if err != nil {
			return nil, err
		}
		plain := recipes[name]
		plain.Reranker = Rerankers.Known(plain.Reranker)
		out.Recipes, out.Plain = append(out.Recipes, r), append(out.Plain, plain.ranking())
	}
	for _, x := range Rerankers.Algorithms() {
		out.Rerankers = append(out.Rerankers, x.Name)
	}
	return out, nil
}

// CheckRanking refuses a ranking with a name that does not exist or a number that is out of its range. What is not set
// is fine.
func CheckRanking(k *settingsv1.Ranking) error {
	if k.GetRecipe() != "" {
		if _, err := lookup(k.GetRecipe()); err != nil {
			return fault.Invalid("%s", err.Error())
		}
	}
	if err := kset.Validate(settingsOf(k, false)); err != nil {
		return fault.As(fault.ErrInvalid, err)
	}
	return nil
}

// The last step of a search: the candidates of every kind go to the reranker as one list. The reranker decides the
// order and nothing else, and a search never fails because of it.

// candidate is something the methods found, with its projected document.
type candidate struct {
	Fused
	kind   string
	doc    Doc
	joined int // its place before the reranker, from 1
}

// reranker builds the reranker of a search: the one the call asks for, else the one the algorithm settings name, else
// search.reranker, else the recipe's. Parameters set without a name go to whichever runs, as far as it knows
// them. Without a model for the step, the one that asks a model gives way to the standard one.
func (s *Service) reranker(ctx context.Context, r recipe, asked string) (rerank.Reranker, error) {
	in := RerankInput{Service: s.o.Reranker}
	if s.o.Gen != nil && kset.LLMOn(ctx, RerankStep) {
		in.Gen = s.o.Gen
	}
	spec := kset.Algorithm(ctx, Rerankers.Name())
	if asked != "" && asked != spec.Name {
		spec = algo.Spec{Name: asked}
	}
	if spec.Name == "" {
		return Rerankers.Build(in, algo.Spec{Name: r.Reranker}, spec.Params)
	}
	return Rerankers.Build(in, spec, nil)
}

// reorder puts the candidates of all kinds in one order and says which reranker did. The scores stay the ones of the
// fusion, handed out again from the top, so that they fall along the list and stay on one scale whatever ranked it.
// When the reranker fails, the candidates keep the order of the fusion.
func reorder(ctx context.Context, p *plan, in []candidate) ([]candidate, string) {
	slices.SortStableFunc(in, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), strings.Compare(a.ID, b.ID))
	})
	name := p.order.Info().Name
	cs := make([]rerank.Candidate, len(in))
	for i, c := range in {
		hops, ok := hopsOf(c.kind, c.doc, p.reach)
		if !ok {
			hops = -1
		}
		cs[i] = rerank.Candidate{ID: c.kind + ":" + c.ID, Kind: c.kind, Title: docs.Head(c.doc), Text: textOf(c.doc),
			Score: c.Score, Hops: hops, Vector: c.doc.Vector()}
	}
	start := time.Now()
	scores, err := p.order.Rerank(ctx, rerank.Request{Query: p.req.Q, Candidates: cs, Models: p.req.Models,
		RunID: p.req.RunID, BudgetUSD: p.req.BudgetUSD})
	reranked(ctx, name, start, err)
	if err != nil {
		slog.WarnContext(ctx, "the reranker failed, the search keeps its order", "reranker", name, "error", err)
		scores, name = nil, None{}.Info().Name
	}
	relevance := make(map[string]float64, len(scores))
	for _, s := range scores {
		relevance[s.ID] = round6(s.Relevance)
	}
	out := make([]candidate, len(in))
	for to, from := range rerank.Order(cs, scores) {
		out[to] = in[from]
		out[to].Score, out[to].joined = in[to].Score, from+1
		out[to].Explain.Reranker = name
		if v, ok := relevance[cs[from].ID]; ok {
			out[to].Explain.Relevance = &v
		}
	}
	return out, name
}

// reranked reports what a reranker did. The one that keeps the order does nothing worth a number.
func reranked(ctx context.Context, name string, start time.Time, err error) {
	if name == (None{}).Info().Name {
		return
	}
	tags := map[string]string{"reranker": name, "outcome": "ok"}
	if err != nil {
		tags["outcome"] = "failed"
	}
	telemetry.Count("argus.search.reranks", 1, tags)
	telemetry.Timed(ctx, "argus.search.rerank.latency", start, tags)
}

// textOf is what a document says, under whichever name its kind keeps it.
func textOf(d Doc) string {
	for _, k := range []string{"text", "summary", "definition", "body"} {
		if s := d.Str(k); s != "" {
			return s
		}
	}
	return ""
}

// The ontology as search and ask read it: classes and properties with their labels, aliases and definitions, the class
// tree and the same ordering rules as the registry (active elements sorted by label). The registry domain supplies it
// through the Registry port, StaticRegistry serves tests and a process without the registry.

// Schema is one version of the ontology, in the order its elements were made.
type Schema struct {
	classes map[string]knowledge.Class
	props   map[string]knowledge.Property
	corder  []string
	porder  []string
	version string
}

// NewSchema builds a schema, status defaults to accepted and cardinality to many.
func NewSchema(version string, classes []knowledge.Class, props []knowledge.Property) *Schema {
	s := &Schema{classes: map[string]knowledge.Class{}, props: map[string]knowledge.Property{}, version: version}
	for _, c := range classes {
		if c.Status == "" {
			c.Status = "accepted"
		}
		if _, ok := s.classes[c.ID]; !ok {
			s.corder = append(s.corder, c.ID)
		}
		s.classes[c.ID] = c
	}
	for _, p := range props {
		if p.Status == "" {
			p.Status = "accepted"
		}
		if p.Cardinality == "" {
			p.Cardinality = "many"
		}
		if _, ok := s.props[p.ID]; !ok {
			s.porder = append(s.porder, p.ID)
		}
		s.props[p.ID] = p
	}
	return s
}

// Version is the ontology's semantic version.
func (s *Schema) Version() string {
	return s.version
}

// Class looks up a class.
func (s *Schema) Class(id string) (knowledge.Class, bool) {
	c, ok := s.classes[id]
	return c, ok
}

// Property looks up a property.
func (s *Schema) Property(id string) (knowledge.Property, bool) {
	p, ok := s.props[id]
	return p, ok
}

// Classes lists every class in the order they were made.
func (s *Schema) Classes() []knowledge.Class {
	out := make([]knowledge.Class, len(s.corder))
	for i, id := range s.corder {
		out[i] = s.classes[id]
	}
	return out
}

// Properties lists every property in the order they were made.
func (s *Schema) Properties() []knowledge.Property {
	out := make([]knowledge.Property, len(s.porder))
	for i, id := range s.porder {
		out[i] = s.props[id]
	}
	return out
}

// ActiveClasses lists the accepted classes sorted by label.
func (s *Schema) ActiveClasses() []knowledge.Class {
	var out []knowledge.Class
	for _, c := range s.Classes() {
		if c.Status == "accepted" {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// ActiveProperties lists the accepted properties of a kind (any kind when empty) sorted by label.
func (s *Schema) ActiveProperties(kind string) []knowledge.Property {
	var out []knowledge.Property
	for _, p := range s.Properties() {
		if p.Status == "accepted" && (kind == "" || p.Kind == kind) {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// Ancestors lists the parents of a class, nearest first.
func (s *Schema) Ancestors(id string) []string {
	var out []string
	seen := map[string]bool{id: true}
	cur, ok := s.classes[id]
	for ok && cur.Parent != "" && !seen[cur.Parent] {
		out = append(out, cur.Parent)
		seen[cur.Parent] = true
		cur, ok = s.classes[cur.Parent]
	}
	return out
}

// Descendants lists every active class below one.
func (s *Schema) Descendants(id string) []string {
	active := s.ActiveClasses()
	var out []string
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range active {
			if c.Parent == cur && !slices.Contains(out, c.ID) {
				out = append(out, c.ID)
				stack = append(stack, c.ID)
			}
		}
	}
	return out
}

// Family is a class and those below it as a set, nil for no class.
func (s *Schema) Family(id string) map[string]bool {
	if id == "" {
		return nil
	}
	out := basic.SetOf(s.Descendants(id))
	out[id] = true
	return out
}

// IsA tells whether a class is the ancestor or below it.
func (s *Schema) IsA(class, ancestor string) bool {
	return class != "" && ancestor != "" && (class == ancestor || slices.Contains(s.Ancestors(class), ancestor))
}

// Resolve follows merge redirects to the surviving element id.
func (s *Schema) Resolve(id string) string {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		next := ""
		if c, ok := s.classes[id]; ok {
			next = c.MergedInto
		} else if p, ok := s.props[id]; ok {
			next = p.MergedInto
		}
		if next == "" {
			return id
		}
		id = next
	}
	return id
}

// Label is the label of a class or property, else the id itself.
func (s *Schema) Label(id string) string {
	if c, ok := s.classes[id]; ok {
		return c.Label
	}
	if p, ok := s.props[id]; ok {
		return p.Label
	}
	return id
}

// Registry gives the ontology as of the context's point of view (the registry domain implements it).
type Registry interface {
	Schema(ctx context.Context) (*Schema, error)
}

// StaticRegistry is a registry with one fixed schema.
type StaticRegistry struct {
	S *Schema
}

// Schema returns the fixed schema.
func (r StaticRegistry) Schema(context.Context) (*Schema, error) {
	if r.S == nil {
		return NewSchema("0.0.0", nil, nil), nil
	}
	return r.S, nil
}

// The scopes a database has served, and the relay that keeps their documents current: a process that follows every
// scope's version log so that writes reach a shared index within about a second when nobody is searching. A search
// refreshes the index first anyway, so the relay is about freshness for others, never about correctness.

// served is the table of the scopes the database has served. It holds names only, so every scope may read it.
var served = &db.Table{Name: "scopes", Global: true, Columns: []db.Column{{Name: "seen_at", Type: db.Time}}}

// remembered is how long this process trusts that a scope it recorded is still on the table. Another process may erase
// the scope.
const remembered = time.Minute

// seenScopes remembers when this process recorded a scope.
type seenScopes struct {
	mu   sync.Mutex
	seen map[scope.Scope]time.Time
}

// failingScopes remembers since when each scope's refresh fails.
type failingScopes struct {
	mu    sync.Mutex
	since map[scope.Scope]time.Time
}

// note records how a refresh of a scope ended and tells how long it has been failing, in seconds.
func (f *failingScopes) note(sc scope.Scope, err error) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.since, sc)
		return 0
	}
	at, known := f.since[sc]
	if !known {
		at = time.Now()
		f.since[sc] = at
	}
	return time.Since(at).Seconds()
}

// Touched tells whether this process recorded a scope a short while ago.
func (s *Service) Touched(sc scope.Scope) bool {
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	at, ok := s.scopes.seen[sc]
	return ok && time.Since(at) < remembered
}

// Touch records that a scope is served, before anything is written into it. The relay follows every such scope, and all
// of them are erased with their tenant.
func (s *Service) Touch(ctx context.Context, sc scope.Scope) error {
	if s.o.DB == nil || s.Touched(sc) {
		return nil
	}
	err := s.o.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.InsertNew(ctx, served, served.Names(), []db.Row{{"seen_at": time.Now()}})
		return err
	})
	if err != nil {
		return err
	}
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	s.scopes.seen[sc] = time.Now()
	return nil
}

// Leave forgets that a scope is served, once nothing is left in it.
func (s *Service) Leave(ctx context.Context, sc scope.Scope) error {
	if s.o.DB == nil {
		return nil
	}
	err := s.o.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Delete(ctx, served, expr.And(expr.Eq("tenant", sc.Tenant), expr.Eq("namespace", sc.Namespace)))
		if err != nil {
			return err
		}
		_, err = tx.Delete(ctx, kv, expr.Eq("key", stateKey))
		return err
	})
	s.scopes.mu.Lock()
	defer s.scopes.mu.Unlock()
	delete(s.scopes.seen, sc)
	return err
}

// Scopes lists the scopes the database has served, the default one always among them.
func (s *Service) Scopes(ctx context.Context) ([]scope.Scope, error) {
	out := []scope.Scope{scope.Default}
	if s.o.DB == nil {
		return out, nil
	}
	err := s.o.DB.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, served, db.Query{Order: []expr.Order{expr.Asc("tenant"), expr.Asc("namespace")}})
		for _, r := range rows {
			sc := scope.Scope{Tenant: store.Str(r, "tenant"), Namespace: store.Str(r, "namespace")}
			if sc != scope.Default {
				out = append(out, sc)
			}
		}
		return err
	})
	return out, err
}

// RelayOnce refreshes every scope and reports how many documents it rewrote and the longest lag left, in
// seconds. A scope that fails does not stop the others, and is at least as far behind as it has been failing.
func (s *Service) RelayOnce(ctx context.Context) (int, float64, error) {
	scopes, err := s.Scopes(ctx)
	if err != nil {
		return 0, 0, err
	}
	total, worst := 0, 0.0
	var errs []error
	for _, sc := range scopes {
		n, lag, err := s.relayScope(scope.With(ctx, sc))
		if err != nil {
			errs = append(errs, err)
		}
		total, worst = total+n, max(worst, lag, s.failing.note(sc, err))
	}
	telemetry.Gauge("argus.relay.lag_seconds", worst, nil)
	return total, worst, errors.Join(errs...)
}

// relayScope refreshes the context's scope.
func (s *Service) relayScope(ctx context.Context) (int, float64, error) {
	b, err := s.For(ctx)
	if err != nil {
		return 0, 0, err
	}
	t0 := time.Now()
	got, err := b.Refresh(ctx, true)
	lag, lerr := s.follow.Lag(ctx, b.P)
	if err != nil || lerr != nil {
		telemetry.Count("argus.relay.errors", 1, nil)
		return 0, lag, errors.Join(err, lerr)
	}
	n, err := b.refreshDocuments(ctx)
	if err != nil {
		telemetry.Count("argus.relay.errors", 1, nil)
		return 0, lag, err
	}
	for _, k := range got {
		n += k
	}
	if n > 0 {
		telemetry.Count("argus.relay.batches", 1, nil)
		telemetry.Count("argus.relay.ops", float64(n), nil)
		telemetry.Timed(ctx, "argus.relay.batch.duration", t0, nil)
	}
	return n, lag, nil
}

// refreshDocuments brings the document store's search index up to date.
func (b *Bound) refreshDocuments(ctx context.Context) (int, error) {
	if b.P.X.Docs.Store == nil {
		return 0, nil
	}
	return b.P.X.Docs.Refresh(store.Live(ctx))
}

// Relay runs RelayOnce every interval until ctx ends, errors are logged and tried again on the next round.
func (s *Service) Relay(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(max(every, 50*time.Millisecond))
	defer t.Stop()
	for {
		n, lag, err := s.RelayOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.ErrorContext(ctx, "relay", "err", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "relay applied", "documents", n, "lag_s", lag)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
