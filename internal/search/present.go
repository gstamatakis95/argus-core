// Presenting results: each kind in the shape agents and the search box read (search.core.present), and the
// explanation and reranking every result goes through before it is shown.

package search

import (
	"context"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/index"
)

// Present is one search result.
func Present(kind string, d Doc) map[string]any {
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
	if es, ok := view["evidence"].([]map[string]any); ok {
		for _, e := range es[:min(3, len(es))] {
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
func (b *Bound) explain(fused []Fused, got Ranked, kind string, p *plan) {
	for i := range fused {
		f := &fused[i]
		e := &Explain{Methods: map[string]MethodScore{}, Fused: f.Score, Reranker: p.r.Reranker, Recipe: p.r.Name}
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

// rerank reorders the fused list as the recipe says.
func (b *Bound) rerank(ctx context.Context, in []Fused, got Ranked, kind string, p *plan) []Fused {
	switch p.r.Reranker {
	case "mmr":
		lambda := p.r.MMRLambda
		if lambda == 0 {
			lambda = 0.7
		}
		return MMR(in, func(id string) []float32 { return got.Docs[id].Vector() }, lambda)
	case "node_distance":
		if p.reach == nil {
			return in
		}
		return ByDistance(in, func(id string) (int, bool) { return hopsOf(kind, got.Docs[id], p.reach) })
	case "cross_encoder":
		return CrossEncode(ctx, b.s.o.Decide, p.req.Models, p.req.Q, in, func(id string) string {
			d := got.Docs[id]
			return strings.TrimSpace(index.Head(d) + " " + d.Str("text"))
		})
	}
	return in
}
