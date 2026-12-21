// The review and run routes of the lab API that the workbench calls: review tags one by one and in bulk, review
// item decisions, the rules, and the run and document lists.

package gateway

import (
	"strings"

	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// knowledgeRoutes registers the review routes.
func (g *Gateway) knowledgeRoutes() {
	g.handle("POST /review/tags", g.tag)
	g.handle("POST /review/tags/bulk", g.tagBulk)
	g.handle("POST /review/items/{id}/decision", g.decideItem)
	g.handle("GET /rules", g.ruleRows)
	g.handle("DELETE /rules/{id}", g.deleteRule)
	g.handle("POST /curator", g.curatorRoute)
	g.handle("POST /curator/{id}/apply", g.curatorApply)
}

// sourceRoutes registers the run and document routes.
func (g *Gateway) sourceRoutes() {
	g.handle("GET /runs", g.runs)
	g.handle("GET /runs/{id}", g.run)
	g.handle("GET /documents/{id}", g.rawDocument)
	g.handle("DELETE /documents/{id}", g.removeDocument)
	g.handle("GET /ui/learn", g.learn)
}

// removeDocument answers DELETE /documents/{id}: the source goes, and what rested only on it is retracted.
func (g *Gateway) removeDocument(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	return in.DeleteDocument(c.ctx, c.path("id"), c.q("reviewer", "reviewer"), "human", c.qbool("purge", false))
}

// learn answers GET /ui/learn: what the Learning screen shows.
func (g *Gateway) learn(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Overview(c.ctx)
}

// tagIn is one tag a person sets.
type tagIn struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Review   string `json:"review"`
	Reviewer string `json:"reviewer"`
}

// tag answers POST /review/tags.
func (g *Gateway) tag(c *call) (any, error) {
	body := tagIn{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Tag(c.ctx, body.Kind, body.ID, strings.ToUpper(body.Review), body.Reviewer)
}

// tagBulk answers POST /review/tags/bulk: each item succeeds or fails on its own.
func (g *Gateway) tagBulk(c *call) (any, error) {
	var body struct {
		Items []tagIn `json:"items"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	done, failed := 0, []map[string]any{}
	for _, it := range body.Items {
		if it.Reviewer == "" {
			it.Reviewer = "reviewer"
		}
		n, f, err := r.TagMany(c.ctx, []review.TagTarget{{Kind: it.Kind, ID: it.ID}}, strings.ToUpper(it.Review),
			it.Reviewer)
		if err != nil {
			return nil, err
		}
		done += n
		for _, x := range f {
			_, msg := classify(errorText(x.Error))
			failed = append(failed, map[string]any{"kind": x.Kind, "id": x.ID, "error": msg})
		}
	}
	return map[string]any{"tagged": done, "failed": failed}, nil
}

// errorText is an error with a fixed message.
type errorText string

// Error returns the message.
func (e errorText) Error() string { return string(e) }

// decideItem answers POST /review/items/{id}/decision.
func (g *Gateway) decideItem(c *call) (any, error) {
	var body struct {
		Action   string         `json:"action"`
		Reason   string         `json:"reason"`
		Edit     map[string]any `json:"edit"`
		Reviewer string         `json:"reviewer"`
	}
	body.Reviewer = "reviewer"
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	e := body.Edit
	v, hv := e["value"]
	edit := review.EditIn{Fact: knowledge.FactEdit{PropertyID: pyStrOr(e["property_id"]),
		ObjectID: pyStrOr(e["object_id"]), Value: v, HasValue: hv, AssertionStatus: pyStrOr(e["assertion_status"])},
		SubjectClass: pyStrOr(e["subject_class"]), ClassID: pyStrOr(e["class_id"]), ValidTo: pyStrOr(e["valid_to"])}
	st, res, err := r.DecideItem(c.ctx, c.path("id"), body.Action, body.Reviewer, body.Reason, edit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": st}
	for k, v := range res {
		out[k] = v
	}
	return out, nil
}

// ruleRows answers GET /rules: the active rules, oldest first.
func (g *Gateway) ruleRows(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	where := []expr.Expr{expr.Eq("active", true)}
	if k := c.q("kind", ""); k != "" {
		where = append(where, expr.Eq("kind", k))
	}
	rows, err := r.Store().Rows(c.ctx, review.Rules, store.Query{Where: expr.And(where...),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, withScope(c.ctx, row))
	}
	return out, nil
}

// deleteRule answers DELETE /rules/{id}.
func (g *Gateway) deleteRule(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	n, err := r.Store().Update(c.ctx, review.Rules, expr.Eq("id", c.path("id")), "", store.Row{"active": false})
	return map[string]any{"deactivated": n}, err
}

// runs answers GET /runs: the latest uploads, newest first.
func (g *Gateway) runs(c *call) (any, error) {
	limit, err := c.qint("limit", 50)
	if err != nil {
		return nil, err
	}
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := in.Store().Rows(c.ctx, ingest.Runs, store.Query{Order: []expr.Order{expr.Desc("started_at")},
		Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, withScope(c.ctx, row))
	}
	return out, nil
}

// run answers GET /runs/{id}.
func (g *Gateway) run(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	row, err := in.Store().Get(c.ctx, ingest.Runs, c.path("id"))
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status(404, "no such run")
	}
	return withScope(c.ctx, row), nil
}

// rawDocument answers GET /documents/{id}: the stored row with its segments.
func (g *Gateway) rawDocument(c *call) (any, error) {
	in, err := g.D.G(c.ctx)
	if err != nil {
		return nil, err
	}
	d, err := in.Store().Get(c.ctx, ingest.Documents, c.path("id"))
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, status(404, "no such document")
	}
	segs, err := in.Store().Rows(c.ctx, ingest.Segments, store.Query{Where: expr.Eq("doc_id", c.path("id")),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	out := withScope(c.ctx, d)
	list := make([]map[string]any, 0, len(segs))
	for _, s := range segs {
		list = append(list, withScope(c.ctx, s))
	}
	out["segments"] = list
	return out, nil
}
