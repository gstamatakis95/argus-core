// The calls about the ontology: classes and properties with what uses them, versions, merging two into one, the drafts
// of a schema, how it is found, the overview, and the lists that leave as files.

package rest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	reviewv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	workbenchv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/workbench/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// OntologyView is the ontology with a review tag on every class and property (ontology_view).
func (g *API) OntologyView(ctx context.Context, version string) (map[string]any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	tags, err := r.Tags(ctx)
	if err != nil {
		return nil, err
	}
	d := basic.Object(o.ToDict())
	for _, k := range []string{"classes", "properties"} {
		for _, el := range d[k].([]any) {
			m := el.(map[string]any)
			m["review"] = reviewOf(basic.String(m["id"]), basic.String(m["origin"]), tags)
		}
	}
	return d, nil
}

// reviewOf is an element's tag, else REVIEWED for what people or the seed made.
func reviewOf(id, origin string, tags map[string]string) string {
	if t := tags[id]; t != "" {
		return t
	}
	if origin == "human" || origin == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// getDocument answers GetDocument.
func (g *API) getDocument(ctx context.Context, m *registryv1.GetDocumentRequest) (any, error) {
	return g.OntologyView(ctx, m.GetVersion())
}

// export answers GET /ontology/export.
func (g *API) export(c *call) (any, error) {
	format, version := c.q("format", "owl"), c.q("version", "")
	out, err := g.exported(c, format, version)
	if err == nil {
		attach(c, registry.Formats[format].Filename, version)
	}
	return out, err
}

// attach makes the answer a file to download. One of an older version has the version in its name.
func attach(c *call, name, version string) {
	if base, rest, ok := strings.Cut(name, "."); ok && version != "" {
		name = base + "-" + version + "." + rest
	}
	c.w.Header().Set("content-disposition", `attachment; filename="`+name+`"`)
}

// exported writes an ontology version (the latest when empty) in a format.
func (g *API) exported(c *call, format, version string) (*Raw, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, version)
	if err != nil {
		return nil, err
	}
	text, err := registry.Export(c.ctx, o, format, registry.ExportOptions{
		Review: c.qbool("review", true), Point: store.ViewOf(c.ctx),
		Store: true, Extras: g.d.Registry.Extras})
	if refused := (registry.ErrFormat{}); errors.As(err, &refused) {
		return nil, status(http.StatusBadRequest, "%s", refused.Error())
	}
	if err != nil {
		return nil, err
	}
	return &Raw{Media: registry.Formats[format].MediaType, Body: text}, nil
}

// editOntology answers EditOntology.
func (g *API) editOntology(ctx context.Context, m *registryv1.EditOntologyRequest) (any, error) {
	if len(m.GetOps()) == 0 {
		return nil, fault.Invalid("ops is required")
	}
	return g.humanOps(ctx, objects(m.GetOps()), m.GetReviewer(), m.GetRationale())
}

// humanOps applies direct human edits at once, with what they move in the knowledge graph.
func (g *API) humanOps(ctx context.Context, ops []registry.Op, reviewer, rationale string) (*review.Edited, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return r.HumanOps(ctx, ops, reviewer, rationale)
}

// pinElement answers PinElement.
func (g *API) pinElement(ctx context.Context, m *registryv1.PinElementRequest) (any, error) {
	return g.humanOps(ctx, []registry.Op{{"op": "lock", "target": m.GetTarget()}}, m.GetReviewer(), "pin")
}

// checkOntology answers CheckOntology.
func (g *API) checkOntology(ctx context.Context, reg *registry.Store, m *registryv1.CheckOntologyRequest) (any, error) {
	v, err := reg.Validate(ctx, g.d.Registry.ABox, (m.Shacl == nil || m.GetShacl()))
	if err != nil {
		return nil, err
	}
	if v.Violations == nil {
		v.Violations = []registry.Violation{}
	}
	if v.Counts == nil {
		v.Counts = map[string]int{}
	}
	return v, nil
}

// withScope adds the tenant and namespace columns of a row.
func withScope(ctx context.Context, r store.Row) store.Row {
	s := scope.Of(ctx)
	r["tenant"], r["namespace"] = s.Tenant, s.Namespace
	return r
}

// revertChange answers RevertChange. What the change had moved goes back with it. All of it is refused when a
// fact or an entity still needs a class or property that would go, unless force is set.
func (g *API) revertChange(ctx context.Context, m *registryv1.RevertChangeRequest) (any, error) {
	res, back, err := g.d.RevertChangeSet(ctx, m.GetId(), m.GetReviewer(), m.GetForce())
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return nil, fault.Conflict("%s. Move or remove that first. With force it is left behind",
			later.Error())
	}
	if err != nil {
		return nil, err
	}
	if res.ChangesetID == "" {
		conflicts := make([]map[string]any, 0, len(res.Conflicts))
		for _, r := range res.Conflicts {
			conflicts = append(conflicts, map[string]any{"seq": r["seq"], "op": r["op"]})
		}
		return map[string]any{"reverted": false, "conflicts": conflicts}, nil
	}
	return map[string]any{"reverted": true, "changeset_id": res.ChangesetID, "version": res.Version,
		"failed": len(res.Failed), "migration": back}, nil
}

// What no screen calls but scripts do: syncing a source, the review queue as rows, refitting the calibrator, adding a
// rule, the metrics and the operation log.

// syncSources answers SyncSources: a folder of the server that the operator opened, or a Confluence space, read
// now. It names the documents, and the files that could not be read.
func (g *API) syncSources(ctx context.Context, src *ingest.Ingest, m *knowledgev1.SyncSourcesRequest) (any, error) {
	var ids []string
	var err error
	failed := []string{}
	switch {
	case cmp.Or(m.GetKind(), "directory") == "directory" && m.GetPath() != "":
		ids, failed, err = src.SyncDirectory(ctx, m.GetPath())
	case m.GetKind() == "confluence" && m.GetBaseUrl() != "" && m.GetEmail() != "" && m.GetApiToken() != "" &&
		m.GetSpaceId() != "":
		ids, err = src.SyncConfluence(ctx, ingest.Confluence{BaseURL: m.GetBaseUrl(), Email: m.GetEmail(),
			APIToken: m.GetApiToken(), SpaceID: m.GetSpaceId()}, m.GetSince())
	default:
		return nil, fault.Invalid("directory needs path. confluence needs base_url, email, api_token, space_id")
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"documents": ids, "failed": failed}, nil
}

// listItems answers ListItems: the queue as rows, the most pressing first, each with what it is about.
func (g *API) listItems(ctx context.Context, m *reviewv1.ListItemsRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 100)
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	if err := w.r.Reopen(w.ctx); err != nil {
		return nil, err
	}
	where := review.InState(cmp.Or(m.GetStatus(), review.StateOpen))
	if k := m.GetKind(); k != "" {
		where = expr.And(where, expr.Eq("kind", k))
	}
	rows, err := w.reviewRows(review.Items, where, expr.Desc("priority"))
	if err != nil {
		return nil, err
	}
	rows = page(rows, 0, max(limit, 0))
	about, err := w.factsAbout(rows)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		it := review.Shown(row)
		rows[i] = it
		if err := w.describeRow(it, about[store.Str(it, "target_id")]); err != nil {
			return nil, err
		}
	}
	return scopedRows(ctx, rows), nil
}

