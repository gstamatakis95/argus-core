// The /temporal routes (lab/http/temporal.py and temporal_views.py): the queries that need more than one point of the
// plane (history of one thing, ranges on either axis, what was learned in a window, the difference between two points,
// the valid-by-transaction plane of one property, the structural checks) and the writes that are about time itself.
// Each domain keeps its own version log, so a read that names no kind merges the logs of the knowledge, registry,
// ingest and review domains.

package rest

import (
	"context"
	"net/http"
	"sort"

	"github.com/gstamatakis95/argus-core/ports/access"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// temporalRoutes registers /temporal/* (the timeline is in timeline.go).
func (g *API) temporalRoutes() {
	g.handle("GET /temporal/axes", access.OntologyRead, g.axes)
	g.handle("GET /temporal/snapshot/{kind}", access.OntologyRead, g.snapshotRoute)
	g.handle("GET /temporal/history/{kind}/{id}", access.OntologyRead, g.historyOf)
	g.handle("GET /temporal/range", access.OntologyRead, g.rangeRoute)
	g.handle("GET /temporal/learned", access.OntologyRead, g.learnedRoute)
	g.handle("GET /temporal/diff", access.OntologyRead, g.diffRoute)
	g.handle("GET /temporal/plane/{eid}/{pid}", access.OntologyRead, g.planeRoute)
	g.handle("GET /temporal/check", access.OntologyRead, g.checkRoute)
	g.handle("POST /temporal/facts/{id}/validity", access.ReviewDecide, g.factValidity)
	g.handle("POST /temporal/entities/{id}/validity", access.ReviewDecide, g.entityValidity)
	g.handle("GET /temporal/duplicates", access.OntologyRead, g.duplicatesRoute)
	g.handle("POST /temporal/duplicates/merge", access.ReviewDecide, g.mergeDuplicatesRoute)
	g.handle("GET /temporal/query", access.OntologyRead, g.snapshotQuery)
	g.handle("GET /temporal/export", access.ExportRun, g.exportHistory)
}

// vlog is the version logs of the domains, knowledge first.
type vlog struct {
	stores []*store.Store
}

// vlogOf binds the version logs to the request's scope.
func (g *API) vlogOf(ctx context.Context) (*vlog, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	in, err := g.d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return &vlog{stores: []*store.Store{k.Store(), reg.St, in.Store(), r.Store()}}, nil
}

// of is the store that keeps a kind, knowledge when none does.
func (l *vlog) of(kind string) *store.Store {
	for _, s := range l.stores {
		if s.Table(kind) != nil {
			return s
		}
	}
	return l.stores[0]
}

// each runs a read on the stores a kind lives in (all of them when the kind is empty) and merges the versions
// by transaction time.
func (l *vlog) each(kind string, limit int, read func(*store.Store) ([]store.Row, error)) ([]store.Row, error) {
	stores := l.stores
	if kind != "" {
		stores = []*store.Store{l.of(kind)}
	}
	var out []store.Row
	for _, s := range stores {
		vs, err := read(s)
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	if len(stores) > 1 {
		sort.SliceStable(out, func(i, j int) bool {
			a, b := store.Str(out[i], "tx_from"), store.Str(out[j], "tx_from")
			return a < b || (a == b && store.Str(out[i], "vid") < store.Str(out[j], "vid"))
		})
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// all reads every version of every domain.
func (l *vlog) all(ctx context.Context) ([]store.Row, error) {
	return l.each("", 0, func(s *store.Store) ([]store.Row, error) {
		return s.RawRows(ctx, store.Versions, store.Query{})
	})
}

// kindOf maps the short names of the history and diff routes.
func kindOf(kind string) string {
	switch kind {
	case "fact":
		return "assertions"
	case "entity":
		return "entities"
	}
	return kind
}

// viewPoint is the point the request looks at.
func viewPoint(c *call) bitemporal.Point {
	if p := store.ViewOf(c.ctx); p != nil {
		return *p
	}
	return bitemporal.Point{}
}

// axes answers GET /temporal/axes: the extent of both axes and the moments belief changed.
func (g *API) axes(c *call) (any, error) {
	l, err := g.vlogOf(c.ctx)
	if err != nil {
		return nil, err
	}
	vs, err := l.all(c.ctx)
	if err != nil {
		return nil, err
	}
	txMin, txMax, vMin, vMax := "", "", "", ""
	marks := map[[2]string]int{}
	for _, v := range vs {
		tx := store.Str(v, "tx_from")
		txMin, txMax = minStr(txMin, tx), max(txMax, tx)
		marks[[2]string{tx[:min(19, len(tx))], store.Str(v, "author_kind")}]++
		if store.Str(v, "kind") != "assertions" {
			continue
		}
		vMin = minStr(vMin, store.Str(v, "valid_from"))
		hi := store.Str(v, "valid_to")
		if hi == "" {
			hi = store.Str(v, "valid_from")
		}
		vMax = max(vMax, hi)
	}
	return map[string]any{"tx": map[string]any{"min": loose.OrNil(txMin), "max": loose.OrNil(txMax)},
		"valid": map[string]any{"min": loose.OrNil(vMin), "max": loose.OrNil(vMax)}, "versions": len(vs),
		"tx_marks": markList(marks), "now": bitemporal.Today()}, nil
}

// minStr is the smaller of two strings, the empty one not counting.
func minStr(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}

// markList lists the moments belief changed, by second and author kind, the last 400.
func markList(marks map[[2]string]int) []map[string]any {
	keys := make([][2]string, 0, len(marks))
	for k := range marks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0] < keys[j][0] || (keys[i][0] == keys[j][0] && keys[i][1] < keys[j][1])
	})
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{"at": k[0], "author_kind": loose.OrNil(k[1]), "n": marks[k]})
	}
	if len(out) > 400 {
		out = out[len(out)-400:]
	}
	return out
}

