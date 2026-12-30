// The entity page's side panels: its alerts and watches, the merges that touched it, the contradictions that ended
// its facts, and its summary (alerts.py and knowledge.py).

package rest

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// kbRoutes registers the side panel routes.
func (g *API) kbRoutes() {
	g.handle("GET /ui/team/alerts", access.OntologyRead, g.alertList)
	g.handle("GET /ui/team/alerts/watching", access.OntologyRead, g.watching)
	g.handle("GET /resolution/merges", access.OntologyRead, g.merges)
	g.handle("GET /contradictions", access.OntologyRead, g.contradictions)
	g.handle("GET /entities/{id}/summary", access.OntologyRead, g.entitySummary)
	g.handle("GET /temporal/timeline/{id}", access.OntologyRead, g.timelineRoute)
}

// alertList answers GET /ui/team/alerts: the actor's alerts, newest first, with counts per kind. It scans for
// new changes first when anything was written.
func (g *API) alertList(c *call) (any, error) {
	limit, err := c.qint("limit", 200)
	if err != nil {
		return nil, err
	}
	a, err := g.d.Alerts.For(c.ctx, scope.Of(c.ctx))
	if err != nil {
		return nil, err
	}
	if store.ViewOf(c.ctx) == nil {
		if _, err := a.Scan(c.ctx, alerts.ScanOptions{IfChanged: true}); err != nil {
			return nil, err
		}
	}
	l, err := a.List(c.ctx, c.actor(), alerts.ListQuery{Kind: c.q("kind", ""), State: c.q("state", "open"),
		EntityID: c.q("entity_id", ""), Limit: min(limit, 500)})
	if err != nil {
		return nil, err
	}
	open := map[string]any{}
	all := 0
	for _, k := range alerts.Kinds {
		open[k] = l.Counts.Open[k]
		all += l.Counts.Open[k]
	}
	open["all"] = all
	items := make([]map[string]any, 0, len(l.Items))
	for _, r := range l.Items {
		items = append(items, withScope(c.ctx, r))
	}
	return map[string]any{"items": items, "total": l.Total, "counts": map[string]any{"open": open,
		"unread": l.Counts.Unread, "done": l.Counts.Done, "snoozed": l.Counts.Snoozed}, "watches": l.Watches,
		"member": l.Member}, nil
}

// watching answers GET /ui/team/alerts/watching.
func (g *API) watching(c *call) (any, error) {
	a, err := g.d.Alerts.For(c.ctx, scope.Of(c.ctx))
	if err != nil {
		return nil, err
	}
	w, err := a.Watching(c.ctx, c.actor(), c.q("kind", ""), c.q("id", ""))
	if err != nil {
		return nil, err
	}
	var mine any
	if w.Watch != nil {
		mine = withScope(c.ctx, w.Watch)
	}
	props := []map[string]any{}
	for _, p := range w.Properties {
		props = append(props, map[string]any{"id": p.ID, "label": p.Label, "key": p.Key, "facts": p.Facts})
	}
	others := w.Others
	if others == nil {
		others = []string{}
	}
	return map[string]any{"watch": mine, "others": others, "properties": props, "member": w.Member}, nil
}

// merges answers GET /resolution/merges: the latest merges, with both names.
func (g *API) merges(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var w []expr.Expr
	if s := c.q("status", ""); s != "" {
		w = append(w, expr.Eq("status", s))
	}
	if e := c.q("entity_id", ""); e != "" {
		w = append(w, expr.Or(expr.Eq("target_id", e), expr.Eq("source_id", e)))
	}
	rows, err := k.Store().Rows(c.ctx, knowledge.EntityMerges, store.Query{Where: expr.And(w...),
		Order: []expr.Order{expr.Desc("created_at")}, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		v := withScope(c.ctx, m)
		for _, side := range []string{"source", "target"} {
			v[side+"_name"] = nil
			if e, err := k.Store().Get(c.ctx, knowledge.Entities, store.Str(m, side+"_id")); err == nil && e != nil {
				v[side+"_name"] = e["name"]
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// contradictions answers GET /contradictions: facts ended by a newer fact, with both facts.
func (g *API) contradictions(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	var mine map[string]bool
	if e := c.q("entity_id", ""); e != "" {
		rows, err := w.rows(knowledge.Assertions, expr.Or(expr.Eq("subject_id", e), expr.Eq("object_id", e)))
		if err != nil {
			return nil, err
		}
		mine = map[string]bool{}
		for _, a := range rows {
			mine[store.Str(a, "id")] = true
		}
	}
	links, err := w.k.Links(c.ctx, c.q("assertion_id", ""), c.q("status", "applied"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, l := range links {
		if mine != nil && !mine[store.Str(l, "b_id")] {
			continue
		}
		newer, err := w.contradictionSide(store.Str(l, "a_id"))
		if err != nil {
			return nil, err
		}
		older, err := w.contradictionSide(store.Str(l, "b_id"))
		if err != nil {
			return nil, err
		}
		v := withScope(c.ctx, l)
		v["newer"], v["older"] = newer, older
		out = append(out, v)
	}
	return out, nil
}

// entitySummary answers GET /entities/{id}/summary.
func (g *API) entitySummary(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	id := c.path("id")
	e, err := k.Entity(c.ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, status(404, "no such entity")
	}
	s, err := k.NewSummaries(c.ctx, nil).Get(c.ctx, id)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return map[string]any{"entity_id": id, "text": "", "sentences": []any{}, "proof_count": 0, "fact_count": 0,
			"version": 0, "stale": false, "locked": false}, nil
	}
	return withScope(c.ctx, s), nil
}