// factsAbout are the facts that some review items are about, with their evidence, by id. They are read at once for all.
func (w *wb) factsAbout(items []store.Row) (map[string]store.Row, error) {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = store.Str(it, "target_id")
	}
	facts, err := w.factRows(slices.Compact(slices.Sorted(slices.Values(ids))))
	if err != nil {
		return nil, err
	}
	facts, err = w.factsWithEvidence(facts)
	out := make(map[string]store.Row, len(facts))
	for _, a := range facts {
		out[store.Str(a, "id")] = a
	}
	return out, err
}

// describeRow adds to a review item row the fact, the entity or the pair it is about.
func (w *wb) describeRow(it, fact store.Row) error {
	kind, target := store.Str(it, "kind"), store.Str(it, "target_id")
	payload := store.Map(it, "payload")
	switch kind {
	case "retype":
		it["entity"], it["suggested_class"] = nil, w.className(basic.String(payload["suggested"]))
		if e := w.c.Resolve(target); e != nil {
			it["entity"] = map[string]any{"name": e["name"], "class": w.className(store.Str(e, "class_id"))}
		}
	case "lock_conflict", "planned_conflict":
	case "duplicate":
		it["detail"] = w.duplicatePair(payload)
	case "contradiction":
		pair, err := w.contradictionPair(payload)
		if err != nil {
			return err
		}
		it["detail"] = pair
		w.describeFact(it, fact)
	default:
		w.describeFact(it, fact)
	}
	return nil
}

// describeFact adds the fact of a review item with its first three pieces of evidence, when there is one.
func (w *wb) describeFact(it, a store.Row) {
	if a == nil {
		return
	}
	var prop any
	if p, ok := w.o.Properties[store.Str(a, "property_id")]; ok {
		prop = p.Label
	}
	obj := w.entName(a["object_id"])
	if obj == nil {
		obj = a["value_norm"]
	}
	it["fact"] = map[string]any{"subject": w.entName(a["subject_id"]), "property": prop, "object": obj,
		"assertion_status": a["assertion_status"], "state": a["status"],
		"evidence": page(a["evidence"].([]store.Row), 0, 3)}
}

// calibrate answers Calibrate: the confidence calibrator refitted on the verdicts so far.
func (g *API) calibrate(ctx context.Context, r *review.Review, _ *reviewv1.CalibrateRequest) (any, error) {
	out, err := r.Calibrate(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"fitted": out["fitted"], "weights": out["weights"]}, nil
}

// addRule answers AddRule (201).
func (g *API) addRule(ctx context.Context, m *reviewv1.AddRuleRequest) (any, error) {
	if m.GetKind() == "" || m.GetPayload().AsMap() == nil {
		return nil, fault.Invalid("kind and payload are required")
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	id, err := r.AddRule(ctx, m.GetKind(), m.GetPayload().AsMap(), m.GetReviewer(), "api")
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

// getMetrics answers GetMetrics: counts, review states, what review cost, and model use.
func (g *API) getMetrics(ctx context.Context, _ *workbenchv1.GetMetricsRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	facts, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return nil, err
	}
	by, tags := &counter{}, &counter{}
	for _, a := range facts {
		by.add(store.Str(a, "status"))
		if store.Str(a, "status") != "retracted" {
			tags.add(w.tagOf(a))
		}
	}
	counts, err := w.counts(by)
	if err != nil {
		return nil, err
	}
	rv, err := w.reviewCounts()
	if err != nil {
		return nil, err
	}
	rv["facts"] = tags.dict()
	schema, err := w.schemaReview()
	if err != nil {
		return nil, err
	}
	reviewed, err := w.factReview()
	if err != nil {
		return nil, err
	}
	use, err := g.d.LLM.Ledger.Totals(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ontology_version": w.o.VersionString(), "counts": counts, "review_status": rv,
		"schema_review": schema, "fact_review": reviewed, "usage": map[string]any{"calls": use.Calls,
			"input_tokens": use.InputTokens, "output_tokens": use.OutputTokens, "cost_usd": use.CostUSD}}, nil
}

// verdicts sums the cost of decided rows and counts the ones accepted unchanged.
func verdicts(rows []store.Row, edited func(store.Row) int) (cost, accepted int) {
	for _, r := range rows {
		switch store.Str(r, "status") {
		case "accepted":
			accepted++
		case "rejected":
			cost += review.CorrectionCost["delete"]
		case "edited":
			cost += edited(r)
		}
	}
	return cost, accepted
}

// per is a cost per so many rows, nil when there are none.
func per(scale, cost, n int) any {
	if n == 0 {
		return nil
	}
	return round2(float64(scale*cost) / float64(n))
}

// schemaReview is what people changed of the schema operations agents proposed.
func (w *wb) schemaReview() (map[string]any, error) {
	sets, err := w.regRows(registry.ChangeSets, expr.Eq("kind", "discovery"))
	if err != nil {
		return nil, err
	}
	agent := map[string]bool{}
	for _, s := range sets {
		agent[store.Str(s, "id")] = true
	}
	rows, err := w.regRows(registry.ChangeOps, expr.In("status", "accepted", "edited", "rejected"))
	if err != nil {
		return nil, err
	}
	var ops []store.Row
	for _, r := range rows {
		if agent[store.Str(r, "changeset_id")] {
			ops = append(ops, r)
		}
	}
	cost, accepted := verdicts(ops, func(r store.Row) int {
		if n, ok := review.CorrectionCost[store.Str(r, "reason")]; ok {
			return n
		}
		return 1
	})
	return map[string]any{"decided_ops": len(ops), "accepted_unchanged": accepted,
		"wec_per_10_ops": per(10, cost, len(ops))}, nil
}

// factReview is what people changed of the facts they reviewed.
func (w *wb) factReview() (map[string]any, error) {
	rows, err := w.reviewRows(review.Items, expr.And(expr.In("status", "accepted", "rejected", "edited"),
		expr.In("kind", "assertion", "audit", "conflict", "violation")))
	if err != nil {
		return nil, err
	}
	cost, accepted := verdicts(rows, func(store.Row) int { return review.CorrectionCost["rename"] })
	return map[string]any{"decided_items": len(rows), "accepted_unchanged": accepted,
		"wec_at_100_reviewed": per(100, cost, len(rows))}, nil
}

// listLog answers ListLog: the operation log, oldest first. Each domain numbers its own log, so seq here is the
// position in the log merged by time, which is what after continues from, layer_seq is the domain's own number.
func (g *API) listLog(ctx context.Context, m *workbenchv1.ListLogRequest) (any, error) {
	after := int(m.GetAfter())
	limit := cmp.Or(int(m.GetLimit()), 200)
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := w.regRows(registry.OpLog, nil)
	if err != nil {
		return nil, err
	}
	abox, err := w.rows(knowledge.Oplog, nil)
	if err != nil {
		return nil, err
	}
	rows = append(inLayer("tbox", rows), inLayer("abox", abox)...)
	sort.SliceStable(rows, func(i, j int) bool { return logBefore(rows[i], rows[j]) })
	for i, r := range rows {
		r["layer_seq"], r["seq"] = r["seq"], i+1
	}
	return scopedRows(ctx, page(rows, max(after, 0), max(limit, 0))), nil
}

// logBefore orders log rows by time, then by layer and the layer's own number.
func logBefore(a, b store.Row) bool {
	if x, y := store.Str(a, "created_at"), store.Str(b, "created_at"); x != y {
		return x < y
	}
	if x, y := store.Str(a, "layer"), store.Str(b, "layer"); x != y {
		return x > y
	}
	return store.Int(a, "seq") < store.Int(b, "seq")
}

// The workbench overview, the ontology map and one element's page: counts across every domain, the ontology with
// instance and fact counts, and a class or property with its history, evidence, members or facts.

// getOverview answers GetOverview.
func (g *API) getOverview(ctx context.Context, w *wb, _ *workbenchv1.GetOverviewRequest) (any, error) {
	m, err := w.metrics()
	if err != nil {
		return nil, err
	}
	suggested, err := w.r.OpenSuggestions(ctx)
	if err != nil {
		return nil, err
	}
	items, err := w.reviewRows(review.Items, review.InState(review.StateOpen))
	if err != nil {
		return nil, err
	}
	open := &counter{}
	for _, i := range items {
		open.add(store.Str(i, "kind"))
	}
	sets, err := w.regRows(registry.ChangeSets, expr.In("status", "applied", "partially_reviewed", "proposed"),
		expr.Desc("created_at"))
	if err != nil {
		return nil, err
	}
	recent, err := w.history(histQuery{humansOnly: true, limit: 8})
	if err != nil {
		return nil, err
	}
	runs, err := w.in.UploadRows(ctx, 4)
	if err != nil {
		return nil, err
	}
	waiting := pickAll(page(sets, 0, 5), "id", "status", "kind", "author", "version_after", "rationale", "created_at")
	mode, _ := review.Mode(ctx)
	return map[string]any{"ontology_version": w.o.VersionString(), "backend": backendName(ctx),
		"counts": m["counts"], "review": m["review"], "open_items": open.dict(),
		"suggestions":          suggested,
		"changesets_to_review": waiting, "review_mode": modeName(mode), "recent": recent["items"],
		"runs": pickAll(runs, "id", "kind", "status", "started_at", "finished_at")}, nil
}

// modeName names the review mode.
func modeName(gated bool) string {
	if gated {
		return "gated"
	}
	return "incremental"
}

// pickAll keeps some fields of every row.
func pickAll(rows []store.Row, keys ...string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		m := map[string]any{}
		for _, k := range keys {
			m[k] = r[k]
		}
		out = append(out, m)
	}
	return out
}

