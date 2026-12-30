// The knowledge base API beside the workbench (app.py and lab/http/knowledge.py): entities and facts as rows, one
// entity with its facts, running the knowledge passes, the summary writes, the scored duplicate pairs, and undoing
// what the agents merged or ended.

package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// knowledgeAPIRoutes registers the routes.
func (g *API) knowledgeAPIRoutes() {
	g.handle("GET /entities", access.OntologyRead, g.entityRows)
	g.handle("GET /entities/{id}", access.OntologyRead, g.entityView)
	g.handle("GET /assertions", access.OntologyRead, g.assertionRows)
	g.handle("POST /knowledge/run", access.OntologyEdit, g.knowledgeRun)
	g.handle("GET /entities/{id}/summary/history", access.OntologyRead, g.summaryHistory)
	g.handle("POST /entities/{id}/summary/refresh", access.ReviewDecide, g.summaryRefresh)
	g.handle("PUT /entities/{id}/summary", access.ReviewDecide, g.summaryWrite)
	g.handle("POST /entities/{id}/summary/release", access.ReviewDecide, g.undoable(g.summaryRelease))
	g.handle("GET /resolution/candidates", access.OntologyRead, g.candidates)
	g.handle("POST /resolution/merges/{id}/undo", access.ReviewDecide, g.mergeUndo)
	g.handle("POST /contradictions/{id}/undo", access.ReviewDecide, g.contradictionUndo)
	g.handle("POST /documents", access.SourcesUpload, g.addDocument)
	g.handle("POST /runs/{kind}", access.OntologyEdit, g.startRun)
}

// mostRows is the most rows that a list answers with, whatever limit is asked for.
const mostRows = 500

// window reads offset and limit, which is 200 when nobody says.
func (c *call) window() (offset, limit int, err error) {
	if offset, err = c.qint("offset", 0); err != nil {
		return 0, 0, err
	}
	limit, err = c.qint("limit", 200)
	return offset, min(limit, mostRows), err
}

// entityRows answers GET /entities: active entities by name, with their review tags.
func (g *API) entityRows(c *call) (any, error) {
	offset, limit, err := c.window()
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	where := []expr.Expr{expr.Eq("status", "active")}
	if cls := c.q("class_id", ""); cls != "" {
		where = append(where, expr.In("class_id", append([]string{cls}, w.o.Descendants(cls)...)...))
	}
	rows, err := w.rows(knowledge.Entities, expr.And(where...), expr.Asc("name"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	q, review := strings.ToLower(c.q("q", "")), strings.ToUpper(c.q("review", ""))
	out := []store.Row{}
	for _, e := range rows {
		if q != "" && !strings.Contains(strings.ToLower(store.Str(e, "name")), q) {
			continue
		}
		e["review"] = w.tagOf(e)
		if review != "" && e["review"] != review {
			continue
		}
		out = append(out, withScope(c.ctx, e))
	}
	return page(out, offset, limit), nil
}

// entityView answers GET /entities/{id}: the entity with its facts, their evidence and its summary.
func (g *API) entityView(c *call) (any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	e, err := w.k.Entity(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, status(http.StatusNotFound, "no such entity")
	}
	id := store.Str(e, "id")
	facts, err := w.rows(knowledge.Assertions, expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)))
	if err != nil {
		return nil, err
	}
	out, err := w.factsWithEvidence(facts)
	if err != nil {
		return nil, err
	}
	for _, v := range out {
		pid := store.Str(v, "property_id")
		v["property"], v["subject"], v["object"] = pid, w.entName(v["subject_id"]), w.entName(v["object_id"])
		if p, ok := w.o.Properties[pid]; ok {
			v["property"] = p.Label
		}
	}
	sum, err := w.k.NewSummaries(c.ctx, nil).Get(c.ctx, id)
	if err != nil {
		return nil, err
	}
	var s any
	if sum != nil {
		s = withScope(c.ctx, sum)
	}
	v := withScope(c.ctx, e)
	v["review"], v["class"], v["assertions"], v["summary"] = w.tagOf(e), w.className(store.Str(e, "class_id")), out, s
	return v, nil
}

