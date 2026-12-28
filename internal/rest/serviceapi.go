// The rest of the lab API (app.py) that no screen calls but scripts do: the document list, syncing a source, the
// review queue as rows, refitting the calibrator, merging and retyping one entity, adding a rule, the competency
// questions, the metrics and the operation log.

package rest

import (
	"net/http"
	"slices"
	"sort"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// serviceRoutes registers the routes.
func (g *API) serviceRoutes() {
	g.handle("GET /documents", access.OntologyRead, g.documentRows)
	g.handle("POST /sources/sync", access.SourcesUpload, g.syncSource)
	g.handle("GET /review/items", access.OntologyRead, g.reviewItems)
	g.handle("POST /review/calibrate", access.ReviewDecide, g.calibrate)
	g.handle("POST /entities/merge", access.ReviewDecide, g.mergeOne)
	g.handle("POST /entities/{id}/retype", access.ReviewDecide, g.retypeEntity)
	g.handle("POST /rules", access.OntologyEdit, g.addRule)
	g.handle("GET /metrics", access.OntologyRead, g.metricsRoute)
	g.handle("GET /log", access.OntologyRead, g.logRoute)
}

// documentRows answers GET /documents: every revision, newest first.
func (g *API) documentRows(c *call) (any, error) {
	limit, err := c.qint("limit", 200)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		return []any{}, nil
	}
	docs, err := g.d.Docs.List(c.ctx, documents.Query{Order: documents.Newest, Limit: limit})
	if err != nil {
		return nil, err
	}
	read, err := g.d.Extraction.Extracted(c.ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]store.Row, len(docs))
	for i, d := range docs {
		rows[i] = statedRow(d, read)
	}
	return pickAll(rows, "id", "source_type", "source_ref", "title", "revision", "status",
		"created_at"), nil
}

// syncIn is the body of POST /sources/sync.
type syncIn struct {
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	BaseURL  string `json:"base_url"`
	Email    string `json:"email"`
	APIToken string `json:"api_token"`
	SpaceID  string `json:"space_id"`
	Since    string `json:"since"`
}

// syncSource answers POST /sources/sync: a folder of the server that the operator opened, or a Confluence space, read
// now. It names the documents, and the files that could not be read.
func (g *API) syncSource(c *call) (any, error) {
	in := syncIn{Kind: "directory"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	src, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	failed := []string{}
	switch {
	case in.Kind == "directory" && in.Path != "":
		ids, failed, err = src.SyncDirectory(c.ctx, in.Path)
	case in.Kind == "confluence" && in.BaseURL != "" && in.Email != "" && in.APIToken != "" && in.SpaceID != "":
		ids, err = src.SyncConfluence(c.ctx, ingest.Confluence{BaseURL: in.BaseURL, Email: in.Email,
			APIToken: in.APIToken, SpaceID: in.SpaceID}, in.Since)
	default:
		return nil, status(http.StatusBadRequest,
			"directory needs path. confluence needs base_url, email, api_token, space_id")
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"documents": ids, "failed": failed}, nil
}

// reviewItems answers GET /review/items: the queue as rows, the most pressing first, each with what it is about.
func (g *API) reviewItems(c *call) (any, error) {
	limit, err := c.qint("limit", 100)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	if err := w.r.Reopen(w.ctx); err != nil {
		return nil, err
	}
	where := review.InState(c.q("status", review.StateOpen))
	if k := c.q("kind", ""); k != "" {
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
	return scopedRows(c.ctx, rows), nil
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
		it["entity"], it["suggested_class"] = nil, w.className(loose.String(payload["suggested"]))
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

// calibrate answers POST /review/calibrate: the confidence calibrator refitted on the verdicts so far.
func (g *API) calibrate(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.Calibrate(c.ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"fitted": out["fitted"], "weights": out["weights"]}, nil
}

// mergeOne answers POST /entities/merge.
func (g *API) mergeOne(c *call) (any, error) {
	var in struct {
		Source   string `json:"source"`
		Target   string `json:"target"`
		Reviewer string `json:"reviewer"`
	}
	in.Reviewer = "reviewer"
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Source == "" || in.Target == "" {
		return nil, status(http.StatusUnprocessableEntity, "source and target are required")
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := k.MergeByPerson(c.ctx, in.Target, []string{in.Source}, in.Reviewer); err != nil {
		return nil, err
	}
	return map[string]any{"merged": in.Source, "into": in.Target}, nil
}

// retypeEntity answers POST /entities/{id}/retype.
func (g *API) retypeEntity(c *call) (any, error) {
	cls := c.q("class_id", "")
	if cls == "" {
		return nil, status(http.StatusUnprocessableEntity, "class_id is required")
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := k.Retype(c.ctx, c.path("id"), cls, c.reviewer()); err != nil {
		return nil, err
	}
	if _, err := k.Revalidate(c.ctx); err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "class_id": cls}, nil
}

// addRule answers POST /rules (201).
func (g *API) addRule(c *call) (any, error) {
	var in struct {
		Kind     string         `json:"kind"`
		Payload  map[string]any `json:"payload"`
		Reviewer string         `json:"reviewer"`
	}
	in.Reviewer = "reviewer"
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Kind == "" || in.Payload == nil {
		return nil, status(http.StatusUnprocessableEntity, "kind and payload are required")
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	id, err := r.AddRule(c.ctx, in.Kind, in.Payload, in.Reviewer, "api")
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": id}}, nil
}

// metricsRoute answers GET /metrics: counts, review states, what review cost, and model use.
func (g *API) metricsRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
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
	use, err := g.d.LLM.Ledger.Totals(c.ctx)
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

// logRoute answers GET /log: the operation log, oldest first. Each domain numbers its own log, so seq here is the
// position in the log merged by time, which is what after continues from, layer_seq is the domain's own number.
func (g *API) logRoute(c *call) (any, error) {
	after, err := c.qint("after", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 200)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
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
	rows = append(rows, abox...)
	sort.SliceStable(rows, func(i, j int) bool { return logBefore(rows[i], rows[j]) })
	for i, r := range rows {
		r["layer_seq"], r["seq"] = r["seq"], i+1
	}
	return scopedRows(c.ctx, page(rows, max(after, 0), max(limit, 0))), nil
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