// metrics are the counts of the overview (service.metrics, the parts the workbench shows).
func (w *wb) metrics() (map[string]any, error) {
	facts, err := w.rows(knowledge.Assertions, nil)
	if err != nil {
		return nil, err
	}
	by, live, all := &counter{}, &counter{}, &counter{}
	for _, a := range facts {
		st := store.Str(a, "status")
		by.add(st)
		if liveStates[st] || st == "rejected" {
			live.add(w.tagOf(a))
		}
		if st != "retracted" {
			all.add(w.tagOf(a))
		}
	}
	counts, err := w.counts(by)
	if err != nil {
		return nil, err
	}
	rv, err := w.reviewCounts()
	if err != nil {
		return nil, err
	}
	rv["facts"] = live.dict()
	return map[string]any{"counts": counts, "review": rv}, nil
}

// counts are the row counts of the overview.
func (w *wb) counts(byStatus *counter) (map[string]any, error) {
	docs, err := w.g.d.Docs.Count(w.ctx, documents.Query{})
	if err != nil {
		return nil, err
	}
	n := 0
	for _, e := range w.c.Entities {
		if store.Str(e, "status") == "active" {
			n++
		}
	}
	open, err := w.r.Store().Count(w.ctx, review.Items, review.InState(review.StateOpen))
	if err != nil {
		return nil, err
	}
	proposed, err := w.reg.St.Count(w.ctx, registry.ChangeSets, expr.Eq("status", "proposed"))
	if err != nil {
		return nil, err
	}
	applied, err := w.reg.St.Count(w.ctx, registry.ChangeSets, expr.In("status", "applied", "partially_reviewed"))
	if err != nil {
		return nil, err
	}
	rules, err := w.r.ActiveRules(w.ctx, "")
	if err != nil {
		return nil, err
	}
	return map[string]any{"documents": docs, "entities": n, "assertions": byStatus.dict(),
		"open_review_items": open, "proposed_changesets": proposed, "unreviewed_applied_changesets": applied,
		"rules": len(rules)}, nil
}

// reviewCounts are the tags of entities, classes and properties (review_counts).
func (w *wb) reviewCounts() (map[string]any, error) {
	ents := &counter{}
	for _, e := range w.c.Entities {
		if store.Str(e, "status") != "merged" {
			ents.add(w.tagOf(e))
		}
	}
	view, err := w.g.OntologyView(w.ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]any{"entities": ents.dict()}
	for _, k := range []string{"classes", "properties"} {
		c := &counter{}
		for _, el := range view[k].([]any) {
			c.add(basic.String(el.(map[string]any)["review"]))
		}
		out[k] = c.dict()
	}
	return out, nil
}

// getOntologyGraph answers GetGraph.
func (g *API) getOntologyGraph(ctx context.Context, w *wb, m *registryv1.GetGraphRequest) (any, error) {
	d, err := g.OntologyView(ctx, m.GetVersion())
	if err != nil {
		return nil, err
	}
	inst, facts := map[string]int{}, map[string]int{}
	for _, e := range w.c.Entities {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		facts[store.Str(a, "property_id")]++
	}
	labels := map[string]string{}
	for _, el := range d["classes"].([]any) {
		m := el.(map[string]any)
		m["instances"] = inst[basic.String(m["id"])]
		labels[basic.String(m["id"])] = basic.String(m["label"])
	}
	for _, el := range d["properties"].([]any) {
		m := el.(map[string]any)
		m["facts"] = facts[basic.String(m["id"])]
		m["domain_label"] = labels[basic.String(m["domain"])]
		m["range_label"] = m["range"]
		if m["kind"] == "object" {
			if l, ok := labels[basic.String(m["range"])]; ok {
				m["range_label"] = l
			}
		}
	}
	d["latest"] = w.o.VersionString()
	return d, nil
}

// getPage answers GetPage.
func (g *API) getPage(ctx context.Context, w *wb, m *registryv1.GetPageRequest) (any, error) {
	eid := m.GetId()
	el := w.o.Get(eid)
	if el == nil {
		return nil, notFoundErr(eid)
	}
	view, err := w.elementView(eid)
	if err != nil {
		return nil, err
	}
	hist, err := w.elementHistory(eid)
	if err != nil {
		return nil, err
	}
	evidence, err := w.elementEvidence(eid, view)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"element": view, "history": page(hist, 0, 30), "evidence": evidence}
	if cl, ok := el.(*registry.ClassDef); ok {
		return out, w.classPage(cl, out)
	}
	return out, w.propertyPage(eid, view, out)
}

// notFoundErr is the 404 of a missing id.
func notFoundErr(id string) error {
	return fault.NotFound("not found: %s", basic.Literal(id))
}

