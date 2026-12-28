// The plane of one property (GET /temporal/plane): every version of every fact that was ever a value of one property of
// one entity, with the quotes behind each. The two-axis chart draws it, and the changelog of a fact reads it as a list
// of what changed.

package rest

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// planeLimit is how many versions one plane reads. Past it the answer says that it is cut.
const planeLimit = 20_000

// planeRoute answers GET /temporal/plane/{eid}/{pid}. A fact that came from another entity or property, by a merge or
// a correction, brings the versions from before then, with "here" false.
func (g *API) planeRoute(c *call) (any, error) {
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	eid, pid := c.path("eid"), c.path("pid")
	ids, vs, cut, err := planeVersions(c.ctx, l.stores[0], eid, pid)
	if err != nil {
		return nil, err
	}
	rects := make([]map[string]any, 0, len(vs))
	for _, v := range vs {
		d := store.Map(v, "data")
		r := lab.rect(v, d)
		r["here"] = d["subject_id"] == eid && d["property_id"] == pid
		rects = append(rects, r)
	}
	sources, err := g.planeSources(c.ctx, l.stores[0], ids)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"entity": lab.ent(eid), "property": lab.prop(pid), "cardinality": nil, "rects": rects,
		"sources": sources, "truncated": cut}
	if p := lab.o.Properties[lab.o.Resolve(pid)]; p != nil {
		out["cardinality"] = p.Cardinality
	}
	return out, nil
}

// planeVersions reads the facts that ever had this subject and property, and all versions of them, oldest belief
// first. It tells whether there are more than planeLimit.
func planeVersions(ctx context.Context, s *store.Store, eid, pid string) ([]string, []store.Row, bool, error) {
	here, err := s.Range(ctx, store.Window{Kind: "assertions", Limit: planeLimit,
		Where: expr.And(expr.InField("data", "subject_id", eid), expr.InField("data", "property_id", pid))})
	if err != nil || len(here) == 0 {
		return nil, nil, false, err
	}
	ids := make([]string, len(here))
	for i, v := range here {
		ids[i] = store.Str(v, "id")
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	vs, err := s.Range(ctx, store.Window{Kind: "assertions", Limit: planeLimit + 1, Where: expr.In("id", ids...)})
	if err != nil {
		return nil, nil, false, err
	}
	return ids, vs[:min(len(vs), planeLimit)], len(vs) > planeLimit || len(here) == planeLimit, nil
}

// rect is one version of a fact: a value, when it held, and when we believed so.
func (l *tlabels) rect(v store.Row, d map[string]any) map[string]any {
	f := l.fact(d)
	out := map[string]any{}
	for _, k := range []string{"id", "vid", "valid_from", "valid_to", "tx_from", "tx_to", "author_kind", "author",
		"reason"} {
		out[k] = v[k]
	}
	for _, k := range []string{"value", "object_id", "subject", "property", "state", "assertion_status", "confidence",
		"locked", "merged_into"} {
		out[k] = f[k]
	}
	return out
}

// planeSources lists the quotes that were ever recorded behind some facts, with when we had each. A document that was
// deleted since has no title.
func (g *API) planeSources(ctx context.Context, s *store.Store, facts []string) ([]map[string]any, error) {
	out := []map[string]any{}
	if len(facts) == 0 {
		return out, nil
	}
	vs, err := s.Range(ctx, store.Window{Kind: "evidence", Limit: planeLimit,
		Where: expr.InField("data", "target_id", facts...)})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, v := range vs {
		if id := loose.String(store.Map(v, "data")["doc_id"]); id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	docs, err := g.d.Docs.Documents(store.Live(ctx), slices.Compact(ids))
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		d := store.Map(v, "data")
		var title any
		if doc, ok := docs[loose.String(d["doc_id"])]; ok {
			title = doc.Title
		}
		out = append(out, map[string]any{"id": v["id"], "fact_id": d["target_id"], "doc_id": d["doc_id"],
			"doc_title": title, "quote": d["quote"], "speaker": d["speaker"], "start": d["start"], "end": d["end"],
			"tx_from": v["tx_from"], "tx_to": v["tx_to"], "reason": v["reason"]})
	}
	return out, nil
}
