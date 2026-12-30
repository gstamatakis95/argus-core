// The review and run routes of the lab API that the workbench calls: review tags one by one and in bulk, review
// item decisions, the rules, and the run and document lists.

package rest

import (
	"errors"
	"maps"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// knowledgeRoutes registers the review routes.
func (g *API) knowledgeRoutes() {
	g.handle("POST "+tagsPath, access.ReviewDecide, g.undoable(g.tag))
	g.handle("POST "+tagsPath+"/bulk", access.ReviewDecide, g.undoable(g.tagBulk))
	g.handle("POST /review/items/{id}/decision", access.ReviewDecide, g.undoable(g.decideItem))
	g.handle("GET /rules", access.OntologyRead, g.ruleRows)
	g.handle("DELETE /rules/{id}", access.OntologyEdit, g.deleteRule)
	g.handle("POST /curator", access.OntologyEdit, g.curatorRoute)
	g.handle("POST /curator/{id}/apply", access.OntologyEdit, g.curatorApply)
}

// sourceRoutes registers the run and document routes.
func (g *API) sourceRoutes() {
	g.handle("GET /runs", access.OntologyRead, g.runs)
	g.handle("GET /runs/{id}", access.OntologyRead, g.run)
	g.handle("GET /documents/{id}", access.OntologyRead, g.rawDocument)
	g.handle("DELETE /documents/{id}", access.SourcesDelete, g.removeDocument)
	g.handle("GET /ui/learn", access.OntologyRead, g.learn)
}

// removeDocument answers DELETE /documents/{id}: the source goes, and what rested only on it is retracted.
func (g *API) removeDocument(c *call) (any, error) {
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	del, err := in.DeleteDocument(c.ctx, c.path("id"), c.reviewer(), "human", c.qbool("purge", false))
	if err != nil {
		return nil, err
	}
	if _, err := g.d.Extraction.Follow(c.ctx); err != nil {
		return nil, err
	}
	settled, err := g.d.Extraction.Settled(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	out := loose.Object(settled)
	delete(out, "reopened")
	delete(out, "purged_versions")
	out["documents"] = del.Documents
	if del.PurgedVersions != nil {
		out["purged_versions"] = *del.PurgedVersions + settled.PurgedVersions
	}
	return out, nil
}

// learn answers GET /ui/learn: what the Learning screen shows.
func (g *API) learn(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Overview(c.ctx)
}

// tagsPath sets one tag, and tagsPath/bulk several.
const tagsPath = "/review/tags"

// tagIn is one tag a person sets.
type tagIn struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Review   string `json:"review"`
	Reviewer string `json:"reviewer"`
}

// tagsIn is the body of POST /review/tags/bulk.
type tagsIn struct {
	Items []tagIn `json:"items"`
}

// mayTag refuses tags on a class or a property to whoever may not edit the ontology: such a tag changes it.
func (c *call) mayTag(items ...tagIn) error {
	for _, it := range items {
		if it.Kind == "class" || it.Kind == "property" {
			return c.need(access.OntologyEdit)
		}
	}
	return nil
}

// tag answers POST /review/tags.
func (g *API) tag(c *call) (any, error) {
	body := tagIn{Reviewer: "reviewer"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	if err := c.mayTag(body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Tag(c.ctx, body.Kind, body.ID, strings.ToUpper(body.Review), body.Reviewer)
}

// tagBulk answers POST /review/tags/bulk: each item succeeds or fails on its own.
func (g *API) tagBulk(c *call) (any, error) {
	var body tagsIn
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	if err := c.mayTag(body.Items...); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	done, failed := 0, []map[string]any{}
	for _, it := range body.Items {
		if m := c.member(); m != "" {
			it.Reviewer = m
		}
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
func (g *API) decideItem(c *call) (any, error) {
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
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	e := body.Edit
	v, hv := e["value"]
	edit := review.EditIn{Fact: knowledge.FactEdit{PropertyID: loose.String(e["property_id"]),
		ObjectID: loose.String(e["object_id"]), Value: v, HasValue: hv,
		AssertionStatus: loose.String(e["assertion_status"])},
		SubjectClass: loose.String(e["subject_class"]), ClassID: loose.String(e["class_id"]),
		ValidTo: loose.String(e["valid_to"])}
	st, res, err := r.DecideItem(c.ctx, c.path("id"), body.Action, body.Reviewer, body.Reason, edit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": st}
	maps.Copy(out, res)
	return out, nil
}

// ruleRows answers GET /rules: the active rules, oldest first.
func (g *API) ruleRows(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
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
func (g *API) deleteRule(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	ctx := r.Store().Acting(c.ctx, "human", c.reviewer(), "forget a rule", false)
	n, err := r.Store().Update(ctx, review.Rules, expr.Eq("id", c.path("id")), "", store.Row{"active": false})
	if err == nil && n == 0 {
		err = notFoundErr(c.path("id"))
	}
	return map[string]any{"deactivated": n}, err
}

// runs answers GET /runs: the latest uploads, newest first.
func (g *API) runs(c *call) (any, error) {
	limit, err := c.qint("limit", 50)
	if err != nil {
		return nil, err
	}
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := in.UploadRows(c.ctx, limit)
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
func (g *API) run(c *call) (any, error) {
	in, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	row, err := in.UploadRow(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, status(404, "no such run")
	}
	return withScope(c.ctx, row), nil
}

// rawDocument answers GET /documents/{id}: the document with its segments.
func (g *API) rawDocument(c *call) (any, error) {
	d, err := g.d.Docs.Get(c.ctx, c.path("id"))
	if errors.Is(err, documents.ErrNotFound) {
		return nil, status(404, "no such document")
	}
	if err != nil {
		return nil, err
	}
	read, err := g.d.Extraction.Extracted(c.ctx)
	if err != nil {
		return nil, err
	}
	out := withScope(c.ctx, statedRow(*d, read))
	out["segments"] = segmentRows(c.ctx, d)
	return out, nil
}