// elementView is the element as the ontology view shows it.
func (w *wb) elementView(eid string) (map[string]any, error) {
	d, err := w.g.OntologyView(w.ctx, "")
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"classes", "properties"} {
		for _, el := range d[k].([]any) {
			if m := el.(map[string]any); m["id"] == eid {
				return m, nil
			}
		}
	}
	return nil, notFoundErr(eid)
}

// elementHistory is the TBox log entries about an element, newest first.
func (w *wb) elementHistory(eid string) ([]map[string]any, error) {
	rows, err := w.regRows(registry.OpLog, nil, expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		op := store.Map(r, "op")
		if !touches(op, eid, "id", "target", "source", "a", "b") {
			continue
		}
		out = append(out, map[string]any{"seq": r["seq"], "text": describeOp(op, w.label), "author": r["author"],
			"author_kind": r["author_kind"], "version": r["version"], "at": r["created_at"],
			"changeset_id": r["changeset_id"]})
	}
	return out, nil
}

// touches says whether one of an op's fields names id.
func touches(op map[string]any, id string, keys ...string) bool {
	for _, k := range keys {
		if s, ok := op[k].(string); ok && s == id {
			return true
		}
	}
	return false
}

// elementEvidence is the evidence of the op that proposed an element. It also sets the view's proposal.
func (w *wb) elementEvidence(eid string, view map[string]any) ([]any, error) {
	ops, err := w.regRows(registry.ChangeOps, nil, expr.Asc("changeset_id"), expr.Asc("idx"))
	if err != nil {
		return nil, err
	}
	for _, co := range ops {
		op := store.Map(co, "op")
		if op["id"] != eid || (op["op"] != "add_class" && op["op"] != "add_property") {
			continue
		}
		docs, err := w.docs()
		if err != nil {
			return nil, err
		}
		view["proposal"] = map[string]any{"confidence": co["confidence"], "support": co["support"],
			"changeset_id": co["changeset_id"], "op_id": co["id"], "status": co["status"]}
		return withTitles(co["evidence"], docs, 6), nil
	}
	return []any{}, nil
}

// withTitles copies up to n evidence entries, each with its document's title.
func withTitles(v any, docs map[string]store.Row, n int) []any {
	list, _ := v.([]any)
	out := []any{}
	for _, e := range page(list, 0, n) {
		m := map[string]any{}
		maps.Copy(m, e.(map[string]any))
		m["doc_title"] = ""
		if d, ok := docs[basic.String(m["doc_id"])]; ok {
			m["doc_title"] = d["title"]
		}
		out = append(out, m)
	}
	return out
}

// classPage adds a class's line, children, properties and members.
func (w *wb) classPage(cl *registry.ClassDef, out map[string]any) error {
	eid := cl.ID
	line := append([]string{eid}, w.o.Ancestors(eid)...)
	var props []map[string]any
	for _, p := range w.o.ActiveProperties("") {
		inLine := slices.Contains(line, p.Domain)
		rangeIn := p.Kind == "object" && slices.Contains(line, p.Range)
		if !inLine && !rangeIn {
			continue
		}
		props = append(props, w.classProperty(p, eid, inLine, rangeIn))
	}
	ids := append([]string{eid}, w.o.Descendants(eid)...)
	var members []store.Row
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && slices.Contains(ids, store.Str(e, "class_id")) {
			members = append(members, e)
		}
	}
	sort.SliceStable(members, func(i, j int) bool {
		a, b := store.Str(members[i], "name"), store.Str(members[j], "name")
		return a < b || (a == b && store.Str(members[i], "id") < store.Str(members[j], "id"))
	})
	var inst []map[string]any
	for _, e := range page(members, 0, 24) {
		inst = append(inst, map[string]any{"id": e["id"], "name": e["name"], "review": w.tagOf(e)})
	}
	path := w.classPath(eid)
	children := []map[string]any{}
	for _, ch := range w.o.Children(eid) {
		children = append(children, map[string]any{"id": ch, "label": w.label(ch)})
	}
	out["kind"], out["ancestors"], out["children"] = "class", path[:len(path)-1], children
	out["properties"], out["instance_count"], out["instances"] = basic.OrEmpty(props), len(members), basic.OrEmpty(inst)
	have, err := w.having(ids)
	for _, p := range props {
		p["known"] = have[basic.String(p["id"])]
		if p["incoming"] == true {
			delete(p, "known")
		}
	}
	return err
}

// having counts, for each property, the entities of some classes that have a fact of it that counts and holds now.
func (w *wb) having(classes []string) (map[string]int, error) {
	in := map[string]bool{}
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && slices.Contains(classes, store.Str(e, "class_id")) {
			in[store.Str(e, "id")] = true
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.Eq("assertion_status", "asserted")))
	if err != nil {
		return nil, err
	}
	seen, out := map[[2]string]bool{}, map[string]int{}
	for _, a := range rows {
		k := [2]string{store.Str(a, "subject_id"), store.Str(a, "property_id")}
		if in[k[0]] && !seen[k] && store.Holds(w.ctx, a, "") {
			seen[k] = true
			out[k[1]]++
		}
	}
	return out, nil
}

const (
	usualShare = 0.6 // a property that this share of a class has is usually known
	usualOf    = 5   // entities that a class has at least before anything is usual
)

// missing is a property that an entity does not have although most of its class do.
type missing struct {
	named
	Kind string `json:"kind"`
	Have int    `json:"have"`
	Of   int    `json:"of"`
}

// missingOn lists what is usually known about the class of an entity and is not known about the entity, the most usual
// first. What is being phased out is not missed.
func (w *wb) missingOn(e store.Row, rows []store.Row) ([]missing, error) {
	class, out := store.Str(e, "class_id"), []missing{}
	of := len(w.membersOf(class))
	if of < usualOf || store.Str(e, "status") != "active" {
		return out, nil
	}
	have, err := w.having([]string{class})
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, a := range rows {
		if s := store.Str(a, "status"); store.Str(a, "subject_id") == e["id"] && (s == "committed" || s == "pending") {
			known[store.Str(a, "property_id")] = true
		}
	}
	for _, p := range w.o.ActiveProperties("") {
		if n := have[p.ID]; !known[p.ID] && float64(n) >= usualShare*float64(of) && w.o.Leaving(p.ID) == nil {
			out = append(out, missing{named: named{ID: p.ID, Label: p.Label}, Kind: p.Kind, Have: n, Of: of})
		}
	}
	slices.SortStableFunc(out, func(a, b missing) int { return cmp.Compare(b.Have, a.Have) })
	return out, nil
}

// classProperty is one property on a class's page.
func (w *wb) classProperty(p *registry.PropertyDef, eid string, inLine, rangeIn bool) map[string]any {
	rl := p.Range
	if p.Kind == "object" {
		rl = w.label(p.Range)
	}
	return map[string]any{"id": p.ID, "label": p.Label, "kind": p.Kind, "domain": p.Domain,
		"domain_label": w.label(p.Domain), "range": p.Range, "range_label": rl, "cardinality": p.Cardinality,
		"inherited": p.Domain != eid && inLine, "incoming": rangeIn && !inLine, "review": w.tag(p.ID, p.Origin),
		"locked": p.Locked, "phase_out": p.PhaseOut}
}

