// The fact screens of the workbench: the filtered fact list with its facets, one fact, and a person's correction or
// new fact.

package rest

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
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
	q.limit = min(q.limit, mostRows)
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

// keep says whether a fact passes the class, flag, confidence and text filters.
func (q factQuery) keep(f factview.Fact, classes map[string]bool, text string) bool {
	switch {
	case !f.TouchesClass(classes), q.flagged != nil && f.Flagged != *q.flagged,
		q.minConf != nil && f.Confidence < *q.minConf, q.maxConf != nil && f.Confidence > *q.maxConf:
		return false
	}
	return search.Mentions(f, text)
}

// factPage is one page of the fact list with the facets of the whole list.
type factPage struct {
	Total  int          `json:"total"`
	Items  []listedFact `json:"items"`
	Facets factFacets   `json:"facets"`
}

// factFacets counts the facts of a list by review tag and by property.
type factFacets struct {
	Review   map[string]int `json:"review"`
	Property []facet        `json:"property"`
}

// facet is how many items of a list have one class or property.
type facet struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	N     int    `json:"n"`
}

// listedFact is a fact in a list, with the open review item about it.
type listedFact struct {
	factview.Cited
	OpenItem *openItem `json:"open_item"`
}

// openItem names an open review item.
type openItem struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// facts is the fact list with its review and property facets.
func (w *wb) facts(q factQuery) (*factPage, error) {
	where, err := w.factWhere(q)
	if err != nil {
		return nil, err
	}
	rows, err := w.rows(knowledge.Assertions, where, expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	tags, classes, text := search.TagSet(q.review), w.c.Schema.Family(q.classID), foldQuery(q.q)
	states := search.StateSet(q.state, tags)
	var facts []factview.Fact
	byReview, byProperty := &counter{}, &counter{}
	for _, a := range rows {
		if states != nil && !states[store.Str(a, "status")] {
			continue
		}
		f := w.c.Fact(a)
		if !q.keep(f, classes, text) {
			continue
		}
		byReview.add(f.Review)
		if len(tags) == 0 || tags[f.Review] {
			byProperty.add(f.Property.ID)
			facts = append(facts, f)
		}
	}
	sortFacts(facts, q.sort)
	items, err := w.listed(page(facts, q.offset, q.limit))
	if err != nil {
		return nil, err
	}
	return &factPage{Total: len(facts), Items: items,
		Facets: factFacets{Review: byReview.dict(), Property: byProperty.facets(w.label)}}, nil
}

// foldQuery is a typed search text as names are matched against it.
func foldQuery(q string) string {
	return strings.TrimSpace(textutil.Fold(q))
}

// factOrders are the sort keys of the fact list. A minus before one turns it around.
var factOrders = map[string]func(a, b factview.Fact) int{
	"recent":     func(a, b factview.Fact) int { return cmp.Compare(b.CreatedAt, a.CreatedAt) },
	"confidence": func(a, b factview.Fact) int { return cmp.Compare(a.Confidence, b.Confidence) },
	"property":   func(a, b factview.Fact) int { return cmp.Compare(a.Property.Label, b.Property.Label) },
	"subject": func(a, b factview.Fact) int {
		return cmp.Compare(strings.ToLower(a.SubjectName()), strings.ToLower(b.SubjectName()))
	},
}

// sortFacts orders the fact list as the sort key asks, the newest first when the key is unknown.
func sortFacts(facts []factview.Fact, key string) {
	name, down := strings.CutPrefix(key, "-")
	order, ok := factOrders[name]
	if !ok {
		order, down = factOrders["recent"], false
	}
	slices.SortStableFunc(facts, func(a, b factview.Fact) int {
		if down {
			return order(b, a)
		}
		return order(a, b)
	})
}

// listed adds the evidence and the open review item to each fact of a page.
func (w *wb) listed(facts []factview.Fact) ([]listedFact, error) {
	out := make([]listedFact, len(facts))
	if len(facts) == 0 {
		return out, nil
	}
	cited, err := w.x.Cite(w.ctx, facts)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(facts))
	for i, f := range facts {
		ids[i] = f.ID
	}
	items, err := w.reviewRows(review.Items, expr.And(review.InState(review.StateOpen), expr.In("target_id", ids...)))
	if err != nil {
		return nil, err
	}
	open := map[string]*openItem{}
	for _, it := range items {
		open[store.Str(it, "target_id")] = &openItem{ID: store.Str(it, "id"), Kind: store.Str(it, "kind")}
	}
	for i, f := range cited {
		out[i] = listedFact{Cited: f, OpenItem: open[f.ID]}
	}
	return out, nil
}

// factRoute answers GET /ui/facts/{id}.
func (g *API) factRoute(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	f, err := w.x.Fact(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, notFoundErr(c.path("id"))
	}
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
	_, err = w.r.Store().Update(c.ctx, review.Items,
		expr.And(expr.Eq("target_id", fid), review.InState(review.StateOpen)),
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
		pid = loose.Show(v)
	}
	p, ok := w.o.Properties[pid]
	if !ok {
		return notFoundErr(pid)
	}
	oid := loose.String(edit["object_id"])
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
	if sc := loose.String(e["subject_class"]); sc != "" {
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
	fe := knowledge.FactEdit{PropertyID: loose.String(e["property_id"]), ObjectID: loose.String(e["object_id"]),
		Value:    v,
		HasValue: hv, AssertionStatus: loose.String(e["assertion_status"])}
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

// addFacts answers POST /ui/facts/read: facts that an agent or a program read in documents, each with its quote.
func (g *API) addFacts(c *call) (any, error) {
	body := struct {
		Facts    []review.FoundFact `json:"facts"`
		Reviewer string             `json:"reviewer"`
	}{Reviewer: "agent"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.AddFacts(c.ctx, body.Facts, body.Reviewer)
}

// newFact checks a new fact and builds its row (without its final valid_to and status).
func (w *wb) newFact(body factNew) (store.Row, error) {
	if err := cmp.Or(knowledge.CheckProperty(ontoview.View{O: w.o}, body.PropertyID),
		knowledge.CheckStance(body.AssertionStatus)); err != nil {
		return nil, err
	}
	p := w.o.Properties[body.PropertyID]
	s, err := w.k.Entity(w.ctx, body.SubjectID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, notFoundErr(body.SubjectID)
	}
	row := store.Row{"subject_id": s["id"], "property_id": p.ID, "object_id": nil, "value": nil, "value_norm": nil,
		"assertion_status": body.AssertionStatus, "confidence": knowledge.SureOf(w.ctx), "speaker": nil,
		"ontology_version": w.o.VersionString(), "origin": access.Hand(w.ctx), "locked": !access.ByAgent(w.ctx),
		"features": map[string]any{}, "run_id": nil}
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
		if err := knowledge.CheckValue(body.Value); err != nil {
			return nil, err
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
	row["valid_from"], row["valid_to"] = vf, loose.OrNil(vt)
	return nil
}

// placeOnTimeline ends the value that held when a one-valued statement starts, and ends the statement where the
// next known value starts, then it sets the status.
func (w *wb) placeOnTimeline(ctx context.Context, body factNew, row store.Row) error {
	vt := loose.String(row["valid_to"])
	p := w.o.Properties[body.PropertyID]
	if p.Cardinality == "one" && body.AssertionStatus == "asserted" {
		var err error
		if vt, err = w.fitBetween(ctx, row, p.ID, loose.String(row["valid_from"]), vt); err != nil {
			return err
		}
	}
	row["valid_to"] = loose.OrNil(vt)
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
			if err := knowledge.Yields(ctx, o); err != nil {
				return "", err
			}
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
