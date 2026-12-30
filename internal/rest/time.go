// Calls about time: an entity along both time axes, the film of the graph, the plane of one property and the history.

package rest

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	reviewv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	workbenchv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/workbench/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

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

// kindOf maps the short names of the calls about history.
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
func viewPoint(ctx context.Context) bitemporal.Point {
	if p := store.ViewOf(ctx); p != nil {
		return *p
	}
	return bitemporal.Point{}
}

// getAxes answers GetAxes: the extent of both axes and the moments belief changed.
func (g *API) getAxes(ctx context.Context, _ *knowledgev1.GetAxesRequest) (any, error) {
	l, err := g.vlogOf(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := l.all(ctx)
	if err != nil {
		return nil, err
	}
	txMin, txMax, vMin, vMax := "", "", "", ""
	marks := map[[2]string]int{}
	for _, v := range vs {
		tx := store.Str(v, "tx_from")
		txMin, txMax = documents.Earlier(txMin, tx), max(txMax, tx)
		marks[[2]string{tx[:min(19, len(tx))], store.Str(v, "author_kind")}]++
		if store.Str(v, "kind") != "assertions" {
			continue
		}
		vMin = documents.Earlier(vMin, store.Str(v, "valid_from"))
		hi := store.Str(v, "valid_to")
		if hi == "" {
			hi = store.Str(v, "valid_from")
		}
		vMax = max(vMax, hi)
	}
	return map[string]any{"tx": map[string]any{"min": basic.OrNil(txMin), "max": basic.OrNil(txMax)},
		"valid": map[string]any{"min": basic.OrNil(vMin), "max": basic.OrNil(vMax)}, "versions": len(vs),
		"tx_marks": markList(marks), "now": bitemporal.Today()}, nil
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
		out = append(out, map[string]any{"at": k[0], "author_kind": basic.OrNil(k[1]), "n": marks[k]})
	}
	if len(out) > 400 {
		out = out[len(out)-400:]
	}
	return out
}

// getSnapshot answers GetSnapshot: the versions believed at tx_at and true at valid_at.
func (g *API) getSnapshot(ctx context.Context, m *knowledgev1.GetSnapshotRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 1000)
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	kind, p := m.GetKind(), viewPoint(ctx)
	vs, err := l.of(kind).Snapshot(ctx, kind, p.ValidAt, p.TxAt, (m.World == nil || m.GetWorld()))
	if err != nil {
		return nil, err
	}
	return map[string]any{"kind": kind, "valid_at": basic.OrNil(p.ValidAt), "tx_at": basic.OrNil(p.TxAt),
		"total": len(vs), "items": lab.versions(page(vs, 0, max(limit, 0)), true)}, nil
}

// temporalReads binds the version logs and the labels.
func (g *API) temporalReads(ctx context.Context) (*vlog, *tlabels, error) {
	l, err := g.vlogOf(ctx)
	if err != nil {
		return nil, nil, err
	}
	lab, err := g.labelsOf(ctx)
	return l, lab, err
}

// listVersions answers ListVersions: every version of one thing.
func (g *API) listVersions(ctx context.Context, m *knowledgev1.ListVersionsRequest) (any, error) {
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	kind := kindOf(m.GetKind())
	vs, err := l.of(kind).History(ctx, kind, m.GetId())
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, fault.NotFound("no versions")
	}
	return map[string]any{"kind": m.GetKind(), "id": m.GetId(), "versions": lab.versions(vs, true)}, nil
}

// listRange answers ListRange: versions overlapping a valid-time and a transaction-time range.
func (g *API) listRange(ctx context.Context, m *knowledgev1.ListRangeRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 1000)
	t, err := times(m.GetValidFrom(), m.GetValidTo(), m.GetTxFrom(), m.GetTxTo())
	if err != nil {
		return nil, err
	}
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	kind := m.GetKind()
	w := store.Window{Kind: kind, ValidFrom: t[0], ValidTo: t[1], TxFrom: t[2], TxTo: t[3], Limit: limit}
	vs, err := l.each(kind, limit, func(s *store.Store) ([]store.Row, error) { return s.Range(ctx, w) })
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": len(vs), "items": lab.versions(vs, false)}, nil
}