// propertyPage adds a property's labels and its first live facts.
func (w *wb) propertyPage(eid string, view map[string]any, out map[string]any) error {
	where := expr.And(expr.Eq("property_id", eid), expr.In("status", "committed", "pending"))
	all, err := w.rows(knowledge.Assertions, where, expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return err
	}
	rows := page(all, 0, 12)
	facts, err := w.cited(rows)
	if err != nil {
		return err
	}
	rl := view["range"]
	if view["kind"] == "object" {
		rl = w.label(view["range"])
	}
	out["kind"], out["domain_label"], out["range_label"] = "property", w.label(view["domain"]), rl
	out["fact_count"], out["facts"] = len(all), facts
	return nil
}

// Merging two classes or two properties on the merge screen: which ones may be one, the two side by side with what a
// merge would move and what could go wrong, the merges made so far, and the pairs that people keep apart. The merge
// itself is an op of POST /ontology/ops, and taking it back is the revert of its change set.

// named is a class or property by id and label.
type named struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// madeMerge is a merge that still stands. Changes counts the changes made with it, which an undo takes back too.
type madeMerge struct {
	named
	Kind      string `json:"kind"`
	Into      named  `json:"into"`
	By        string `json:"by"`
	ByPerson  bool   `json:"by_person"`
	At        string `json:"at"`
	ChangeSet string `json:"changeset_id"`
	Changes   int    `json:"changes"`
}

// listDuplicates answers ListDuplicates: the pairs that may be one, only those of one element with of,
// and the merges that still stand, newest first.
func (g *API) listDuplicates(ctx context.Context, w *wb, m *registryv1.ListDuplicatesRequest) (any, error) {
	pairs, err := w.r.SchemaPairs(ctx)
	if err != nil {
		return nil, err
	}
	if of := m.GetOf(); of != "" {
		pairs = slices.DeleteFunc(pairs, func(p review.SchemaPair) bool { return p.A.ID != of && p.B.ID != of })
	}
	made, err := w.madeMerges()
	if err != nil {
		return nil, err
	}
	return map[string]any{"pairs": pairs, "merged": made}, nil
}

// madeMerges lists the merges of classes and properties that still stand, newest first.
func (w *wb) madeMerges() ([]madeMerge, error) {
	rows, err := w.regRows(registry.OpLog, nil, expr.Desc("seq"))
	if err != nil {
		return nil, err
	}
	with := map[string]int{}
	for _, r := range rows {
		with[store.Str(r, "changeset_id")]++
	}
	out, seen := []madeMerge{}, map[string]bool{}
	for _, r := range rows {
		op := store.Map(r, "op")
		src := basic.String(op["source"])
		if registry.Kind(op) != "merge" || seen[src] || mergedInto(w.o, src) == "" {
			continue
		}
		seen[src] = true
		into, cs := w.o.Resolve(src), store.Str(r, "changeset_id")
		out = append(out, madeMerge{named: w.named(src), Kind: elementKind(w.o.Get(src)), Into: w.named(into),
			By: store.Str(r, "author"), ByPerson: store.Str(r, "author_kind") == "human",
			At: store.Str(r, "created_at"), ChangeSet: cs, Changes: with[cs]})
	}
	return out, nil
}

// named is an element by id and label.
func (w *wb) named(id string) named {
	return named{ID: id, Label: w.label(id)}
}

// mergedInto is the element that one was merged into, empty for one that stands by itself.
func mergedInto(o *registry.Ontology, id string) string {
	switch el := o.Get(id).(type) {
	case *registry.ClassDef:
		return basic.Deref(el.MergedInto)
	case *registry.PropertyDef:
		return basic.Deref(el.MergedInto)
	}
	return ""
}

// elementKind says whether an element is a class or a property.
func elementKind(el registry.Element) string {
	if _, ok := el.(*registry.ClassDef); ok {
		return "class"
	}
	return "property"
}

// keepApart answers KeepApart: two elements are different, and nobody is asked about them again.
func (g *API) keepApart(ctx context.Context, m *registryv1.KeepApartRequest) (any, error) {
	if access.ByAgent(ctx) {
		return nil, fault.Forbidden("%s", access.OnlyPerson)
	}
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	a, b, err := w.twoOf(m.GetA(), m.GetB())
	if err != nil {
		return nil, err
	}
	id, err := w.r.AddRule(ctx, "cannot_merge", map[string]any{"kind": elementKind(a), "a": elementLabel(a),
		"b": elementLabel(b), "a_id": m.GetA(), "b_id": m.GetB()}, m.GetReviewer(), "review")
	if err != nil {
		return nil, err
	}
	return map[string]any{"kept_apart": []string{m.GetA(), m.GetB()}, "rule_id": id}, nil
}

// checkup answers Checkup: what the facts say about the design of the ontology.
func (g *API) checkup(ctx context.Context, r *review.Review, _ *registryv1.CheckupRequest) (any, error) {
	return r.Checkup(ctx)
}

// setAside answers SetAside.
func (g *API) setAside(ctx context.Context, r *review.Review, m *registryv1.SetAsideRequest) (any, error) {
	id, err := r.SetAside(ctx, m.GetKey(), m.GetReviewer())
	return map[string]any{"key": m.GetKey(), "rule_id": id}, err
}

// getUses answers GetUses.
func (g *API) getUses(ctx context.Context, reg *registry.Store, m *registryv1.GetUsesRequest) (any, error) {
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	if o.Get(m.GetId()) == nil {
		return nil, notFoundErr(m.GetId())
	}
	uses, err := g.d.UsesOf(ctx, o, m.GetId())
	return map[string]any{"id": m.GetId(), "uses": uses}, err
}

// twoOf looks up two different elements of one kind.
func (w *wb) twoOf(a, b string) (registry.Element, registry.Element, error) {
	x, y := w.o.Get(a), w.o.Get(b)
	if x == nil || y == nil {
		return nil, nil, notFoundErr(map[bool]string{true: a, false: b}[x == nil])
	}
	if a == b || reflect.TypeOf(x) != reflect.TypeOf(y) {
		return nil, nil, fault.Invalid("choose two different classes, or two different properties")
	}
	return x, y, nil
}

// mergeSide is one of the two elements, with what a person compares.
type mergeSide struct {
	named
	Definition  string      `json:"definition"`
	Aliases     []string    `json:"aliases"`
	Review      string      `json:"review"`
	Locked      bool        `json:"locked"`
	Status      string      `json:"status"`
	Uses        int         `json:"uses"`
	Examples    []string    `json:"examples"`
	Path        []named     `json:"path"`
	Children    []named     `json:"children"`
	Properties  []mergeProp `json:"properties"`
	Domain      string      `json:"domain"`
	Range       string      `json:"range"`
	Holds       string      `json:"holds"`
	Cardinality string      `json:"cardinality"`
}

// mergeProp is a property of a class on the merge screen, or a link that points at it.
type mergeProp struct {
	named
	Range    string `json:"range"`
	Facts    int    `json:"facts"`
	Incoming bool   `json:"incoming"`
}

// sharedProp is a property of the source that the target has too, so that the two can be merged along.
type sharedProp struct {
	Source mergeProp `json:"source"`
	Target mergeProp `json:"target"`
	Note   string    `json:"note"`
}