// snapshotRoute answers GET /temporal/snapshot/{kind}: the versions believed at tx_at and true at valid_at.
func (g *API) snapshotRoute(c *call) (any, error) {
	limit, err := c.qint("limit", 1000)
	if err != nil {
		return nil, err
	}
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	kind, p := c.path("kind"), viewPoint(c)
	vs, err := l.of(kind).Snapshot(c.ctx, kind, p.ValidAt, p.TxAt, c.qbool("world", true))
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": kind, "valid_at": loose.OrNil(p.ValidAt), "tx_at": loose.OrNil(p.TxAt),
		"total": len(vs), "items": lab.versions(page(vs, 0, max(limit, 0)), true)}, nil
}

// temporalReads binds the version logs and the labels.
func (g *API) temporalReads(c *call) (*vlog, *tlabels, error) {
	l, err := g.vlogOf(c.ctx)
	if err != nil {
		return nil, nil, err
	}
	lab, err := g.labelsOf(c.ctx)
	return l, lab, err
}

// historyOf answers GET /temporal/history/{kind}/{id}: every version of one thing.
func (g *API) historyOf(c *call) (any, error) {
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	kind := kindOf(c.path("kind"))
	vs, err := l.of(kind).History(c.ctx, kind, c.path("id"))
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, status(http.StatusNotFound, "no versions")
	}
	return map[string]any{"kind": c.path("kind"), "id": c.path("id"), "versions": lab.versions(vs, true)}, nil
}

// times normalises query parameters as instants. A bad one is a 400.
func (c *call) times(names ...string) ([]string, error) {
	out := make([]string, len(names))
	for i, n := range names {
		t, err := bitemporal.NormTime(c.q(n, ""))
		if err != nil {
			return nil, status(http.StatusBadRequest, "%s", err.Error())
		}
		out[i] = t
	}
	return out, nil
}

// rangeRoute answers GET /temporal/range: versions overlapping a valid-time and a transaction-time range.
func (g *API) rangeRoute(c *call) (any, error) {
	limit, err := c.qint("limit", 1000)
	if err != nil {
		return nil, err
	}
	t, err := c.times("valid_from", "valid_to", "tx_from", "tx_to")
	if err != nil {
		return nil, err
	}
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	kind := c.q("kind", "")
	w := store.Window{Kind: kind, ValidFrom: t[0], ValidTo: t[1], TxFrom: t[2], TxTo: t[3], Limit: limit}
	vs, err := l.each(kind, limit, func(s *store.Store) ([]store.Row, error) { return s.Range(c.ctx, w) })
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": len(vs), "items": lab.versions(vs, false)}, nil
}

