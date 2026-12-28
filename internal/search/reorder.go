// The last step of a search: the candidates of every kind go to the reranker as one list. The reranker decides the
// order and nothing else, and a search never fails because of it.

package search

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	core "github.com/gstamatakis95/argus-knowledge-base/internal/search/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// candidate is something the methods found, with its projected document.
type candidate struct {
	Fused
	kind string
	doc  Doc
}

// reranker builds the reranker of a search: the one the call asks for, else the one the algorithm settings name, else
// search.reranker, else the recipe's. Parameters set without a name go to whichever runs, as far as it knows
// them. Without a model for the step, the one that asks a model gives way to the standard one.
func (s *Service) reranker(ctx context.Context, r recipe, asked string) (rerank.Reranker, error) {
	in := core.Input{Service: s.o.Reranker}
	if s.o.Gen != nil && kset.LLMOn(ctx, core.Step) {
		in.Gen = s.o.Gen
	}
	spec := kset.Algorithm(ctx, core.Stage.Name())
	if asked != "" && asked != spec.Name {
		spec = algo.Spec{Name: asked}
	}
	if spec.Name == "" {
		return core.Stage.Build(in, algo.Spec{Name: r.Reranker}, spec.Params)
	}
	return core.Stage.Build(in, spec, nil)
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
		cs[i] = rerank.Candidate{ID: c.kind + ":" + c.ID, Kind: c.kind, Title: index.Head(c.doc), Text: textOf(c.doc),
			Score: c.Score, Hops: hops, Vector: c.doc.Vector()}
	}
	start := time.Now()
	scores, err := p.order.Rerank(ctx, rerank.Request{Query: p.req.Q, Candidates: cs, Models: p.req.Models,
		RunID: p.req.RunID, BudgetUSD: p.req.BudgetUSD})
	reranked(name, start, err)
	if err != nil {
		slog.WarnContext(ctx, "the reranker failed, the search keeps its order", "reranker", name, "error", err)
		scores, name = nil, core.None{}.Info().Name
	}
	relevance := make(map[string]float64, len(scores))
	for _, s := range scores {
		relevance[s.ID] = round6(s.Relevance)
	}
	out := make([]candidate, len(in))
	for to, from := range rerank.Order(cs, scores) {
		out[to] = in[from]
		out[to].Score = in[to].Score
		out[to].Explain.Reranker = name
		if v, ok := relevance[cs[from].ID]; ok {
			out[to].Explain.Relevance = &v
		}
	}
	return out, name
}

// reranked reports what a reranker did. The one that keeps the order does nothing worth a number.
func reranked(name string, start time.Time, err error) {
	if name == (core.None{}).Info().Name {
		return
	}
	tags := map[string]string{"reranker": name, "outcome": "ok"}
	if err != nil {
		tags["outcome"] = "failed"
	}
	telemetry.Count("argus.search.reranks", 1, tags)
	telemetry.Timed("argus.search.rerank.latency", start, tags)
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
