// The fact screens and the review queue of the workbench: the filtered fact list with its facets, one fact, a
// person's correction or new fact, and the open review items with what each is about.

package rest

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// factQuery filters the fact list.
type factQuery struct {
	q, review, state, propertyID, classID, entityID, docID, sort string
	flagged                                                      *bool
	minConf, maxConf                                             *float64
	offset, limit                                                int
}

// factsRoute answers GET /ui/facts.
func (g *API) factsRoute(c *call) (any, error) {
	q, err := factQueryOf(c)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	return w.facts(q)
}

// factQueryOf reads the fact filters of a request.
func factQueryOf(c *call) (factQuery, error) {
	q := factQuery{q: c.q("q", ""), review: c.q("review", ""), state: c.q("state", "live"),
		propertyID: c.q("property_id", ""), classID: c.q("class_id", ""), entityID: c.q("entity_id", ""),
		docID: c.q("doc_id", ""), sort: c.q("sort", "recent")}
	var err error
	if q.offset, err = c.qint("offset", 0); err != nil {
		return q, err
	}
	if q.limit, err = c.qint("limit", 50); err != nil {
		return q, err
	}
	q.limit = min(q.limit, 500)
	if v := c.q("flagged", ""); v != "" {
		b := c.qbool("flagged", false)
		q.flagged = &b
	}
	q.minConf, q.maxConf = qfloat(c, "min_conf"), qfloat(c, "max_conf")
	return q, nil
}

// qfloat reads an optional number.
func qfloat(c *call, name string) *float64 {
	f, err := strconv.ParseFloat(c.q(name, ""), 64)
	if err != nil {
		return nil
	}
	return &f
}

// factWhere is the store filter of a fact query.
func (w *wb) factWhere(q factQuery) (expr.Expr, error) {
	var where []expr.Expr
	if q.propertyID != "" {
		where = append(where, expr.Eq("property_id", q.propertyID))
	}
	if q.entityID != "" {
		where = append(where, expr.Or(expr.Eq("subject_id", q.entityID), expr.Eq("object_id", q.entityID)))
	}
	if q.docID != "" {
		evs, err := w.rows(knowledge.Evidence, expr.Eq("doc_id", q.docID))
		if err != nil {
			return nil, err
		}
		ids := []string{}
		for _, e := range evs {
			ids = append(ids, store.Str(e, "target_id"))
		}
		where = append(where, expr.In("id", ids...))
	}
	return expr.And(where...), nil
}

// factStates are the statuses a query shows, nil for every status.
func factStates(q factQuery, want map[string]bool) map[string]bool {
	switch {
	case q.state == "all" || (want["REJECTED"] && q.state == "live"):
		return nil
	case q.state == "live":
		return liveStates
	}
	return map[string]bool{q.state: true}
}

// keep says whether a fact view passes the class, flag, confidence and text filters.
func keep(f map[string]any, q factQuery, classes map[string]bool, ql string) bool {
	if classes != nil && !endIn(f["subject"], classes) && !endIn(f["object"], classes) {
		return false
	}
	if q.flagged != nil && f["flagged"] != *q.flagged {
		return false
	}
	c, _ := f["confidence"].(float64)
	if (q.minConf != nil && c < *q.minConf) || (q.maxConf != nil && c > *q.maxConf) {
		return false
	}
	return ql == "" || strings.Contains(factHay(f), ql)
}

// endIn says whether a fact's end is an entity of one of the classes.
func endIn(v any, classes map[string]bool) bool {
	m, ok := v.(map[string]any)
	return ok && classes[str(m["class_id"])]
}

// factHay is the text a fact query searches.
func factHay(f map[string]any) string {
	var parts []string
	for _, x := range []any{nameOf(f["subject"]), f["property"].(map[string]any)["label"], nameOf(f["object"]),
		f["value"]} {
		if truthyValue(x) {
			parts = append(parts, pyStr(x))
		}
	}
	return textutil.Fold(strings.Join(parts, " "))
}