// learnedRoute answers GET /temporal/learned: what was discovered, corrected or retired in a window.
func (g *API) learnedRoute(c *call) (any, error) {
	limit, err := c.qint("limit", 500)
	if err != nil {
		return nil, err
	}
	t, err := c.times("tx_from", "tx_to")
	if err != nil {
		return nil, err
	}
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	kind := c.q("kind", "")
	vs, err := l.each(kind, limit, func(s *store.Store) ([]store.Row, error) {
		return s.Learned(c.ctx, kind, t[0], t[1], limit)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": len(vs), "items": lab.versions(vs, false)}, nil
}

// pointJSON is a point as JSON.
func pointJSON(p bitemporal.Point) map[string]any {
	return map[string]any{"valid_at": loose.OrNil(p.ValidAt), "tx_at": loose.OrNil(p.TxAt)}
}

// diffRoute answers GET /temporal/diff: what differs between two points of the plane.
func (g *API) diffRoute(c *call) (any, error) {
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	kind := c.q("kind", "assertions")
	a, err := bitemporal.PointOf(c.q("from_valid", ""), c.q("from_tx", ""))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	b, err := bitemporal.PointOf(c.q("to_valid", ""), c.q("to_tx", ""))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	k := kindOf(kind)
	d, err := l.of(k).DiffPoints(c.ctx, k, a, b, true)
	if err != nil {
		return nil, err
	}
	if kind == "assertions" || kind == "fact" {
		d.Added, d.Removed = alive(d.Added), alive(d.Removed)
	}
	changed := make([]map[string]any, 0, len(d.Changed))
	desc := k
	if kind == "entity" {
		desc = kind
	}
	for _, ch := range d.Changed {
		changed = append(changed, map[string]any{"id": ch["id"], "fields": ch["fields"],
			"author_kind": ch["author_kind"], "author": ch["author"], "reason": ch["reason"],
			"label": lab.describe(desc, store.Map(ch, "data"))})
	}
	return map[string]any{"kind": kind, "from": pointJSON(a), "to": pointJSON(b),
		"added": lab.versions(d.Added, false), "removed": lab.versions(d.Removed, false), "changed": changed}, nil
}

// alive drops the fact versions that are part of neither world: merged, retracted or rejected.
func alive(vs []store.Row) []store.Row {
	out := []store.Row{}
	for _, v := range vs {
		switch store.Map(v, "data")["status"] {
		case "merged", "retracted", "rejected":
			continue
		}
		out = append(out, v)
	}
	return out
}

// planeRoute answers GET /temporal/plane/{eid}/{pid}: every version of every fact of one subject and property.
func (g *API) planeRoute(c *call) (any, error) {
	l, lab, err := g.temporalReads(c)
	if err != nil {
		return nil, err
	}
	eid, pid := c.path("eid"), c.path("pid")
	vs, err := l.stores[0].Range(c.ctx, store.Window{Kind: "assertions", Limit: 200000})
	if err != nil {
		return nil, err
	}
	rects := []map[string]any{}
	for _, v := range vs {
		d := store.Map(v, "data")
		if d["subject_id"] != eid || d["property_id"] != pid {
			continue
		}
		f := lab.fact(d)
		rects = append(rects, map[string]any{"id": v["id"], "vid": v["vid"], "value": f["value"],
			"state": f["state"], "assertion_status": f["assertion_status"], "valid_from": v["valid_from"],
			"valid_to": v["valid_to"], "tx_from": v["tx_from"], "tx_to": v["tx_to"], "author_kind": v["author_kind"],
			"author": v["author"], "reason": v["reason"]})
	}
	return map[string]any{"entity": lab.ent(eid), "property": lab.prop(pid), "rects": rects}, nil
}

// checkRoute answers GET /temporal/check: the structural invariants of every version log.
func (g *API) checkRoute(c *call) (any, error) {
	l, err := g.vlogOf(c.ctx)
	if err != nil {
		return nil, err
	}
	bad := map[string][]string{"well_formed": {}, "tx_chain": {}, "projection": {}}
	for _, s := range l.stores {
		kinds, err := s.Distinct(c.ctx, store.Versions, nil, "kind")
		if err != nil {
			return nil, err
		}
		var tables []*store.Table
		for k := range kinds {
			if t := s.Table(loose.String(k)); t != nil {
				tables = append(tables, t)
			}
		}
		sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
		got, err := s.Invariants(c.ctx, tables...)
		if err != nil {
			return nil, err
		}
		for k, v := range got {
			bad[k] = append(bad[k], v...)
		}
	}
	ok := true
	out := map[string]any{}
	for k, v := range bad {
		ok = ok && len(v) == 0
		out[k] = v[:min(50, len(v))]
	}
	return map[string]any{"ok": ok, "violations": out}, nil
}

// validityIn is the body of the validity routes.
type validityIn struct {
	ValidFrom *string `json:"valid_from"`
	ValidTo   *string `json:"valid_to"`
	Reviewer  string  `json:"reviewer"`
	Reason    string  `json:"reason"`
}

// factValidity answers POST /temporal/facts/{id}/validity: a person states when a fact held.
func (g *API) factValidity(c *call) (any, error) {
	in := validityIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	a, err := k.SetValidity(c.ctx, c.path("id"), basic.Deref(in.ValidFrom), basic.Deref(in.ValidTo), in.Reviewer,
		in.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "valid_from": a["valid_from"], "valid_to": a["valid_to"]}, nil
}

// entityValidity answers POST /temporal/entities/{id}/validity: when the entity itself existed in the world.
func (g *API) entityValidity(c *call) (any, error) {
	in := validityIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	e, err := k.Entity(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, status(http.StatusNotFound, "no such entity")
	}
	if err := knowledge.Yields(c.ctx, e); err != nil {
		return nil, err
	}
	t, err := c.bodyTimes(basic.Deref(in.ValidFrom), basic.Deref(in.ValidTo))
	if err != nil {
		return nil, err
	}
	if err := checkSpan(t[0], t[1]); err != nil {
		return nil, err
	}
	why := in.Reason
	if why == "" {
		why = "valid interval set by hand"
	}
	ctx := k.Store().Acting(c.ctx, "human", in.Reviewer, why, false)
	id := store.Str(e, "id")
	if _, err := k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "", store.Row{
		"valid_from": loose.OrNil(t[0]), "valid_to": loose.OrNil(t[1]), "locked": !access.ByAgent(c.ctx)}); err != nil {
		return nil, err
	}
	if err := k.Review().SetTag(ctx, "entity", id, "REVIEWED", in.Reviewer); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "valid_from": loose.OrNil(t[0]), "valid_to": loose.OrNil(t[1])}, nil
}