// mergeView is the two sides, and what merging source into target does. Problem says why it cannot be done.
type mergeView struct {
	Kind      string       `json:"kind"`
	Source    mergeSide    `json:"source"`
	Target    mergeSide    `json:"target"`
	Moves     int          `json:"moves"`
	SameNames []string     `json:"same_names"`
	Repeats   int          `json:"repeats"`
	Clashes   int          `json:"clashes"`
	Shared    []sharedProp `json:"shared"`
	Warnings  []string     `json:"warnings"`
	Problem   string       `json:"problem"`
}

// compareElements answers CompareElements: source and target side by side and what the merge would do.
func (g *API) compareElements(ctx context.Context, w *wb, m *registryv1.CompareElementsRequest) (any, error) {
	src, dst := m.GetSource(), m.GetTarget()
	a, b, err := w.twoOf(src, dst)
	if err != nil {
		return nil, err
	}
	_, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	out := &mergeView{Kind: elementKind(a), SameNames: []string{}, Shared: []sharedProp{}, Warnings: []string{}}
	if s, ok := a.(*registry.ClassDef); ok {
		w.compareClasses(out, s, b.(*registry.ClassDef), facts)
	} else if err := w.compareProperties(out, a.(*registry.PropertyDef), b.(*registry.PropertyDef)); err != nil {
		return nil, err
	}
	for _, s := range []mergeSide{out.Source, out.Target} {
		if s.Status != "accepted" {
			out.Problem = "“" + s.Label + "” is retired."
		}
	}
	out.Moves = out.Source.Uses
	return out, nil
}

// planSplit answers PlanSplit: where each entity or fact of the source would go, and which part it seems to belong to.
func (g *API) planSplit(ctx context.Context, r *review.Review, m *registryv1.PlanSplitRequest) (any, error) {
	return r.PlanSplit(ctx, m.GetOp().AsMap())
}

// sourceOf is where a merge gets the other ontology.
func sourceOf(m *registryv1.OntologySource) core.Source {
	return core.Source{Namespace: m.GetNamespace(), File: m.GetFile(), Name: m.GetName()}
}

// choicesOf is what somebody chose for single classes and properties, by id.
func choicesOf(all []*registryv1.ElementChoice) map[string]string {
	out := map[string]string{}
	for _, c := range all {
		out[c.GetId()] = c.GetAs()
	}
	return out
}

// compareOntologies answers CompareOntologies: what merging another ontology in would do.
func (g *API) compareOntologies(ctx context.Context, m *registryv1.CompareOntologiesRequest) (any, error) {
	return g.d.CompareOntologies(ctx, core.Merging{From: sourceOf(m.GetFrom()), Choices: choicesOf(m.GetChoices()),
		SchemaOnly: m.GetSchemaOnly(), By: rpc.NameOf(ctx)})
}

// mergeOntology answers MergeOntology.
func (g *API) mergeOntology(ctx context.Context, m *registryv1.MergeOntologyRequest) (any, error) {
	return g.d.MergeOntology(ctx, core.Merging{From: sourceOf(m.GetFrom()), Choices: choicesOf(m.GetChoices()),
		SchemaOnly: m.GetSchemaOnly(), By: m.GetReviewer()})
}

// planOntologySplit answers PlanOntologySplit: what would go with some classes, and what stays on both sides.
func (g *API) planOntologySplit(ctx context.Context, m *registryv1.PlanOntologySplitRequest) (any, error) {
	return g.d.PlanOntologySplit(ctx, m.GetClasses())
}

// splitOntology answers SplitOntology.
func (g *API) splitOntology(ctx context.Context, m *registryv1.SplitOntologyRequest) (any, error) {
	return g.d.SplitOntology(ctx, core.Splitting{Classes: m.GetClasses(), Into: m.GetInto(), Title: m.GetTitle(),
		Keep: m.GetKeep(), By: m.GetReviewer()})
}

// tag is the review tag of an element that has none of its own when nobody looked at it.
func (w *wb) tag(id, origin string) string {
	return reviewOf(id, origin, w.c.Tags)
}

// compareClasses fills the view of two classes.
func (w *wb) compareClasses(v *mergeView, src, dst *registry.ClassDef, facts map[string]int) {
	v.Source, v.Target = w.classSide(src, facts), w.classSide(dst, facts)
	v.Shared = append(v.Shared, w.sharedProps(src, dst, facts)...)
	names := map[string]bool{}
	for _, e := range w.membersOf(dst.ID) {
		names[textutil.EntityKey(store.Str(e, "name"))] = true
	}
	for _, e := range w.membersOf(src.ID) {
		if n := store.Str(e, "name"); names[textutil.EntityKey(n)] {
			v.SameNames = append(v.SameNames, n)
		}
	}
	switch {
	case w.o.IsA(src.ID, dst.ID):
		v.Warnings = append(v.Warnings, fmt.Sprintf("“%s” is a kind of “%s”. After the merge nothing tells its "+
			"entities from the others any more.", src.Label, dst.Label))
	case w.o.IsA(dst.ID, src.ID):
		v.Warnings = append(v.Warnings, fmt.Sprintf("“%s” is a kind of “%s”. The narrower one stays, and every “%s” "+
			"becomes one. Swap them to keep the wider one.", dst.Label, src.Label, src.Label))
	}
	if slices.Contains(src.DisjointWith, dst.ID) || slices.Contains(dst.DisjointWith, src.ID) {
		v.Warnings = append(v.Warnings, "The ontology says that nothing can be both. The merge drops that statement.")
	}
}

// membersOf lists the active entities filed right under a class.
func (w *wb) membersOf(class string) []store.Row {
	var out []store.Row
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" && store.Str(e, "class_id") == class {
			out = append(out, e)
		}
	}
	return out
}

// classSide shows a class.
func (w *wb) classSide(c *registry.ClassDef, facts map[string]int) mergeSide {
	s := mergeSide{named: named{c.ID, c.Label}, Definition: c.Definition, Aliases: list0(c.Aliases),
		Review: w.tag(c.ID, c.Origin), Locked: c.Locked, Status: c.Status, Examples: []string{}, Path: []named{},
		Children: []named{}, Properties: []mergeProp{}}
	for _, a := range slices.Backward(w.o.Ancestors(c.ID)) {
		s.Path = append(s.Path, w.named(a))
	}
	for _, ch := range w.o.Children(c.ID) {
		s.Children = append(s.Children, w.named(ch))
	}
	for _, p := range w.o.ActiveProperties("") {
		if concerns(p, c.ID) {
			s.Properties = append(s.Properties, w.mergeProp(p, p.Domain != c.ID, facts))
		}
	}
	members := w.membersOf(c.ID)
	s.Uses = len(members)
	for _, e := range page(members, 0, 5) {
		s.Examples = append(s.Examples, store.Str(e, "name"))
	}
	return s
}

// list0 is a list that is never nil.
func list0(xs []string) []string {
	return append([]string{}, xs...)
}

// mergeProp shows a property. An incoming one is named with the class it comes from.
func (w *wb) mergeProp(p *registry.PropertyDef, incoming bool, facts map[string]int) mergeProp {
	other := p.Range
	if incoming {
		other = p.Domain
	}
	return mergeProp{named: named{p.ID, p.Label}, Range: w.label(other), Facts: facts[p.ID], Incoming: incoming}
}