// nameOf is an entity reference's name.
func nameOf(v any) any {
	if m, ok := v.(map[string]any); ok {
		return m["name"]
	}
	return nil
}

// truthyValue is Python's truth of a scalar.
func truthyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case float64:
		return x != 0
	case bool:
		return x
	}
	return true
}

// facts is the fact list with its review and property facets.
func (w *wb) facts(q factQuery) (map[string]any, error) {
	where, err := w.factWhere(q)
	if err != nil {
		return nil, err
	}
	rows, err := w.rows(knowledge.Assertions, where, expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	want := wanted(q.review)
	states, classes, ql := factStates(q, want), w.classSet(q.classID), strings.TrimSpace(textutil.Fold(q.q))
	out, byReview, byProp := []map[string]any{}, &counter{}, &counter{}
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := w.fact(a, nil)
		if !keep(f, q, classes, ql) {
			continue
		}
		byReview.add(str(f["review"]))
		if len(want) > 0 && !want[str(f["review"])] {
			continue
		}
		byProp.add(store.Str(a, "property_id"))
		out = append(out, f)
	}
	sortFacts(out, q.sort)
	pg := page(out, q.offset, q.limit)
	if err := w.attachFacts(pg); err != nil {
		return nil, err
	}
	facet := []map[string]any{}
	for _, k := range byProp.common() {
		l := any(k)
		if p, ok := w.o.Properties[k]; ok {
			l = p.Label
		}
		facet = append(facet, map[string]any{"id": k, "label": l, "n": byProp.n[k]})
	}
	return map[string]any{"total": len(out), "items": pg,
		"facets": map[string]any{"review": byReview.dict(), "property": facet}}, nil
}

// sortFacts orders the fact list as the sort key asks.
func sortFacts(out []map[string]any, key string) {
	conf := func(i int) float64 { c, _ := out[i]["confidence"].(float64); return c }
	subj := func(i int) string { return lower(pyStrOr(nameOf(out[i]["subject"]))) }
	prop := func(i int) string { return str(out[i]["property"].(map[string]any)["label"]) }
	var less func(i, j int) bool
	switch strings.TrimPrefix(key, "-") {
	case "confidence":
		less = func(i, j int) bool { return conf(i) < conf(j) }
	case "subject":
		less = func(i, j int) bool { return subj(i) < subj(j) }
	case "property":
		less = func(i, j int) bool { return prop(i) < prop(j) }
	default:
		less = func(i, j int) bool { return str(out[i]["created_at"]) < str(out[j]["created_at"]) }
	}
	if key == "recent" || key == "-confidence" {
		reverseStable(out, less)
		return
	}
	sort.SliceStable(out, less)
}

// reverseStable sorts descending the way Python's sort(reverse=True) does: equal items keep their order.
func reverseStable(out []map[string]any, less func(i, j int) bool) {
	sort.SliceStable(out, func(i, j int) bool { return less(j, i) })
}

// attachFacts adds evidence and the open review item to each fact of a page.
func (w *wb) attachFacts(pg []map[string]any) error {
	if len(pg) == 0 {
		return nil
	}
	ids := make([]string, 0, len(pg))
	for _, f := range pg {
		ids = append(ids, str(f["id"]))
	}
	ev, err := w.evidence(ids)
	if err != nil {
		return err
	}
	items, err := w.reviewRows(review.Items, expr.And(expr.Eq("status", "open"), expr.In("target_id", ids...)))
	if err != nil {
		return err
	}
	open := map[string]store.Row{}
	for _, it := range items {
		open[store.Str(it, "target_id")] = it
	}
	for _, f := range pg {
		e := ev[str(f["id"])]
		if e == nil {
			e = []map[string]any{}
		}
		f["evidence"], f["evidence_count"] = e[:min(4, len(e))], len(e)
		f["open_item"] = nil
		if it, ok := open[str(f["id"])]; ok {
			f["open_item"] = map[string]any{"id": it["id"], "kind": it["kind"]}
		}
	}
	return nil
}