// startsBefore tells whether one normalised time is before another. A date is its midnight.
func startsBefore(a, b string) bool {
	x, errX := bitemporal.Canon(a)
	y, errY := bitemporal.Canon(b)
	if errX != nil || errY != nil {
		return a < b
	}
	return x < y
}

// checkSpan refuses an interval that holds at no point.
func checkSpan(from, to string) error {
	if from != "" && to != "" && !startsBefore(from, to) {
		return status(http.StatusBadRequest, "valid_from must be before valid_to")
	}
	return nil
}

// bodyTimes normalises instants given in a body. A bad one is a 400.
func (c *call) bodyTimes(vs ...string) ([]string, error) {
	out := make([]string, len(vs))
	for i, v := range vs {
		t, err := bitemporal.NormTime(v)
		if err != nil {
			return nil, status(http.StatusBadRequest, "%s", err.Error())
		}
		out[i] = t
	}
	return out, nil
}

// duplicatesRoute answers GET /temporal/duplicates: groups of near-duplicate facts, survivor first.
func (g *API) duplicatesRoute(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	lab, err := g.labelsOf(c.ctx)
	if err != nil {
		return nil, err
	}
	groups, err := k.FindDuplicates(c.ctx, nil)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, grp := range groups {
		if len(grp) == 0 {
			continue
		}
		dups := []map[string]any{}
		for _, x := range grp[1:] {
			dups = append(dups, lab.fact(x))
		}
		out = append(out, map[string]any{"survivor": lab.fact(grp[0]), "duplicates": dups})
	}
	return out, nil
}

// mergeDuplicatesRoute answers POST /temporal/duplicates/merge.
func (g *API) mergeDuplicatesRoute(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	ctx := k.Store().Acting(c.ctx, "human", c.reviewer(), "merge near-duplicate facts", false)
	n, groups, err := k.MergeDuplicates(ctx, nil, "near-duplicate facts")
	if err != nil {
		return nil, err
	}
	if groups == nil {
		groups = []knowledge.FactMerge{}
	}
	return map[string]any{"merged": n, "groups": groups}, nil
}

// tlabels names ids from current belief, so that an old version still shows a readable label (Labels).
type tlabels struct {
	ents map[string]store.Row
	o    *registry.Ontology
}

// labelsOf reads the current entities and ontology.
func (g *API) labelsOf(ctx context.Context) (*tlabels, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := k.Store().RawRows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(store.Live(ctx), "")
	if err != nil {
		return nil, err
	}
	lab := &tlabels{ents: map[string]store.Row{}, o: o}
	for _, e := range rows {
		lab.ents[store.Str(e, "id")] = e
	}
	return lab, nil
}