// sharedProps finds the properties of src that dst has too once the two are one: of the same name, on the same side.
func (w *wb) sharedProps(src, dst *registry.ClassDef, facts map[string]int) []sharedProp {
	at := func(id string) string {
		if id == src.ID {
			return dst.ID
		}
		return id
	}
	var out []sharedProp
	taken := map[string]bool{}
	for _, p := range w.o.ActiveProperties("") {
		if !concerns(p, src.ID) {
			continue
		}
		others := w.o.ActiveProperties(p.Kind)
		i := slices.IndexFunc(others, func(q *registry.PropertyDef) bool {
			return !concerns(q, src.ID) && !taken[q.ID] && w.o.IsA(at(p.Domain), q.Domain) && sameWord(p, q)
		})
		if i < 0 {
			continue
		}
		q, r, in := others[i], at(p.Range), p.Domain != src.ID
		s := sharedProp{Source: w.mergeProp(p, in, facts), Target: w.mergeProp(q, in, facts)}
		if p.Kind == "data" && r != q.Range || p.Kind == "object" && !w.o.IsA(r, q.Range) {
			s.Note = fmt.Sprintf("One points to %s, the other to %s.", w.label(p.Range), w.label(q.Range))
		}
		taken[q.ID] = true
		out = append(out, s)
	}
	return out
}

// concerns tells whether a property belongs to a class or links to it.
func concerns(p *registry.PropertyDef, class string) bool {
	return p.Domain == class || p.Kind == "object" && p.Range == class
}

// sameWord tells whether two properties share a name.
func sameWord(p, q *registry.PropertyDef) bool {
	names := map[string]bool{}
	for _, n := range append([]string{p.Label}, p.Aliases...) {
		names[textutil.NormLabel(n)] = true
	}
	return slices.ContainsFunc(append([]string{q.Label}, q.Aliases...),
		func(n string) bool { return names[textutil.NormLabel(n)] })
}

// compareProperties fills the view of two properties: what they say twice, where they disagree, and what does not fit.
func (w *wb) compareProperties(v *mergeView, src, dst *registry.PropertyDef) error {
	rows, err := w.rows(knowledge.Assertions, expr.And(expr.In("property_id", src.ID, dst.ID),
		expr.In("status", "committed", "pending")), expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return err
	}
	facts, err := w.cited(rows)
	if err != nil {
		return err
	}
	v.Source, v.Target = w.propertySide(src, facts), w.propertySide(dst, facts)
	if v.Problem = registry.MergeProblem(src, dst); v.Problem != "" {
		return nil
	}
	v.Repeats, v.Clashes = meeting(facts, src.ID, dst)
	v.Warnings = append(v.Warnings, w.misfits(src, dst)...)
	return nil
}

// propertySide shows a property.
func (w *wb) propertySide(p *registry.PropertyDef, facts []knowledge.Cited) mergeSide {
	s := mergeSide{named: named{p.ID, p.Label}, Definition: p.Definition, Aliases: list0(p.Aliases),
		Review: w.tag(p.ID, p.Origin), Locked: p.Locked, Status: p.Status, Examples: []string{}, Path: []named{},
		Children: []named{}, Properties: []mergeProp{}, Domain: w.label(p.Domain), Range: w.label(p.Range),
		Holds: p.Kind, Cardinality: p.Cardinality}
	for _, f := range facts {
		if f.Property.ID != p.ID {
			continue
		}
		if s.Uses++; s.Uses <= 4 && f.Subject != nil {
			s.Examples = append(s.Examples, f.Subject.Name+": "+valueText(f))
		}
	}
	return s
}

// valueText is what a fact says about its subject.
func valueText(f knowledge.Cited) string {
	if f.Object != nil {
		return f.Object.Name
	}
	return basic.Show(f.Value)
}

// meeting counts the facts of src that dst states already, and the subjects that end up with several values where dst
// takes one.
func meeting(facts []knowledge.Cited, src string, dst *registry.PropertyDef) (repeats, clashes int) {
	has := map[string]map[string]bool{}
	for _, f := range facts {
		if f.Property.ID == dst.ID && f.Subject != nil {
			if has[f.Subject.ID] == nil {
				has[f.Subject.ID] = map[string]bool{}
			}
			has[f.Subject.ID][strings.ToLower(valueText(f))] = true
		}
	}
	two := map[string]bool{}
	for _, f := range facts {
		if f.Property.ID != src || f.Subject == nil || has[f.Subject.ID] == nil {
			continue
		}
		if has[f.Subject.ID][strings.ToLower(valueText(f))] {
			repeats++
		} else if dst.Cardinality == "one" {
			two[f.Subject.ID] = true
		}
	}
	return repeats, len(two)
}

// misfits says where the facts of src do not fit what dst belongs to and points to.
func (w *wb) misfits(src, dst *registry.PropertyDef) []string {
	var out []string
	if !w.o.IsA(src.Domain, dst.Domain) {
		out = append(out, fmt.Sprintf("“%s” belongs to %s and “%s” to %s. The facts move, but %s will not fit the "+
			"property until you change what it belongs to.", src.Label, w.label(src.Domain), dst.Label,
			w.label(dst.Domain), w.label(src.Domain)))
	}
	if src.Kind == "object" && !w.o.IsA(src.Range, dst.Range) {
		out = append(out, fmt.Sprintf("“%s” points to %s and “%s” to %s.", src.Label, w.label(src.Range), dst.Label,
			w.label(dst.Range)))
	}
	if src.Kind == "data" && src.Range != dst.Range {
		out = append(out, fmt.Sprintf("The values of “%s” are of type %s, those of “%s” of type %s. "+
			"They stay as they were written.", src.Label, src.Range, dst.Label, dst.Range))
	}
	return out
}

// A person's decisions on a change set of an agent: accept, edit or reject each op. The review domain carries them out.

// decideChange answers DecideChange.
func (g *API) decideChange(ctx context.Context, m *registryv1.DecideChangeRequest) (any, error) {
	if access.ByAgent(ctx) {
		return nil, fault.Forbidden("%s", access.OnlyPerson)
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	decisions := make([]review.OpDecision, 0, len(m.GetDecisions()))
	for _, d := range m.GetDecisions() {
		decisions = append(decisions, review.OpDecision{OpID: d.GetOpId(), Action: d.GetAction(), Op: d.GetOp().AsMap(),
			Reason: d.GetReason(), Note: d.GetNote(), MergeInto: d.GetMergeInto()})
	}
	return r.DecideChangeset(ctx, reg, m.GetId(), decisions, m.GetReviewer(), m.GetAcceptRest())
}

// The lists of the workbench as files: the glossary, the entities and the facts as CSV, JSON lines or Markdown.

// exportList answers GET /ui/team/export/{what}.
func (g *API) exportList(c *call) (any, error) {
	what, format := c.path("what"), c.q("format", "csv")
	switch what {
	case "glossary":
		terms, err := g.glossaryTerms(c.ctx)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return g.glossaryMarkdown(c, terms)
		}
		return export(c, what, format, glossaryRows(terms))
	case "entities":
		rows, err := g.entityExport(c)
		if err != nil {
			return nil, err
		}
		return export(c, what, format, rows)
	case "facts":
		rows, err := g.factExport(c)
		if err != nil {
			return nil, err
		}
		return export(c, what, format, rows)
	}
	return nil, status(http.StatusNotFound, "not found: '%s'", what)
}