// factsWithEvidence are fact rows with their review tags and their evidence in text order, read at once for all.
func (w *wb) factsWithEvidence(facts []store.Row) ([]store.Row, error) {
	out := make([]store.Row, len(facts))
	if len(facts) == 0 {
		return out, nil
	}
	ids := make([]string, len(facts))
	for i, a := range facts {
		ids[i] = store.Str(a, "id")
	}
	all, err := w.rows(knowledge.Evidence, expr.In("target_id", ids...), expr.Asc("start"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	of := map[string][]store.Row{}
	for _, e := range all {
		id := store.Str(e, "target_id")
		of[id] = append(of[id], withScope(w.ctx, e))
	}
	for i, a := range facts {
		out[i] = withScope(w.ctx, a)
		out[i]["review"], out[i]["evidence"] = w.tagOf(a), list(of[ids[i]])
	}
	return out, nil
}

// entName is the name of an entity, nil when there is none.
func (w *wb) entName(id any) any {
	if e := w.c.Resolve(loose.String(id)); e != nil {
		return e["name"]
	}
	return nil
}

// assertionRows answers GET /assertions: facts with their review tags and evidence.
func (g *API) assertionRows(c *call) (any, error) {
	offset, limit, err := c.window()
	if err != nil {
		return nil, err
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	var where []expr.Expr
	for _, k := range []string{"subject_id", "property_id", "status"} {
		if v := c.q(k, ""); v != "" {
			where = append(where, expr.Eq(k, v))
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.And(where...), expr.Asc("created_at"), expr.Asc("id"))
	if err != nil {
		return nil, err
	}
	if review := strings.ToUpper(c.q("review", "")); review != "" {
		rows = slices.DeleteFunc(rows, func(a store.Row) bool { return w.tagOf(a) != review })
	}
	return w.factsWithEvidence(page(rows, offset, limit))
}

// scopedRows adds the scope to every row.
func scopedRows(ctx context.Context, rows []store.Row) []store.Row {
	out := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, withScope(ctx, r))
	}
	return out
}

// knowledgeRun answers POST /knowledge/run: entity resolution, contradiction handling and the summary refresh now.
func (g *API) knowledgeRun(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var only []string
	for x := range strings.SplitSeq(c.q("only", ""), ",") {
		if x != "" {
			only = append(only, x)
		}
	}
	return k.AfterPopulation(c.ctx, nil, only...)
}

// summaries is the summariser of the request, with summaries off, the template one.
func summaries(ctx context.Context, k *knowledge.Knowledge) *knowledge.Summaries {
	s := k.NewSummaries(ctx, nil)
	if knowledge.ModesOf(ctx).Summaries == "off" {
		s = s.WithMode("template")
	}
	return s
}

// summaryHistory answers GET /entities/{id}/summary/history.
func (g *API) summaryHistory(c *call) (any, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := summaries(c.ctx, k).History(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	return scopedRows(c.ctx, rows), nil
}

// summaryRefresh answers POST /entities/{id}/summary/refresh.
func (g *API) summaryRefresh(c *call) (any, error) {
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
	s, id := summaries(c.ctx, k), store.Str(e, "id")
	if _, err := s.Refresh(c.ctx, []string{id}, false); err != nil {
		return nil, err
	}
	got, err := s.Get(c.ctx, id)
	if err != nil {
		return nil, err
	}
	if got == nil {
		return map[string]any{"entity_id": id, "text": "", "sentences": []any{}}, nil
	}
	return withScope(c.ctx, got), nil
}

// summaryIn is the body of a hand-written summary.
type summaryIn struct {
	Text     *string `json:"text"`
	Reviewer string  `json:"reviewer"`
}

// summaryWrite answers PUT /entities/{id}/summary: a person's own wording.
func (g *API) summaryWrite(c *call) (any, error) {
	in := summaryIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Text == nil {
		return nil, status(http.StatusUnprocessableEntity, "text is required")
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	r, err := summaries(c.ctx, k).Write(c.ctx, c.path("id"), *in.Text, in.Reviewer)
	if err != nil {
		return nil, err
	}
	return withScope(c.ctx, r), nil
}

// whoIn is a body that only names the reviewer.
type whoIn struct {
	Reviewer string `json:"reviewer"`
}

// summaryRelease answers POST /entities/{id}/summary/release: the summary goes back to the agents.
func (g *API) summaryRelease(c *call) (any, error) {
	in := whoIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	r, err := summaries(c.ctx, k).Release(c.ctx, c.path("id"), in.Reviewer)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return map[string]any{}, nil
	}
	return withScope(c.ctx, r), nil
}

// candidates answers GET /resolution/candidates: scored pairs and what a run would do with them.
func (g *API) candidates(c *call) (any, error) {
	limit, err := c.qint("limit", 100)
	if err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	res, err := k.Matcher(c.ctx)
	if err != nil {
		return nil, err
	}
	cands, err := res.Candidates(c.ctx)
	if err != nil {
		return nil, err
	}
	ents, err := k.Store().Rows(c.ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	names := map[string]any{}
	for _, e := range ents {
		names[store.Str(e, "id")] = e["name"]
	}
	out := []map[string]any{}
	for _, cd := range cands[:min(len(cands), max(limit, 0))] {
		cd.Decision = res.Decision(cd)
		out = append(out, candidateJSON(cd, names))
	}
	return out, nil
}

// candidateJSON is a scored pair with both names.
func candidateJSON(cd *knowledge.Candidate, names map[string]any) map[string]any {
	list := func(xs []string) []string {
		if xs == nil {
			return []string{}
		}
		return xs
	}
	return map[string]any{"a": cd.A, "b": cd.B, "score": cd.Score, "name": cd.Name, "name_reason": cd.NameReason,
		"context": cd.Context, "key_equal": cd.KeyEqual, "vetoes": list(cd.Vetoes),
		"shared_facts": list(cd.SharedFacts), "shared_company": list(cd.SharedCompany),
		"names": []any{names[cd.A], names[cd.B]}, "decision": cd.Decision}
}

// mergeUndo answers POST /resolution/merges/{id}/undo: the source entity returns and the pair is kept apart.
func (g *API) mergeUndo(c *call) (any, error) {
	in := whoIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var src, dst string
	err = g.d.Together(c.ctx, func(ctx context.Context) error {
		if src, dst, err = k.UndoMerge(ctx, c.path("id"), in.Reviewer); err != nil {
			return err
		}
		_, err := k.RevalidatePart(ctx, knowledge.Part{Entities: []string{src, dst}})
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, err := summaries(c.ctx, k).Refresh(c.ctx, nil, false); err != nil {
		return nil, err
	}
	return map[string]any{"restored": src, "kept_apart_from": dst}, nil
}

// contradictionUndo answers POST /contradictions/{id}/undo: the ended fact is current again.
func (g *API) contradictionUndo(c *call) (any, error) {
	in := whoIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	id, err := k.UndoLink(c.ctx, c.path("id"), in.Reviewer)
	if err != nil {
		return nil, err
	}
	if _, err := summaries(c.ctx, k).Refresh(c.ctx, nil, false); err != nil {
		return nil, err
	}
	return map[string]any{"reopened": id}, nil
}

// documentIn is the body of POST /documents.
type documentIn struct {
	Format  *string         `json:"format"`
	Content json.RawMessage `json:"content"`
	Ref     *string         `json:"ref"`
	Title   string          `json:"title"`
	Meta    map[string]any  `json:"meta"`
}

// addDocument answers POST /documents (201): one source read now. The same ref again is a new revision.
func (g *API) addDocument(c *call) (any, error) {
	var in documentIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.Format == nil || in.Ref == nil || len(in.Content) == 0 {
		return nil, status(http.StatusUnprocessableEntity, "format, content and ref are required")
	}
	content := string(in.Content)
	var s string
	if json.Unmarshal(in.Content, &s) == nil {
		content = s
	}
	in2, err := g.d.IngestIn(c.ctx)
	if err != nil {
		return nil, err
	}
	id, err := in2.Content(c.ctx, content, *in.Format, *in.Ref, in.Title, in.Meta)
	if err != nil {
		return nil, err
	}
	docs, err := g.d.Docs.Documents(c.ctx, []string{id})
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": id, "revision": docs[id].Revision}}, nil
}

// runIn is the body of POST /runs/{kind}.
type runIn struct {
	DocIDs  []string `json:"doc_ids"`
	OnlyNew bool     `json:"only_new"`
	Wait    bool     `json:"wait"`
}

// startRun answers POST /runs/discovery and /runs/population (202). The run is done before the answer, with or
// without wait.
func (g *API) startRun(c *call) (any, error) {
	var in runIn
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	r, err := g.d.Extraction.Run(c.ctx, nil, c.path("kind"), in.DocIDs, &extraction.RunParams{OnlyNew: in.OnlyNew})
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusAccepted, JSON: withScope(c.ctx, r)}, nil
}