// factRoute answers GET /ui/facts/{id}.
func (g *API) factRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	a, err := w.k.Store().Get(c.ctx, knowledge.Assertions, c.path("id"))
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, notFoundErr(c.path("id"))
	}
	ev, err := w.evidence([]string{c.path("id")})
	if err != nil {
		return nil, err
	}
	f := w.factWithEvidence(a, ev)
	f["evidence_count"] = len(f["evidence"].([]map[string]any))
	return f, nil
}

// factEdit is the body of POST /ui/facts/{id}/edit.
type factEdit struct {
	Edit     map[string]any `json:"edit"`
	Reason   string         `json:"reason"`
	Reviewer string         `json:"reviewer"`
}

// editFact answers POST /ui/facts/{id}/edit.
func (g *API) editFact(c *call) (any, error) {
	body := factEdit{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	fid := c.path("id")
	a, err := w.k.Store().Get(c.ctx, knowledge.Assertions, fid)
	if err != nil {
		return nil, err
	}
	if err := w.checkEdit(fid, a, body.Edit); err != nil {
		return nil, err
	}
	res, err := w.applyEdit(a, body)
	if err != nil {
		return nil, err
	}
	_, err = w.r.Store().Update(c.ctx, review.Items, expr.And(expr.Eq("target_id", fid), expr.Eq("status", "open")),
		"", store.Row{"status": "edited", "decided_by": body.Reviewer, "decided_at": store.Now()})
	if err != nil {
		return nil, err
	}
	_, err = w.k.Revalidate(c.ctx)
	return res, err
}

// checkEdit refuses an edit of a missing or ended fact, an unknown property, or an object fact with no end.
func (w *wb) checkEdit(fid string, a store.Row, edit map[string]any) error {
	if a == nil {
		return notFoundErr(fid)
	}
	switch s := store.Str(a, "status"); s {
	case "rejected", "retracted", "superseded":
		return status(400, "this fact is %s and can no longer be edited", s)
	}
	pid := store.Str(a, "property_id")
	if v, ok := edit["property_id"]; ok {
		pid = pyStr(v)
	}
	p, ok := w.o.Properties[pid]
	if !ok {
		return notFoundErr(pid)
	}
	oid := pyStrOr(edit["object_id"])
	if p.Kind == "object" && oid == "" && store.Str(a, "object_id") == "" {
		return status(400, "choose the entity this fact points to")
	}
	if oid != "" {
		e, err := w.k.Entity(w.ctx, oid)
		if err != nil {
			return err
		}
		if e == nil {
			return notFoundErr(oid)
		}
	}
	return nil
}

// applyEdit is review._edit: retype the subject if asked, then accept the fact as it is or correct it.
func (w *wb) applyEdit(a store.Row, body factEdit) (map[string]any, error) {
	e := body.Edit
	if sc := pyStrOr(e["subject_class"]); sc != "" {
		if _, err := w.k.Retype(w.ctx, store.Str(a, "subject_id"), sc, body.Reviewer); err != nil {
			return nil, err
		}
		if _, err := w.k.Revalidate(w.ctx); err != nil {
			return nil, err
		}
	}
	id := store.Str(a, "id")
	_, hp := e["property_id"]
	_, ho := e["object_id"]
	v, hv := e["value"]
	_, hs := e["assertion_status"]
	if !hp && !ho && !hv && !hs {
		return map[string]any{"assertion_id": id}, w.k.AcceptFact(w.ctx, id, body.Reviewer, "edit fact")
	}
	fe := knowledge.FactEdit{PropertyID: pyStrOr(e["property_id"]), ObjectID: pyStrOr(e["object_id"]), Value: v,
		HasValue: hv, AssertionStatus: pyStrOr(e["assertion_status"])}
	nid, err := w.k.EditFact(w.ctx, id, fe, body.Reviewer, body.Reason)
	return map[string]any{"assertion_id": nid}, err
}

// factNew is the body of POST /ui/facts.
type factNew struct {
	SubjectID       string `json:"subject_id"`
	PropertyID      string `json:"property_id"`
	ObjectID        string `json:"object_id"`
	Value           any    `json:"value"`
	AssertionStatus string `json:"assertion_status"`
	Note            string `json:"note"`
	ValidFrom       string `json:"valid_from"`
	ValidTo         string `json:"valid_to"`
	Reviewer        string `json:"reviewer"`
}

// addFact answers POST /ui/facts: a person's statement, locked, taking its place on the timeline.
func (g *API) addFact(c *call) (any, error) {
	body := factNew{AssertionStatus: "asserted", Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	row, err := w.newFact(body)
	if err != nil {
		return nil, err
	}
	ctx := w.k.Store().Acting(c.ctx, "human", body.Reviewer, "add fact", true)
	var fid string
	turn := "add fact:" + body.SubjectID + ":" + body.PropertyID
	err = w.k.Store().Exclusive(ctx, turn, func(ctx context.Context) error {
		if err := w.placeOnTimeline(ctx, body, row); err != nil {
			return err
		}
		fid, err = w.k.Store().Insert(ctx, knowledge.Assertions, row)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := w.r.SetTag(c.ctx, "fact", fid, "REVIEWED", body.Reviewer); err != nil {
		return nil, err
	}
	if err := w.logABox(c.ctx, map[string]any{"op": "assert", "id": fid, "manual": true}, body.Reviewer); err != nil {
		return nil, err
	}
	return &Raw{Status: 201, JSON: map[string]any{"assertion_id": fid}}, nil
}

// newFact checks a new fact and builds its row (without its final valid_to and status).
func (w *wb) newFact(body factNew) (store.Row, error) {
	p, ok := w.o.Properties[body.PropertyID]
	s, err := w.k.Entity(w.ctx, body.SubjectID)
	if err != nil {
		return nil, err
	}
	if !ok || s == nil {
		return nil, notFoundErr(map[bool]string{true: body.PropertyID, false: body.SubjectID}[!ok])
	}
	row := store.Row{"subject_id": s["id"], "property_id": p.ID, "object_id": nil, "value": nil, "value_norm": nil,
		"assertion_status": body.AssertionStatus, "confidence": 1.0, "speaker": nil,
		"ontology_version": w.o.VersionString(), "origin": "human", "locked": true, "features": map[string]any{},
		"run_id": nil}
	if body.Note != "" {
		row["features"] = map[string]any{"note": body.Note}
	}
	if p.Kind == "object" {
		ob, err := w.k.Entity(w.ctx, body.ObjectID)
		if err != nil {
			return nil, err
		}
		if ob == nil {
			return nil, status(400, "choose the entity this fact points to")
		}
		row["object_id"] = ob["id"]
	} else {
		if body.Value == nil || body.Value == "" {
			return nil, status(400, "a value is required")
		}
		dt := p.Range
		if dt == "string" {
			dt = ""
		}
		_, norm := knowledge.Normalize(body.Value, dt)
		row["value"], row["value_norm"] = body.Value, norm
	}
	return row, w.factTimes(body, row)
}

// factTimes sets a new fact's valid interval.
func (w *wb) factTimes(body factNew, row store.Row) error {
	vf, err := bitemporal.NormTime(body.ValidFrom)
	if err != nil {
		return status(400, "%v", err)
	}
	if vf == "" {
		vf = store.Now()[:10]
	}
	vt, err := bitemporal.NormTime(body.ValidTo)
	if err != nil {
		return status(400, "%v", err)
	}
	if err := checkSpan(vf, vt); err != nil {
		return err
	}
	row["valid_from"], row["valid_to"] = vf, nilIfEmpty(vt)
	return nil
}

// placeOnTimeline ends the value that held when a one-valued statement starts, and ends the statement where the
// next known value starts, then it sets the status.
func (w *wb) placeOnTimeline(ctx context.Context, body factNew, row store.Row) error {
	vt := pyStrOr(row["valid_to"])
	p := w.o.Properties[body.PropertyID]
	if p.Cardinality == "one" && body.AssertionStatus == "asserted" {
		var err error
		if vt, err = w.fitBetween(ctx, row, p.ID, str(row["valid_from"]), vt); err != nil {
			return err
		}
	}
	row["valid_to"] = nilIfEmpty(vt)
	row["status"] = "committed"
	if vt != "" && vt <= bitemporal.Today()[:min(len(vt), len(bitemporal.Today()))] {
		row["status"] = "superseded"
	}
	return nil
}

// fitBetween ends the asserted value that holds when a statement starts and returns where the statement ends: at
// the start of the next known value, else where it was asked to. A value that starts with the statement is replaced
// from its first moment. It reads in the transaction of ctx.
func (w *wb) fitBetween(ctx context.Context, row store.Row, pid, vf, vt string) (string, error) {
	others, err := w.k.Store().Rows(ctx, knowledge.Assertions, store.Query{
		Where: expr.And(expr.Eq("subject_id", row["subject_id"]), expr.Eq("property_id", pid),
			expr.In("status", "committed", "superseded")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return "", err
	}
	for _, o := range others {
		if store.Str(o, "assertion_status") != "asserted" {
			continue
		}
		of, ot := store.Str(o, "valid_from"), store.Str(o, "valid_to")
		switch {
		case (of == "" || !startsBefore(vf, of)) && (ot == "" || startsBefore(vf, ot)):
			if _, err := w.k.CloseValid(ctx, store.Str(o, "id"), vf, "replaced by a person's statement",
				""); err != nil {
				return "", err
			}
		case of != "" && startsBefore(vf, of) && (vt == "" || startsBefore(of, vt)):
			vt = of
		}
	}
	return vt, nil
}

// queueRoute answers GET /ui/queue.
func (g *API) queueRoute(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 30)
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	return w.queue(c.q("kind", ""), offset, min(limit, 200))
}

// notFactKinds are the item kinds that are not about one fact.
var notFactKinds = map[string]bool{"retype": true, "lock_conflict": true, "planned_conflict": true,
	"duplicate": true, "contradiction": true}

// queue lists the open review items, most useful first, each with what it is about.
func (w *wb) queue(kind string, offset, limit int) (map[string]any, error) {
	if err := w.r.Reopen(w.ctx); err != nil {
		return nil, err
	}
	items, err := w.reviewRows(review.Items, expr.Eq("status", "open"), expr.Desc("priority"),
		expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	kinds := &counter{}
	var shown []store.Row
	for _, i := range items {
		kinds.add(store.Str(i, "kind"))
		if kind == "" || store.Str(i, "kind") == kind {
			shown = append(shown, i)
		}
	}
	pg := page(shown, offset, limit)
	facts, ev, err := w.queueFacts(pg)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(pg))
	for _, i := range pg {
		v, err := w.queueItem(i, facts, ev)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return map[string]any{"total": len(shown), "items": out, "facets": map[string]any{"kind": kinds.dict()}}, nil
}

// queueFacts reads the facts of the fact items of a page.
func (w *wb) queueFacts(pg []store.Row) (map[string]store.Row, map[string][]map[string]any, error) {
	var ids []string
	for _, i := range pg {
		if !notFactKinds[store.Str(i, "kind")] {
			ids = append(ids, store.Str(i, "target_id"))
		}
	}
	facts := map[string]store.Row{}
	if len(ids) == 0 {
		return facts, map[string][]map[string]any{}, nil
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("id", ids...))
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(rows))
	for _, a := range rows {
		facts[store.Str(a, "id")] = a
		keys = append(keys, store.Str(a, "id"))
	}
	ev, err := w.evidence(keys)
	return facts, ev, err
}

// queueItem is one open item with the fact, entity, op or pair it is about.
func (w *wb) queueItem(i store.Row, facts map[string]store.Row, ev map[string][]map[string]any) (map[string]any,
	error) {
	p := store.Map(i, "payload")
	if p == nil {
		p = map[string]any{}
	}
	v := map[string]any{"id": i["id"], "kind": i["kind"], "confidence": i["confidence"],
		"created_at": i["created_at"], "payload": p}
	kind := store.Str(i, "kind")
	if a, ok := facts[store.Str(i, "target_id")]; ok {
		v["fact"] = w.factWithEvidence(a, ev)
		return v, nil
	}
	switch kind {
	case "retype":
		w.retypeItem(i, p, v)
	case "lock_conflict", "planned_conflict":
		op, _ := p["op"].(map[string]any)
		v["text"] = describeOp(op, w.label)
	case "duplicate", "contradiction":
		d, err := w.describeItem(kind, p)
		if err != nil {
			return nil, err
		}
		v["detail"] = d
	}
	return v, nil
}

// retypeItem adds the entity and the suggested class of a retype item.
func (w *wb) retypeItem(i store.Row, p map[string]any, v map[string]any) {
	v["entity"], v["suggested"] = nil, nil
	if e := knowledgeResolve(w, store.Str(i, "target_id")); e != nil {
		v["entity"] = map[string]any{"id": e["id"], "name": e["name"], "class_id": e["class_id"],
			"class": w.label(e["class_id"])}
	}
	if c, ok := w.o.Classes[pyStrOr(p["suggested"])]; ok {
		v["suggested"] = map[string]any{"id": c.ID, "label": c.Label}
	}
}

// describeItem is what the queue shows for a duplicate or contradiction item (knowledge.describe_item).
func (w *wb) describeItem(kind string, p map[string]any) (map[string]any, error) {
	pair := strList(p["pair"])
	if kind == "duplicate" {
		ents, seen := []map[string]any{}, map[string]bool{}
		for _, id := range pair {
			e := knowledgeResolve(w, id)
			if e == nil {
				continue
			}
			seen[store.Str(e, "id")] = true
			ents = append(ents, map[string]any{"id": e["id"], "name": e["name"], "aliases": e["aliases"],
				"class_id": e["class_id"], "class": w.className(store.Str(e, "class_id"))})
		}
		return map[string]any{"pair": ents, "evidence": firstOr(p["evidence"], map[string]any{}),
			"resolved": len(seen) < 2}, nil
	}
	sides := make([]any, 2)
	for i, id := range pair[:min(len(pair), len(sides))] {
		f, err := w.contradictionFact(id)
		if err != nil {
			return nil, err
		}
		if f != nil {
			sides[i] = f
		}
	}
	return map[string]any{"newer": sides[0], "older": sides[1], "reason": p["reason"], "detail": p["detail"],
		"note": p["note"], "valid_to": p["valid_to"]}, nil
}

// contradictionFact is one side of a contradiction item.
func (w *wb) contradictionFact(id string) (map[string]any, error) {
	a, err := w.k.Store().Get(w.ctx, knowledge.Assertions, id)
	if err != nil || a == nil {
		return nil, err
	}
	evs, err := w.k.EvidenceFor(w.ctx, id)
	if err != nil {
		return nil, err
	}
	quotes := []any{}
	for _, e := range page(evs, 0, 2) {
		quotes = append(quotes, e["quote"])
	}
	var subj, obj any
	if s := knowledgeResolve(w, store.Str(a, "subject_id")); s != nil {
		subj = s["name"]
	}
	obj = firstOr(nilIfEmpty(store.Str(a, "value_norm")), a["value"])
	if o := knowledgeResolve(w, store.Str(a, "object_id")); o != nil {
		obj = o["name"]
	}
	prop := a["property_id"]
	if p, ok := w.o.Properties[store.Str(a, "property_id")]; ok {
		prop = p.Label
	}
	return map[string]any{"id": a["id"], "subject": subj, "property": prop, "object": obj,
		"assertion_status": a["assertion_status"], "valid_from": a["valid_from"], "valid_to": a["valid_to"],
		"locked": a["locked"], "quotes": quotes}, nil
}