// export writes rows as a file. The fields of a row are its columns, named by their JSON tags.
func export[T any](c *call, what, format string, rows []T) (any, error) {
	switch format {
	case "jsonl":
		body, err := jsonLines(rows)
		return download(c, body, "application/x-ndjson", what+".jsonl"), err
	case "csv":
		body, err := csvTable(rows)
		return download(c, body, "text/csv", what+".csv"), err
	}
	msg := "format is csv, jsonl"
	if what == "glossary" {
		msg += " or md"
	}
	return nil, status(http.StatusBadRequest, "%s", msg)
}

// download is a file answer.
func download(c *call, body, media, name string) *Raw {
	attach(c, name, "")
	return &Raw{Media: media, Body: body}
}

// csvTable writes rows as CSV under a header of their JSON names.
func csvTable[T any](rows []T) (string, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	columns := reflect.TypeFor[T]()
	record := make([]string, columns.NumField())
	for i := range record {
		record[i] = columns.Field(i).Tag.Get("json")
	}
	_ = w.Write(record)
	for _, r := range rows {
		v := reflect.ValueOf(r)
		for i := range record {
			record[i] = csvCell(v.Field(i).Interface())
		}
		_ = w.Write(record)
	}
	w.Flush()
	return buf.String(), w.Error()
}

// csvCell is a value as a spreadsheet reads it. A decimal number keeps its point.
func csvCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	return basic.Show(v)
}

// jsonLines writes one JSON object per row.
func jsonLines[T any](rows []T) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

// termRow is one row of the glossary file.
type termRow struct {
	Term       string `json:"term"`
	Kind       string `json:"kind"`
	Context    string `json:"context"`
	Definition string `json:"definition"`
	AlsoCalled string `json:"also_called"`
	Owner      string `json:"owner"`
	Review     string `json:"review"`
	Uses       int    `json:"uses"`
	ID         string `json:"id"`
}

// glossaryRows are the glossary terms as rows.
func glossaryRows(terms []*term) []termRow {
	rows := make([]termRow, len(terms))
	for i, t := range terms {
		rows[i] = termRow{Term: t.Label, Kind: t.Kind, Context: t.Context, Definition: t.Definition,
			AlsoCalled: strings.Join(t.Aliases, " | "), Owner: string(t.Owner),
			Review: t.Review, Uses: t.Uses, ID: t.ID}
	}
	return rows
}

// glossaryMarkdown is the glossary as a Markdown document.
func (g *API) glossaryMarkdown(c *call, terms []*term) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Glossary\n\nOntology version %s, %d terms.\n", o.VersionString(), len(terms))
	for _, t := range terms {
		fmt.Fprintf(&sb, "\n## %s\n\n*%s, %s*\n\n%s\n", t.Label, t.Kind, t.Context,
			cmp.Or(t.Definition, "_No definition yet._"))
		if len(t.Aliases) > 0 {
			fmt.Fprintf(&sb, "\nAlso called: %s\n", strings.Join(t.Aliases, ", "))
		}
		if t.Owner != "" {
			fmt.Fprintf(&sb, "\nOwner: %s\n", string(t.Owner))
		}
	}
	return download(c, sb.String(), "text/markdown", "glossary.md"), nil
}

// everything is a page that holds a whole list.
const everything = math.MaxInt32

// entityRow is one row of the entity file.
type entityRow struct {
	Name            string `json:"name"`
	Class           string `json:"class"`
	AlsoCalled      string `json:"also_called"`
	Review          string `json:"review"`
	Facts           int    `json:"facts"`
	Sources         int    `json:"sources"`
	Assignee        string `json:"assignee"`
	OpenDiscussions int    `json:"open_discussions"`
	Origin          string `json:"origin"`
	ID              string `json:"id"`
}

// entityExport are the filtered entity list as rows.
func (g *API) entityExport(c *call) ([]entityRow, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	found, err := w.entities(entityQuery{q: c.q("q", ""), classID: c.q("class_id", ""), review: c.q("review", ""),
		sort: cmp.Or(c.q("sort", ""), "name"), limit: everything, usable: inUse(c.q("review", ""))})
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(c.ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]entityRow, len(found.Items))
	for i, e := range found.Items {
		m := cmp.Or(marks[e.ID], &mark{})
		rows[i] = entityRow{Name: e.Name, Class: string(e.Class), AlsoCalled: strings.Join(e.Aliases, " | "),
			Review: e.Review, Facts: e.Facts, Sources: e.Documents, Assignee: m.Assignee, OpenDiscussions: m.Open,
			Origin: string(e.Origin), ID: e.ID}
	}
	return rows, nil
}

// number reads an optional number.
func (c *call) number(name string) *float64 {
	f, err := strconv.ParseFloat(c.q(name, ""), 64)
	if err != nil {
		return nil
	}
	return &f
}

// factRow is one row of the fact file, with the first quote that says the fact.
type factRow struct {
	Subject      string  `json:"subject"`
	SubjectClass string  `json:"subject_class"`
	Property     string  `json:"property"`
	Object       string  `json:"object"`
	Value        any     `json:"value"`
	Statement    string  `json:"statement"`
	Confidence   float64 `json:"confidence"`
	Review       string  `json:"review"`
	State        string  `json:"state"`
	Origin       string  `json:"origin"`
	ValidFrom    string  `json:"valid_from"`
	Sources      int     `json:"sources"`
	Quote        string  `json:"quote"`
	Source       string  `json:"source"`
	Assignee     string  `json:"assignee"`
	ID           string  `json:"id"`
}

// factExport is the filtered fact list as rows.
func (g *API) factExport(c *call) ([]factRow, error) {
	q := factQueryOf(&knowledgev1.ListFactsRequest{Q: c.q("q", ""), Review: c.q("review", ""), State: c.q("state", ""),
		PropertyId: c.q("property_id", ""), ClassId: c.q("class_id", ""), EntityId: c.q("entity_id", ""),
		DocId: c.q("doc_id", ""), Sort: c.q("sort", ""), MinConf: c.number("min_conf"), MaxConf: c.number("max_conf")})
	if c.qbool("flagged", false) {
		q.flagged = new(true)
	}
	q.limit, q.usable = everything, inUse(q.review)
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	found, err := w.facts(q)
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(c.ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]factRow, len(found.Items))
	for i, f := range found.Items {
		rows[i] = factRowOf(f, cmp.Or(marks[f.ID], &mark{}))
	}
	return rows, nil
}

// factRowOf is one fact as a row.
func factRowOf(f listedFact, m *mark) factRow {
	r := factRow{Subject: f.SubjectName(), Property: f.Property.Label, Object: f.ObjectName(), Value: f.Value,
		Statement: f.AssertionStatus, Confidence: f.Confidence, Review: f.Review, State: f.State,
		Origin: string(f.Origin), ValidFrom: string(f.ValidFrom), Sources: f.EvidenceCount, Assignee: m.Assignee,
		ID: f.ID}
	if f.Subject != nil {
		r.SubjectClass = string(f.Subject.Class)
	}
	if f.Object != nil {
		r.Value = ""
	}
	if len(f.Evidence) > 0 {
		r.Quote, r.Source = f.Evidence[0].Quote, f.Evidence[0].DocTitle
	}
	return r
}