// ent is the name of an entity, following merges, nil when unknown.
func (l *tlabels) ent(id any) any {
	eid, _ := id.(string)
	seen := map[string]bool{}
	for eid != "" && !seen[eid] {
		e, ok := l.ents[eid]
		if !ok {
			return nil
		}
		seen[eid] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e["name"]
		}
		eid = store.Str(e, "merged_into")
	}
	return nil
}

// prop is the label of a property, else its id.
func (l *tlabels) prop(pid string) string {
	id := l.o.Resolve(pid)
	if id == "" {
		id = pid
	}
	if p, ok := l.o.Properties[id]; ok {
		return p.Label
	}
	return pid
}

// fact is a fact's state with names.
func (l *tlabels) fact(d map[string]any) map[string]any {
	var value any
	if loose.Present(d["object_id"]) {
		value = l.ent(d["object_id"])
	} else {
		value = factview.Value(d)
	}
	f, _ := d["features"].(map[string]any)
	return map[string]any{"id": d["id"], "subject_id": d["subject_id"], "subject": l.ent(d["subject_id"]),
		"property_id": d["property_id"], "property": l.prop(loose.String(d["property_id"])),
		"object_id": d["object_id"],
		"value":     value, "assertion_status": d["assertion_status"], "state": d["status"],
		"confidence": d["confidence"], "origin": d["origin"], "locked": loose.Present(d["locked"]),
		"merged_into": d["merged_into"], "temporal": f["temporal"]}
}

// describe is a one-line label of a version's state.
func (l *tlabels) describe(kind string, d map[string]any) string {
	switch kind {
	case "assertions":
		f := l.fact(d)
		return loose.Show(f["subject"]) + " · " + loose.Show(f["property"]) + " · " + loose.Show(f["value"])
	case "class", "property":
		for _, k := range []string{"label", "id"} {
			if loose.Present(d[k]) {
				return loose.Show(d[k])
			}
		}
		return ""
	}
	for _, k := range []string{"name", "title", "label", "quote", "tag", "text", "id"} {
		if loose.Present(d[k]) {
			r := []rune(loose.Show(d[k]))
			return string(r[:min(140, len(r))])
		}
	}
	return ""
}

// versions writes versions for the API (_version).
func (l *tlabels) versions(vs []store.Row, data bool) []map[string]any {
	out := make([]map[string]any, 0, len(vs))
	for _, v := range vs {
		out = append(out, l.version(v, data))
	}
	return out
}

// version writes one version for the API.
func (l *tlabels) version(v store.Row, data bool) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"vid", "kind", "id", "valid_from", "valid_to", "tx_from", "tx_to", "author_kind",
		"author", "reason", "prev_vid"} {
		out[k] = v[k]
	}
	d := store.Map(v, "data")
	if d == nil {
		d = map[string]any{}
	}
	out["label"] = l.describe(store.Str(v, "kind"), d)
	if store.Str(v, "kind") == "assertions" {
		out["fact"] = l.fact(d)
	}
	if ch, ok := v["changed"]; ok {
		out["changed"] = ch
	}
	if data {
		out["data"] = v["data"]
	}
	return out
}

// exportHistory answers GET /temporal/export: the whole bitemporal knowledge base as Turtle, which is also valid TriG,
// so both formats get the same text.
func (g *API) exportHistory(c *call) (any, error) {
	out, err := g.d.History(c.ctx)
	if err != nil {
		return nil, err
	}
	return &Raw{Media: "text/turtle", Body: out.Turtle()}, nil
}

// snapshotQuery answers GET /temporal/query: the statement a snapshot is read with, and one version as an example.
func (g *API) snapshotQuery(c *call) (any, error) {
	va, err := bitemporal.NormTime(c.q("valid_at", "2026-05-01"))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	ta, err := bitemporal.NormTime(c.q("tx_at", "2026-06-05T00:00:00+00:00"))
	if err != nil {
		return nil, status(http.StatusBadRequest, "%s", err.Error())
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	vs, err := k.Store().Range(c.ctx, store.Window{Kind: "assertions", Limit: 1})
	if err != nil {
		return nil, err
	}
	var example any
	if len(vs) > 0 {
		example = vs[0]
	}
	s := scope.Of(c.ctx)
	return map[string]any{"query": k.Store().ExplainSnapshot("assertions", va, ta), "example_version": example,
		"store": map[string]any{"engine": k.Store().DB().Engine(), "tenant": s.Tenant, "namespace": s.Namespace}}, nil
}