// listLearned answers ListLearned: what was discovered, corrected or retired in a window.
func (g *API) listLearned(ctx context.Context, m *knowledgev1.ListLearnedRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 500)
	t, err := times(m.GetTxFrom(), m.GetTxTo())
	if err != nil {
		return nil, err
	}
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	kind := m.GetKind()
	vs, err := l.each(kind, limit, func(s *store.Store) ([]store.Row, error) {
		return s.Learned(ctx, kind, t[0], t[1], limit)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": len(vs), "items": lab.versions(vs, false)}, nil
}

// pointJSON is a point as JSON.
func pointJSON(p bitemporal.Point) map[string]any {
	return map[string]any{"valid_at": basic.OrNil(p.ValidAt), "tx_at": basic.OrNil(p.TxAt)}
}

// comparePoints answers ComparePoints: what differs between two points of the plane.
func (g *API) comparePoints(ctx context.Context, m *knowledgev1.ComparePointsRequest) (any, error) {
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(m.GetKind(), "assertions")
	a, err := bitemporal.PointOf(m.GetFromValid(), m.GetFromTx())
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	b, err := bitemporal.PointOf(m.GetToValid(), m.GetToTx())
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	k := kindOf(kind)
	d, err := l.of(k).DiffPoints(ctx, k, a, b, true)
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

// checkVersions answers CheckVersions: the structural invariants of every version log.
func (g *API) checkVersions(ctx context.Context, _ *knowledgev1.CheckVersionsRequest) (any, error) {
	l, err := g.vlogOf(ctx)
	if err != nil {
		return nil, err
	}
	bad := map[string][]string{"well_formed": {}, "tx_chain": {}, "projection": {}}
	for _, s := range l.stores {
		kinds, err := s.Distinct(ctx, store.Versions, nil, "kind")
		if err != nil {
			return nil, err
		}
		var tables []*store.Table
		for k := range kinds {
			if t := s.Table(basic.String(k)); t != nil {
				tables = append(tables, t)
			}
		}
		sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
		got, err := s.Invariants(ctx, tables...)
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

// setFactValidity answers SetFactValidity: a person states when a fact held.
func (g *API) setFactValidity(ctx context.Context, m *knowledgev1.SetFactValidityRequest) (any, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	a, err := k.SetValidity(ctx, m.GetId(), m.GetValidFrom(), m.GetValidTo(), m.GetReviewer(),
		m.GetReason())
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": m.GetId(), "valid_from": a["valid_from"], "valid_to": a["valid_to"]}, nil
}

// setEntityValidity answers SetEntityValidity: when the entity itself existed in the world.
func (g *API) setEntityValidity(ctx context.Context, m *knowledgev1.SetEntityValidityRequest) (any, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	e, err := k.Entity(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.NotFound("no such entity")
	}
	if err := knowledge.Yields(ctx, e); err != nil {
		return nil, err
	}
	t, err := times(m.GetValidFrom(), m.GetValidTo())
	if err != nil {
		return nil, err
	}
	if err := checkSpan(t[0], t[1]); err != nil {
		return nil, err
	}
	why := m.GetReason()
	if why == "" {
		why = "valid interval set by hand"
	}
	ctx = k.Store().Acting(ctx, "human", m.GetReviewer(), why, false)
	id := store.Str(e, "id")
	if _, err := k.Store().Update(ctx, knowledge.Entities, expr.Eq("id", id), "", store.Row{
		"valid_from": basic.OrNil(t[0]), "valid_to": basic.OrNil(t[1]), "locked": !access.ByAgent(ctx)}); err != nil {
		return nil, err
	}
	if err := k.Review().SetTag(ctx, "entity", id, "REVIEWED", m.GetReviewer()); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "valid_from": basic.OrNil(t[0]), "valid_to": basic.OrNil(t[1])}, nil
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
		return fault.Invalid("valid_from must be before valid_to")
	}
	return nil
}

// times normalises instants given in a body. A bad one is a 400.
func times(vs ...string) ([]string, error) {
	out := make([]string, len(vs))
	for i, v := range vs {
		t, err := bitemporal.NormTime(v)
		if err != nil {
			return nil, fault.Invalid("%s", err.Error())
		}
		out[i] = t
	}
	return out, nil
}

// listDuplicateFacts answers ListDuplicateFacts: groups of near-duplicate facts, survivor first.
func (g *API) listDuplicateFacts(ctx context.Context, _ *knowledgev1.ListDuplicateFactsRequest) (any, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	lab, err := g.labelsOf(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := k.FindDuplicates(ctx, nil)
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

// mergeDuplicateFacts answers MergeDuplicateFacts.
func (g *API) mergeDuplicateFacts(ctx context.Context, m *knowledgev1.MergeDuplicateFactsRequest) (any, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	ctx = k.Store().Acting(ctx, "human", m.GetReviewer(), "merge near-duplicate facts", false)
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
	if basic.Present(d["object_id"]) {
		value = l.ent(d["object_id"])
	} else {
		value = knowledge.FactValue(d)
	}
	f, _ := d["features"].(map[string]any)
	return map[string]any{"id": d["id"], "subject_id": d["subject_id"], "subject": l.ent(d["subject_id"]),
		"property_id": d["property_id"], "property": l.prop(basic.String(d["property_id"])),
		"object_id": d["object_id"],
		"value":     value, "assertion_status": d["assertion_status"], "state": d["status"],
		"confidence": d["confidence"], "origin": d["origin"], "locked": basic.Present(d["locked"]),
		"merged_into": d["merged_into"], "temporal": f["temporal"]}
}

// describe is a one-line label of a version's state.
func (l *tlabels) describe(kind string, d map[string]any) string {
	switch kind {
	case "assertions":
		f := l.fact(d)
		return basic.Show(f["subject"]) + " · " + basic.Show(f["property"]) + " · " + basic.Show(f["value"]) +
			knowledge.StanceNote(basic.String(d["assertion_status"]))
	case "class", "property":
		for _, k := range []string{"label", "id"} {
			if basic.Present(d[k]) {
				return basic.Show(d[k])
			}
		}
		return ""
	}
	for _, k := range []string{"name", "title", "label", "quote", "tag", "text", "id"} {
		if basic.Present(d[k]) {
			r := []rune(basic.Show(d[k]))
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

// explainSnapshot answers ExplainSnapshot: the statement a snapshot is read with, and one version as an example.
func (g *API) explainSnapshot(ctx context.Context, m *knowledgev1.ExplainSnapshotRequest) (any, error) {
	va, err := bitemporal.NormTime(cmp.Or(m.GetValidAt(), "2026-05-01"))
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	ta, err := bitemporal.NormTime(cmp.Or(m.GetTxAt(), "2026-06-05T00:00:00+00:00"))
	if err != nil {
		return nil, fault.Invalid("%s", err.Error())
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := k.Store().Range(ctx, store.Window{Kind: "assertions", Limit: 1})
	if err != nil {
		return nil, err
	}
	var example any
	if len(vs) > 0 {
		example = vs[0]
	}
	s := scope.Of(ctx)
	return map[string]any{"query": k.Store().ExplainSnapshot("assertions", va, ta), "example_version": example,
		"store": map[string]any{"engine": k.Store().DB().Engine(), "tenant": s.Tenant, "namespace": s.Namespace}}, nil
}

// An entity along valid time, as believed at the request's transaction time (temporal_views.timeline): one lane
// per property, one bar per fact version.

// getTimeline answers GetTimeline.
func (g *API) getTimeline(ctx context.Context, m *knowledgev1.GetTimelineRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	id := m.GetEntityId()
	txAt := ""
	if p := store.ViewOf(ctx); p != nil {
		txAt = p.TxAt
	}
	live := store.Live(ctx)
	e, bands, err := w.k.Timeline(live, id)
	if err != nil {
		return nil, err
	}
	lanes, marks := w.lanes(bands, id, txAt)
	versions, err := w.k.Store().VersionsOf(live, knowledge.Entities.Name, store.Str(e, "id"))
	if err != nil {
		return nil, err
	}
	sl := []map[string]any{}
	for _, v := range versions {
		if !holdsAt(v, txAt) {
			continue
		}
		d := store.Map(v, "data")
		sl = append(sl, map[string]any{"valid_from": v["valid_from"], "valid_to": v["valid_to"], "name": d["name"],
			"class_id": d["class_id"], "status": d["status"], "tx_from": v["tx_from"]})
	}
	slices.SortStableFunc(sl, basic.By("valid_from"))
	return map[string]any{"entity": map[string]any{"id": id, "name": w.label(id), "slices": sl},
		"tx_at": basic.OrNil(txAt), "lanes": lanes, "tx_marks": marks}, nil
}

// holdsAt says whether a version was believed at txAt (the current belief when txAt is empty).
func holdsAt(v store.Row, txAt string) bool {
	to := store.Str(v, "tx_to")
	if txAt == "" {
		return to == ""
	}
	return store.Str(v, "tx_from") <= txAt && (to == "" || txAt < to)
}

// lanes groups the fact versions believed at txAt by property and direction.
func (w *wb) lanes(bands []knowledge.Band, id, txAt string) ([]map[string]any, []string) {
	lanes := map[string]map[string]any{}
	var order []string
	marks := map[string]bool{}
	for _, b := range bands {
		for _, v := range b.Versions {
			marks[store.Str(v, "tx_from")] = true
			if t := store.Str(v, "tx_to"); t != "" {
				marks[t] = true
			}
			d := store.Map(v, "data")
			if !holdsAt(v, txAt) || d["status"] == "merged" {
				continue
			}
			inverse := d["object_id"] == id && d["subject_id"] != id
			key := basic.String(d["property_id"])
			if inverse {
				key += "~"
			}
			if lanes[key] == nil {
				lanes[key] = w.lane(basic.String(d["property_id"]), inverse)
				order = append(order, key)
			}
			lanes[key]["bars"] = append(lanes[key]["bars"].([]map[string]any), w.bar(v, d, inverse))
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, k := range order {
		bars := lanes[k]["bars"].([]map[string]any)
		sort.SliceStable(bars, func(i, j int) bool {
			a, b := basic.String(bars[i]["valid_from"]), basic.String(bars[j]["valid_from"])
			return a < b || (a == b && basic.String(bars[i]["tx_from"]) < basic.String(bars[j]["tx_from"]))
		})
		out = append(out, lanes[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i]["inverse"] != out[j]["inverse"] {
			return out[j]["inverse"] == true
		}
		return basic.String(out[i]["property"]) < basic.String(out[j]["property"])
	})
	ms := make([]string, 0, len(marks))
	for m := range marks {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	return out, ms
}

// lane starts the lane of a property.
func (w *wb) lane(pid string, inverse bool) map[string]any {
	var card any
	if p, ok := w.o.Properties[w.o.Resolve(pid)]; ok {
		card = p.Cardinality
	}
	return map[string]any{"property_id": pid, "property": w.label(pid), "inverse": inverse, "cardinality": card,
		"bars": []map[string]any{}}
}

// bar is one fact version on a lane.
func (w *wb) bar(v store.Row, d map[string]any, inverse bool) map[string]any {
	value := knowledge.FactValue(d)
	if o := basic.String(d["object_id"]); o != "" {
		value = w.label(o)
	}
	if inverse {
		value = w.label(d["subject_id"])
	}
	f, _ := d["features"].(map[string]any)
	return map[string]any{"id": v["id"], "vid": v["vid"], "valid_from": v["valid_from"], "valid_to": v["valid_to"],
		"tx_from": v["tx_from"], "value": value, "state": d["status"], "assertion_status": d["assertion_status"],
		"origin": d["origin"], "locked": basic.Present(d["locked"]), "confidence": d["confidence"],
		"author_kind": v["author_kind"], "temporal": f["temporal"]}
}

// The film of the graph (the call GetFilm): a bounded slice of the graph and, for every fact in it,
// all of its versions with both intervals, so the Timeline screen can work out the graph at any point of the
// plane itself. The answer also cuts the knowledge axis into steps: one per source the agents read and one per
// sitting in which a person corrected something. Read-only, no model call.

const (
	filmMaxVersions = 200_000 // versions of facts read for one film, past this the answer says it is cut
	filmMaxSteps    = 240     // more than this and neighbouring steps are folded together
	personGapS      = 120     // two corrections by one person further apart than this are two sittings
)

// getFilm answers GetFilm, always over the whole record whatever point the caller looks at.
func (g *API) getFilm(ctx context.Context, m *knowledgev1.GetFilmRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 150)
	ctx = store.Live(ctx)
	f, err := g.newFilm(ctx)
	if err != nil {
		return nil, err
	}
	return f.run(ctx, m.GetFocus(), max(2, min(400, limit)))
}

// filmFact is one fact of the film with the ends of its latest version.
type filmFact struct {
	id, s, o, p string
	label       any
	one         bool
	value       any
	stance      string
	vs          []store.Row
}

// filmEvent is one thing a version did to belief.
type filmEvent struct {
	at, fact, what, who, by, why string
}

// stepKey groups events into steps: a person, a run, or nothing.
type stepKey struct {
	kind, val string
}

// filmStep is one step of the knowledge axis being built.
type filmStep struct {
	key            stepKey
	from, at, kind string
	by             any
	tally          map[string]int
	facts, runs    map[string]bool
	why            map[string]bool
}

// evidenceAt is when a source was recorded behind a fact, and by which run.
type evidenceAt struct {
	at, doc, run string
}

// film is what one film request reads.
type film struct {
	k      *knowledge.Knowledge
	docs   docs.Reader
	o      *registry.Ontology
	ents   map[string]store.Row
	memo   map[string]string
	facts  map[string]*filmFact
	order  []string
	adj    map[string]map[string]bool
	has    map[string]bool
	degree map[string]int
}

// newFilm binds the domains and reads the entities and the ontology.
func (g *API) newFilm(ctx context.Context) (*film, error) {
	f := &film{ents: map[string]store.Row{}, memo: map[string]string{}, facts: map[string]*filmFact{},
		adj: map[string]map[string]bool{}, has: map[string]bool{}, degree: map[string]int{}, docs: g.d.Docs}
	var err error
	if f.k, err = g.d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	if f.o, err = reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	rows, err := f.k.Store().RawRows(ctx, knowledge.Entities, store.Query{})
	for _, e := range rows {
		f.ents[store.Str(e, "id")] = e
	}
	return f, err
}

// res follows merges to the entity that survives, empty when the id leads nowhere.
func (f *film) res(eid string) string {
	if eid == "" {
		return ""
	}
	if r, ok := f.memo[eid]; ok {
		return r
	}
	seen := map[string]bool{}
	cur, out := eid, ""
	for cur != "" && !seen[cur] {
		e, ok := f.ents[cur]
		if !ok {
			break
		}
		seen[cur] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			out = cur
			break
		}
		cur = store.Str(e, "merged_into")
	}
	f.memo[eid] = out
	return out
}

// run builds the film.
func (f *film) run(ctx context.Context, focus string, limit int) (map[string]any, error) {
	cut, err := f.readFacts(ctx)
	if err != nil {
		return nil, err
	}
	focusID := f.res(focus)
	if focus != "" && focusID == "" {
		return nil, fault.NotFound("no such entity: '%s'", focus)
	}
	chosen, reachable := f.choose(focusID, limit)
	kept := f.keep(chosen, focusID)
	born, err := f.born(ctx, chosen)
	if err != nil {
		return nil, err
	}
	steps, err := f.steps(ctx, kept)
	if err != nil {
		return nil, err
	}
	pairs, err := f.pairs(ctx, kept)
	if err != nil {
		return nil, err
	}
	var fo any
	if focusID != "" {
		fo = map[string]any{"id": focusID, "name": f.ents[focusID]["name"]}
	}
	facts, nv := make([]map[string]any, 0, len(kept)), 0
	for _, x := range kept {
		facts = append(facts, x.json())
		nv += len(x.vs)
	}
	return map[string]any{"focus": fo, "nodes": f.nodes(chosen, born, focusID), "facts": facts, "steps": steps,
		"pairs": pairs, "valid": validExtent(kept), "now": bitemporal.Today(),
		"total": map[string]any{"entities": reachable, "versions": nv}, "truncated": len(chosen) < reachable,
		"log_cut": cut}, nil
}

// readFacts reads every version of every fact and keeps each fact once, with the ends of its latest version.
func (f *film) readFacts(ctx context.Context) (bool, error) {
	versions, err := f.k.Store().Range(ctx, store.Window{Kind: "assertions", Limit: filmMaxVersions + 1})
	if err != nil {
		return false, err
	}
	cut := len(versions) > filmMaxVersions
	byFact := map[string][]store.Row{}
	var order []string
	for _, v := range versions[:min(len(versions), filmMaxVersions)] {
		id := store.Str(v, "id")
		if _, ok := byFact[id]; !ok {
			order = append(order, id)
		}
		byFact[id] = append(byFact[id], v)
	}
	for _, id := range order {
		f.addFact(id, byFact[id])
	}
	for n := range f.has {
		f.degree[n] = len(f.adj[n])
	}
	return cut, nil
}

// addFact records one fact and the link it makes.
func (f *film) addFact(id string, vs []store.Row) {
	sort.SliceStable(vs, func(i, j int) bool {
		a, b := store.Str(vs[i], "tx_from"), store.Str(vs[j], "tx_from")
		return a < b || (a == b && bitemporal.Lo(store.Str(vs[i], "valid_from")) <
			bitemporal.Lo(store.Str(vs[j], "valid_from")))
	})
	d := store.Map(vs[len(vs)-1], "data")
	s, ob := f.res(basic.String(d["subject_id"])), f.res(basic.String(d["object_id"]))
	if s == "" || (basic.Present(d["object_id"]) && (ob == "" || ob == s)) {
		return
	}
	pid := basic.String(d["property_id"])
	p := f.o.Properties[f.o.Resolve(pid)]
	x := &filmFact{id: id, s: s, o: ob, p: pid, label: d["property_id"], stance: "asserted", vs: vs}
	if p != nil {
		x.label, x.one = p.Label, p.Cardinality == "one"
	}
	if ob == "" {
		x.value = knowledge.FactValue(d)
	}
	if st := basic.String(d["assertion_status"]); st != "" {
		x.stance = st
	}
	f.facts[id] = x
	f.order = append(f.order, id)
	f.has[s] = true
	if ob == "" {
		return
	}
	f.has[ob] = true
	if anyInWorld(vs) {
		f.link(s, ob)
		f.link(ob, s)
	}
}

// anyInWorld tells whether some version of a fact was part of the world.
func anyInWorld(vs []store.Row) bool {
	for _, v := range vs {
		switch store.Map(v, "data")["status"] {
		case "committed", "superseded", "pending":
			return true
		}
	}
	return false
}

// link adds b to the neighbours of a.
func (f *film) link(a, b string) {
	if f.adj[a] == nil {
		f.adj[a] = map[string]bool{}
	}
	f.adj[a][b] = true
}

// rank sorts entities by degree, most first, then by name.
func (f *film) rank(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for n := range ids {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if f.degree[a] != f.degree[b] {
			return f.degree[a] > f.degree[b]
		}
		na, nb := strings.ToLower(store.Str(f.ents[a], "name")), strings.ToLower(store.Str(f.ents[b], "name"))
		if na != nb {
			return na < nb
		}
		return a < b
	})
	return out
}

// choose picks the entities shown: the neighbourhood of the focus, else the most connected.
func (f *film) choose(focusID string, limit int) ([]string, int) {
	if focusID != "" {
		r := f.rank(f.adj[focusID])
		return append([]string{focusID}, r[:min(len(r), limit-1)]...), 1 + len(f.adj[focusID])
	}
	r := f.rank(f.has)
	return r[:min(len(r), limit)], len(f.has)
}

// keep lists the facts among the shown entities, by id, around a focus, its own facts and the links among its
// neighbours.
func (f *film) keep(chosen []string, focusID string) []*filmFact {
	shown := map[string]bool{}
	for _, n := range chosen {
		shown[n] = true
	}
	var out []*filmFact
	for _, id := range f.order {
		x := f.facts[id]
		if !shown[x.s] || (x.o != "" && !shown[x.o]) {
			continue
		}
		if focusID != "" && x.s != focusID && x.o != focusID && x.o == "" {
			continue
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// born is when each shown entity first entered the record.
func (f *film) born(ctx context.Context, chosen []string) (map[string]string, error) {
	shown := map[string]bool{}
	for _, n := range chosen {
		shown[n] = true
	}
	vs, err := f.k.Store().Range(ctx, store.Window{Kind: "entities", Limit: filmMaxVersions})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range vs {
		r, tx := f.res(store.Str(v, "id")), store.Str(v, "tx_from")
		if old, ok := out[r]; shown[r] && (!ok || tx < old) {
			out[r] = tx
		}
	}
	return out, nil
}

// what says what one new version did to belief about its fact.
func what(prev, v store.Row) string {
	d := store.Map(v, "data")
	if prev == nil {
		return whatFirst(d)
	}
	p := store.Map(prev, "data")
	if p["status"] == "pending" && d["status"] == "committed" {
		return whatFirst(d)
	}
	if w := whatStatus(basic.String(p["status"]), basic.String(d["status"])); w != "" {
		return w
	}
	pf, pt, vf, vt := store.Str(prev, "valid_from"), store.Str(prev, "valid_to"), store.Str(v, "valid_from"),
		store.Str(v, "valid_to")
	if pf != vf || pt != vt {
		if pt == "" && vt != "" && pf == vf {
			return "ended"
		}
		return "redated"
	}
	for _, k := range []string{"object_id", "value", "value_norm", "property_id", "subject_id", "assertion_status"} {
		if fmt.Sprint(p[k]) != fmt.Sprint(d[k]) {
			return "edited"
		}
	}
	return "support"
}

// whatFirst is what the first version of a fact did.
func whatFirst(d map[string]any) string {
	switch {
	case d["status"] == "pending":
		return "held"
	case d["assertion_status"] == "negated":
		return "denied"
	}
	return "learned"
}

// whatStatus is what a change of status did, empty when the status did not change in a way that tells.
func whatStatus(was, state string) string {
	if state == was {
		return ""
	}
	switch {
	case state == "rejected" || state == "retracted" || state == "merged":
		return "withdrawn"
	case state == "superseded":
		return "ended"
	case was == "rejected" || was == "retracted":
		return "learned"
	}
	return ""
}

// events lists what every version of the kept facts did, in time order.
func events(kept []*filmFact) []filmEvent {
	var out []filmEvent
	for _, x := range kept {
		var prev store.Row
		starts := map[string]bool{}
		for _, v := range x.vs {
			out = append(out, filmEvent{at: store.Str(v, "tx_from"), fact: x.id, what: what(prev, v),
				who: store.Str(v, "author_kind"), by: store.Str(v, "author"), why: store.Str(v, "reason")})
			prev = v
			starts[store.Str(v, "tx_from")] = true
		}
		for _, v := range x.vs {
			if to := store.Str(v, "tx_to"); to != "" && !starts[to] && !replaced(v, x.vs) {
				out = append(out, filmEvent{at: to, fact: x.id, what: "withdrawn", who: "system", why: "deleted"})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.at != b.at {
			return a.at < b.at
		}
		if a.fact != b.fact {
			return a.fact < b.fact
		}
		return a.what < b.what
	})
	return out
}

// replaced tells whether a later version covers some of a version's valid time.
func replaced(v store.Row, vs []store.Row) bool {
	for _, x := range vs {
		if store.Str(x, "tx_from") > store.Str(v, "tx_from") && bitemporal.Overlaps(store.Str(x, "valid_from"),
			store.Str(x, "valid_to"), store.Str(v, "valid_from"), store.Str(v, "valid_to")) {
			return true
		}
	}
	return false
}

// keyOf is the step an event names: its person, or its run.
func keyOf(e filmEvent) stepKey {
	if e.who == "human" {
		return stepKey{"person", e.by}
	}
	if strings.HasPrefix(e.why, "run ") {
		return stepKey{"run", e.why}
	}
	return stepKey{}
}

// secs reads an instant as seconds since the epoch.
func secs(ts string) float64 {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return float64(t.UnixMicro()) / 1e6
}

// cutSteps groups the events into steps of the knowledge axis.
func cutSteps(evs []filmEvent) []*filmStep {
	ahead := make([]*filmEvent, len(evs))
	var nxt *filmEvent
	for i := len(evs) - 1; i >= 0; i-- {
		ahead[i] = nxt
		if keyOf(evs[i]).kind != "" {
			nxt = &evs[i]
		}
	}
	var steps []*filmStep
	var cur *filmStep
	for i, e := range evs {
		person, key := e.who == "human", keyOf(e)
		if nx := ahead[i]; key.kind == "" && cur != nil && nx != nil && keyOf(*nx) != cur.key &&
			secs(nx.at)-secs(e.at) < secs(e.at)-secs(cur.at) {
			key = keyOf(*nx)
			person = key.kind == "person"
		}
		if newStep(cur, key, person, e) {
			cur = openStep(key, person, e)
			steps = append(steps, cur)
		}
		cur.add(e)
	}
	return steps
}

// newStep tells whether an event starts a new step.
func newStep(cur *filmStep, key stepKey, person bool, e filmEvent) bool {
	return cur == nil || (key.kind != "" && key != cur.key) || (key.kind == "" && cur.key.kind == "person") ||
		(person && secs(e.at)-secs(cur.at) > personGapS)
}

// openStep starts a step at an event.
func openStep(key stepKey, person bool, e filmEvent) *filmStep {
	s := &filmStep{key: key, from: e.at, at: e.at, kind: "source", tally: map[string]int{}, facts: map[string]bool{},
		runs: map[string]bool{}, why: map[string]bool{}}
	if key.kind == "" {
		s.key = stepKey{"auto", ""}
	}
	if person {
		s.kind = "person"
		if key.kind != "" {
			s.by = key.val
		}
	}
	return s
}

// add counts an event into its step.
func (s *filmStep) add(e filmEvent) {
	s.at = max(s.at, e.at)
	if e.what != "support" {
		s.tally[e.what]++
	}
	s.facts[e.fact] = true
	if strings.HasPrefix(e.why, "run ") {
		s.runs[e.why] = true
	}
	if e.who == "human" && e.why != "" {
		s.why[e.why] = true
	}
}

// steps cuts the knowledge axis into the moments worth stopping at.
func (f *film) steps(ctx context.Context, kept []*filmFact) ([]map[string]any, error) {
	ev, err := f.evidence(ctx, kept)
	if err != nil {
		return nil, err
	}
	docRows, err := f.docs.List(store.Live(ctx), documents.Query{})
	if err != nil {
		return nil, err
	}
	docs := map[string]store.Row{}
	for _, d := range docRows {
		docs[d.ID] = documentRow(d)
	}
	out := []map[string]any{}
	for _, s := range cutSteps(events(kept)) {
		if len(s.tally) > 0 {
			out = append(out, s.json(ev, docs))
		}
	}
	if len(out) > filmMaxSteps {
		out = foldSteps(out)
	}
	return out, nil
}

// evidence lists, per kept fact, when each source was recorded behind it.
func (f *film) evidence(ctx context.Context, kept []*filmFact) (map[string][]evidenceAt, error) {
	ids := map[string]bool{}
	for _, x := range kept {
		ids[x.id] = true
	}
	vs, err := f.k.Store().Range(ctx, store.Window{Kind: "evidence", Limit: filmMaxVersions})
	if err != nil {
		return nil, err
	}
	out := map[string][]evidenceAt{}
	for _, v := range vs {
		d := store.Map(v, "data")
		t, doc := basic.String(d["target_id"]), basic.String(d["doc_id"])
		if ids[t] && doc != "" {
			out[t] = append(out[t], evidenceAt{store.Str(v, "tx_from"), doc, store.Str(v, "reason")})
		}
	}
	for _, xs := range out {
		sort.Slice(xs, func(i, j int) bool {
			a, b := xs[i], xs[j]
			if a.at != b.at {
				return a.at < b.at
			}
			if a.doc != b.doc {
				return a.doc < b.doc
			}
			return a.run < b.run
		})
	}
	return out, nil
}

// sources lists the documents a step read: the evidence written by the same run, without a run by the same moment.
func (s *filmStep) sources(ev map[string][]evidenceAt) []string {
	var seen []string
	have := map[string]bool{}
	for _, fid := range basic.SortedKeys(s.facts) {
		for _, e := range ev[fid] {
			same := s.runs[e.run]
			if len(s.runs) == 0 {
				same = math.Abs(secs(e.at)-secs(s.at)) <= 2 && s.kind != "person"
			}
			if same && !have[e.doc] {
				have[e.doc] = true
				seen = append(seen, e.doc)
			}
		}
	}
	return seen
}

// plural is "" for one and "s" otherwise.
func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// json writes a step for the API.
func (s *filmStep) json(ev map[string][]evidenceAt, docs map[string]store.Row) map[string]any {
	seen := s.sources(ev)
	n := 0
	for _, v := range s.tally {
		n += v
	}
	src := []map[string]any{}
	for _, id := range seen[:min(6, len(seen))] {
		src = append(src, sourceJSON(id, docs))
	}
	var label string
	switch {
	case s.kind == "person":
		by := basic.String(s.by)
		if by == "" {
			by = "A person"
		}
		label = fmt.Sprintf("%s corrected %d fact%s", by, n, plural(n))
	case len(seen) == 1:
		label = "Read " + basic.Show(src[0]["title"])
	case len(seen) > 0:
		label = fmt.Sprintf("Read %d sources", len(seen))
	default:
		label = fmt.Sprintf("The agents revised %d fact%s", n, plural(n))
	}
	why := basic.SortedKeys(s.why)
	return map[string]any{"at": s.at, "from": s.from, "kind": s.kind, "by": s.by, "label": label, "sources": src,
		"n_sources": len(seen), "tally": s.tally, "why": why[:min(3, len(why))], "folded": 1}
}

// sourceJSON names one source of a step.
func sourceJSON(id string, docs map[string]store.Row) map[string]any {
	d, ok := docs[id]
	if !ok {
		return map[string]any{"id": id, "title": "a source deleted since", "date": nil, "gone": true}
	}
	title := firstOr(basic.OrNil(d["title"]), basic.OrNil(d["source_ref"]))
	if title == nil {
		title = "Untitled source"
	}
	return map[string]any{"id": id, "title": title, "date": store.Map(d, "meta")["date"], "gone": false}
}

// foldSteps folds neighbouring steps so the axis stays usable.
func foldSteps(steps []map[string]any) []map[string]any {
	k := (len(steps) + filmMaxSteps - 1) / filmMaxSteps
	var out []map[string]any
	for i := 0; i < len(steps); i += k {
		out = append(out, foldGroup(steps[i:min(len(steps), i+k)]))
	}
	return out
}

// foldGroup is one folded step.
func foldGroup(g []map[string]any) map[string]any {
	tally := map[string]int{}
	people := map[string]bool{}
	ns, allPeople := 0, true
	var src []map[string]any
	for _, x := range g {
		for a, b := range x["tally"].(map[string]int) {
			tally[a] += b
		}
		if by := basic.String(x["by"]); by != "" {
			people[by] = true
		}
		ns += x["n_sources"].(int)
		allPeople = allPeople && x["kind"] == "person"
		src = append(src, x["sources"].([]map[string]any)...)
	}
	ps := strings.Join(basic.SortedKeys(people), ", ")
	label := fmt.Sprintf("%d moments: %d source%s read", len(g), ns, plural(ns))
	if ps != "" {
		label += ", corrections by " + ps
	}
	kind := "source"
	if allPeople {
		kind = "person"
	}
	return map[string]any{"at": g[len(g)-1]["at"], "from": g[0]["from"], "kind": kind, "by": basic.OrNil(ps),
		"label": label, "sources": src[:min(6, len(src))], "n_sources": ns, "tally": tally, "why": []string{},
		"folded": len(g)}
}

// pairs are statements that answer each other: a denial of something asserted, and what the contradiction pass
// linked.
func (f *film) pairs(ctx context.Context, kept []*filmFact) ([]map[string]any, error) {
	ids := map[string]bool{}
	for _, x := range kept {
		ids[x.id] = true
	}
	out := []map[string]any{}
	have := map[[2]string]bool{}
	for _, d := range denials(kept) {
		out = append(out, map[string]any{"a": d[0], "b": d[1], "reason": "denial"})
		have[d] = true
	}
	links, err := f.k.Store().RawRows(ctx, knowledge.FactLinks, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		a, b := store.Str(l, "a_id"), store.Str(l, "b_id")
		if store.Str(l, "status") == "applied" && ids[a] && ids[b] && !have[[2]string{a, b}] {
			out = append(out, map[string]any{"a": a, "b": b, "reason": firstOr(basic.OrNil(l["reason"]), l["kind"])})
			have[[2]string{a, b}] = true
		}
	}
	return out, nil
}

// denials are the facts that deny another one, each with the fact it denies.
func denials(kept []*filmFact) [][2]string {
	byTriple := map[string][]*filmFact{}
	var order []string
	for _, x := range kept {
		end := any(x.o)
		if x.o == "" {
			end = x.value
		}
		key := fmt.Sprintf("%s\x00%s\x00%v", x.s, x.p, end)
		if _, ok := byTriple[key]; !ok {
			order = append(order, key)
		}
		byTriple[key] = append(byTriple[key], x)
	}
	var out [][2]string
	for _, key := range order {
		for _, neg := range byTriple[key] {
			for _, pos := range byTriple[key] {
				if neg.stance == "negated" && pos.stance == "asserted" {
					out = append(out, [2]string{neg.id, pos.id})
				}
			}
		}
	}
	return out
}

// json writes a fact with its versions for the API.
func (x *filmFact) json() map[string]any {
	vs := make([]map[string]any, 0, len(x.vs))
	for _, v := range x.vs {
		d := store.Map(v, "data")
		feats, _ := d["features"].(map[string]any)
		tmp, _ := feats["temporal"].(map[string]any)
		vs = append(vs, map[string]any{"vf": v["valid_from"], "vt": v["valid_to"], "tf": v["tx_from"],
			"tt": v["tx_to"], "state": d["status"], "who": v["author_kind"], "by": v["author"], "why": v["reason"],
			"locked": basic.Present(d["locked"]), "conf": d["confidence"], "phrase": tmp["phrase"]})
	}
	return map[string]any{"id": x.id, "s": x.s, "o": basic.OrNil(x.o), "p": x.p, "label": x.label, "one": x.one,
		"value": x.value, "stance": x.stance, "versions": vs}
}

// validExtent is the first and last day any kept fact's valid time names.
func validExtent(kept []*filmFact) map[string]any {
	lo, hi := "", ""
	for _, x := range kept {
		for _, v := range x.vs {
			for _, t := range []string{store.Str(v, "valid_from"), store.Str(v, "valid_to")} {
				if t != "" {
					lo, hi = documents.Earlier(lo, t), max(hi, t)
				}
			}
		}
	}
	day := func(s string) any {
		if s == "" {
			return nil
		}
		return s[:min(10, len(s))]
	}
	return map[string]any{"min": day(lo), "max": day(hi)}
}

// nodes writes the shown entities.
func (f *film) nodes(chosen []string, born map[string]string, focusID string) []map[string]any {
	out := make([]map[string]any, 0, len(chosen))
	for _, n := range chosen {
		e := f.ents[n]
		var cls any
		if c, ok := f.o.Classes[store.Str(e, "class_id")]; ok {
			cls = c.Label
		}
		var known any
		if b, ok := born[n]; ok {
			known = b
		}
		out = append(out, map[string]any{"id": n, "name": e["name"], "class_id": e["class_id"], "class": cls,
			"degree": f.degree[n], "known_from": known, "focus": n == focusID})
	}
	return out
}

// The plane of one property (the call GetPlane): every version of every fact that was ever a value of one property of
// one entity, with the quotes behind each. The two-axis chart draws it, and the changelog of a fact reads it as a list
// of what changed.

// planeLimit is how many versions one plane reads. Past it the answer says that it is cut.
const planeLimit = 20_000

// getPlane answers GetPlane. A fact that came from another entity or property, by a merge or
// a correction, brings the versions from before then, with "here" false.
func (g *API) getPlane(ctx context.Context, m *knowledgev1.GetPlaneRequest) (any, error) {
	l, lab, err := g.temporalReads(ctx)
	if err != nil {
		return nil, err
	}
	eid, pid := m.GetEntityId(), m.GetPropertyId()
	ids, vs, cut, err := planeVersions(ctx, l.stores[0], eid, pid)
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
	sources, err := g.planeSources(ctx, l.stores[0], ids)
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
		if id := basic.String(store.Map(v, "data")["doc_id"]); id != "" {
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
		if doc, ok := docs[basic.String(d["doc_id"])]; ok {
			title = doc.Title
		}
		out = append(out, map[string]any{"id": v["id"], "fact_id": d["target_id"], "doc_id": d["doc_id"],
			"doc_title": title, "quote": d["quote"], "speaker": d["speaker"], "start": d["start"], "end": d["end"],
			"tx_from": v["tx_from"], "tx_to": v["tx_to"], "reason": v["reason"]})
	}
	return out, nil
}

// The activity log, the learned rules and the version list of the workbench. The TBox log lives in the registry and the
// ABox log in knowledge, so the history merges the two by time, newest first.

// histQuery filters the history.
type histQuery struct {
	layer      string
	humansOnly bool
	before     *logPlace
	limit      int
}

// logPlace is a place in the two logs read as one. Each log numbers its own rows, so a number alone names no place.
type logPlace struct {
	at, layer string
	seq       int64
}

// placeOf is the place of a log row.
func placeOf(r store.Row) logPlace {
	return logPlace{at: store.Str(r, "created_at"), layer: store.Str(r, "layer"), seq: store.Int(r, "seq")}
}

// row is a row at the place, for logBefore.
func (p logPlace) row() store.Row {
	return store.Row{"created_at": p.at, "layer": p.layer, "seq": p.seq}
}

// inLayer marks the rows of a log: tbox for that of the ontology, abox for that of the facts.
func inLayer(layer string, rows []store.Row) []store.Row {
	for _, r := range rows {
		r["layer"] = layer
	}
	return rows
}

// String writes the place as next_before gives it.
func (p logPlace) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(p.at + "|" + p.layer + "|" + strconv.FormatInt(p.seq, 10)))
}

// readPlace reads a next_before, nil when there is none.
func readPlace(v string) (*logPlace, error) {
	if v == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	parts := strings.Split(string(raw), "|")
	if err == nil && len(parts) == 3 {
		var seq int64
		if seq, err = strconv.ParseInt(parts[2], 10, 64); err == nil {
			_, err = bitemporal.Canon(parts[0])
		}
		if err == nil {
			return &logPlace{at: parts[0], layer: parts[1], seq: seq}, nil
		}
	}
	return nil, fault.Invalid("before must be the next_before of an earlier page")
}

// histGroup is one folded run of log entries.
type histGroup struct {
	key     string
	out     map[string]any
	kinds   *counter
	entries []map[string]any
}

// listHistory answers ListHistory.
func (g *API) listHistory(ctx context.Context, m *workbenchv1.ListHistoryRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	before, err := readPlace(m.GetBefore())
	if err != nil {
		return nil, err
	}
	limit := cmp.Or(int(m.GetLimit()), 60)
	return w.history(histQuery{layer: m.GetLayer(), humansOnly: m.GetHumansOnly(), before: before,
		limit: min(limit, 200)})
}

// logRows reads both op logs from a place on, newest first. It is logBefore the other way round, so every row has one
// place.
func (w *wb) logRows(q histQuery) ([]store.Row, error) {
	var where []expr.Expr
	if q.humansOnly {
		where = append(where, expr.Eq("author_kind", "human"))
	}
	if q.before != nil {
		where = append(where, expr.Le("created_at", q.before.at))
	}
	var out []store.Row
	if q.layer != "abox" {
		t, err := w.regRows(registry.OpLog, expr.And(where...))
		if err != nil {
			return nil, err
		}
		out = append(out, inLayer("tbox", t)...)
	}
	if q.layer != "tbox" {
		a, err := w.rows(knowledge.Oplog, expr.And(where...))
		if err != nil {
			return nil, err
		}
		out = append(out, inLayer("abox", a)...)
	}
	sort.Slice(out, func(i, j int) bool { return logBefore(out[j], out[i]) })
	if q.before != nil {
		from := q.before.row()
		out = out[sort.Search(len(out), func(i int) bool { return logBefore(out[i], from) }):]
	}
	return out, nil
}

// history is the op log with consecutive entries of one change set or one agent run folded together.
func (w *wb) history(q histQuery) (map[string]any, error) {
	rows, err := w.logRows(q)
	if err != nil {
		return nil, err
	}
	sets, err := w.regRows(registry.ChangeSets, nil)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.Row{}
	for _, cs := range sets {
		byID[store.Str(cs, "id")] = cs
	}
	groups, shown := w.fold(page(rows, 0, maxLogRows), byID, q.limit)
	if err := w.factTexts(groups); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		g.out["count"], g.out["kinds"], g.out["entries"] = len(g.entries), g.kinds.dict(), g.entries
		n := 0
		for _, v := range g.kinds.n {
			n += v
		}
		g.out["count"] = n
		items = append(items, g.out)
	}
	var next any
	if shown > 0 && shown < len(rows) {
		next = placeOf(rows[shown-1]).String()
	}
	return map[string]any{"items": items, "next_before": next}, nil
}

// maxLogRows is how many log rows one page folds at most.
const maxLogRows = 2000

// fold groups log rows into at most limit groups and tells how many of the rows are in them.
func (w *wb) fold(rows []store.Row, sets map[string]store.Row, limit int) ([]*histGroup, int) {
	var groups []*histGroup
	for i, r := range rows {
		key := groupKey(r)
		var g *histGroup
		if len(groups) > 0 && groups[len(groups)-1].key == key {
			g = groups[len(groups)-1]
		} else {
			if len(groups) >= limit {
				return groups, i
			}
			g = newGroup(r, key, sets)
			groups = append(groups, g)
		}
		op := store.Map(r, "op")
		g.kinds.add(basic.String(op["op"]))
		if len(g.entries) < 60 {
			g.entries = append(g.entries, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label),
				"op": op["op"], "target": firstOf(op, "target", "id", "source"), "author_kind": r["author_kind"]})
		}
	}
	return groups, len(rows)
}

// groupKey is what folds consecutive entries together.
func groupKey(r store.Row) string {
	k := store.Str(r, "changeset_id")
	switch {
	case k != "":
	case store.Str(r, "author_kind") != "human":
		k = "agents|" + store.Str(r, "author") + "|" + string(page([]rune(store.Str(r, "created_at")), 0, 16))
	default:
		k = "seq" + basic.Show(r["seq"])
	}
	return store.Str(r, "layer") + "|" + k
}

// newGroup starts a group at a row.
func newGroup(r store.Row, key string, sets map[string]store.Row) *histGroup {
	var cs any
	if c, ok := sets[store.Str(r, "changeset_id")]; ok {
		m := map[string]any{}
		for _, k := range []string{"status", "kind", "rationale", "base_version", "version_after"} {
			m[k] = c[k]
		}
		cs = m
	}
	var version any
	if v := store.Str(r, "version"); v != "" {
		version = v
	}
	return &histGroup{key: key, kinds: &counter{}, out: map[string]any{"seq": r["seq"], "layer": r["layer"],
		"author": r["author"], "author_kind": r["author_kind"], "at": r["created_at"], "version": version,
		"changeset_id": r["changeset_id"], "changeset": cs}}
}

// factOps are the op kinds whose entries name the fact they are about.
var factOps = map[string]bool{"assert": true, "approve": true, "retract": true, "supersede": true}

// factTexts adds the fact to the entries of people's and small groups about facts.
func (w *wb) factTexts(groups []*histGroup) error {
	entries, ids := factEntries(groups)
	if len(entries) == 0 {
		return nil
	}
	return w.addFactTexts(entries, ids)
}

// factEntries are the entries about facts of people's and small groups, and the facts they name.
func factEntries(groups []*histGroup) ([]map[string]any, map[string]bool) {
	var entries []map[string]any
	ids := map[string]bool{}
	for _, g := range groups {
		total := 0
		for _, n := range g.kinds.n {
			total += n
		}
		if g.out["author_kind"] != "human" && total > 4 {
			continue
		}
		for _, e := range g.entries {
			if t := basic.String(e["target"]); factOps[basic.String(e["op"])] && t != "" {
				entries = append(entries, e)
				ids[t] = true
			}
		}
	}
	return entries, ids
}

// addFactTexts appends the subject, property and object of its fact to each entry.
func (w *wb) addFactTexts(entries []map[string]any, ids map[string]bool) error {
	rows, err := w.factRows(basic.SortedKeys(ids))
	if err != nil {
		return err
	}
	facts := make(map[string]knowledge.FactView, len(rows))
	for _, a := range rows {
		facts[store.Str(a, "id")] = w.c.Fact(a)
	}
	for _, e := range entries {
		f, ok := facts[basic.String(e["target"])]
		if !ok || f.Subject == nil {
			continue
		}
		e["text"] = fmt.Sprintf("%s: %s, %s, %s", basic.String(e["text"]), f.Subject.Name, f.Property.Label,
			basic.Show(f.Says()))
		e["entity"] = f.Subject.ID
	}
	return nil
}

// ruleTexts word each rule kind.
var ruleTexts = map[string]string{
	"forbid_type":      "Never propose a class called “{label}”",
	"forbid_property":  "Never propose a property called “{label}”",
	"forbid_entity":    "Do not create an entity called “{name}”",
	"force_parent":     "“{child}” is always a kind of “{parent}”",
	"cannot_merge":     "“{a}” and “{b}” are two different things in the ontology",
	"must_link":        "The name “{name}” always means “{@entity_id}”",
	"cannot_link":      "“{a}” is never the same thing as “{@b}”",
	"block_fact":       "Do not record again: {@subject}, {@property}, {@object}",
	"type_example":     "“{name}” is a {@class}",
	"predicate_status": "Under “{@property}”, the wording “{predicate}” means {status}",
	"fact_example":     "Example for “{@property}” ({verdict}): “{quote}”",
}

// listRules answers ListRules: what the service learned from people, newest first.
func (g *API) listRules(ctx context.Context, _ *reviewv1.ListRulesRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.reviewRows(review.Rules, expr.Eq("active", true), expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range slices.Backward(rows) {

		out = append(out, map[string]any{"id": r["id"], "kind": r["kind"], "text": w.ruleText(r), "by": r["created_by"],
			"at": r["created_at"]})
	}
	return out, nil
}

// ruleText is one rule as a sentence.
func (w *wb) ruleText(r store.Row) string {
	p, k := store.Map(r, "payload"), store.Str(r, "kind")
	if tpl, ok := ruleTexts[k]; ok {
		return fillRule(tpl, p, w.label)
	}
	if k == "rejected_op" {
		return "Do not propose again: " + strings.ReplaceAll(basic.Show(firstOr(p["signature"], "")), "|", ", ")
	}
	return strings.ReplaceAll(k, "_", " ") + ": " + payloadText(p)
}

// firstOr is v, else def when v is nil.
func firstOr(v, def any) any {
	if v == nil {
		return def
	}
	return v
}

// fillRule writes a rule template: {x} is a field, {@x} the label of a field.
func fillRule(tpl string, p map[string]any, lab labeler) string {
	return placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		s := placeholder.FindStringSubmatch(m)
		if s[1] == "@" {
			return lab(p[s[2]])
		}
		return basic.Show(p[s[2]])
	})
}

// payloadText writes a payload as its fields, by name.
func payloadText(p map[string]any) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, "'"+k+"': "+basic.Literal(p[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// listOntologyVersions answers ListVersions: every version with its change set, newest first.
func (g *API) listOntologyVersions(ctx context.Context, _ *registryv1.ListVersionsRequest) (any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := reg.Versions(ctx)
	if err != nil {
		return nil, err
	}
	sets, err := reg.St.Rows(ctx, registry.ChangeSets, store.Query{})
	if err != nil {
		return nil, err
	}
	byID := map[string]store.Row{}
	for _, cs := range sets {
		byID[store.Str(cs, "id")] = cs
	}
	out := make([]map[string]any, 0, len(vs))
	prev := "0.0.0"
	for _, v := range vs {
		m := map[string]any{"version": v.Version, "changeset_id": basic.OrNil(v.ChangesetID), "created_at": v.CreatedAt,
			"ops": v.Ops, "previous": prev, "author": nil, "kind": nil, "status": nil, "rationale": nil,
			"method": nil}
		if cs, ok := byID[v.ChangesetID]; ok {
			for _, k := range []string{"author", "kind", "status", "rationale"} {
				m[k] = cs[k]
			}
			m["method"] = methodOf(cs)
		}
		prev = v.Version
		out = append([]map[string]any{m}, out...)
	}
	return out, nil
}
