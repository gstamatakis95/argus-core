// The routes of the Standards screen: the alignment view, matching again, decisions and their history, bulk accept,
// taking properties and kinds of a standard over, the term finder, the vocabularies and the export drawer.

package rest

import (
	"context"
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// alignRoutes registers /ui/align*.
func (g *API) alignRoutes() {
	g.handle("GET /ui/align", access.OntologyRead, g.alignView)
	g.handle("POST /ui/align/refresh", access.OntologyEdit, g.alignRefresh)
	g.handle("POST /ui/align/decide", access.OntologyEdit, g.alignDecide)
	g.handle("POST /ui/align/bulk", access.OntologyEdit, g.alignBulk)
	g.handle("GET /ui/align/history", access.OntologyRead, g.alignHistory)
	g.handle("GET /ui/align/offers", access.OntologyRead, g.alignOffers)
	g.handle("POST /ui/align/take", access.OntologyEdit, g.alignTake)
	g.handle("GET /ui/align/terms", access.OntologyRead, g.alignTerms)
	g.handle("GET /ui/align/term", access.OntologyRead, g.alignTerm)
	g.handle("GET /ui/align/vocabularies", access.OntologyRead, g.alignVocabularies)
	g.handle("GET /ui/align/export", access.ExportRun, g.alignExport)
}

// aligner is the aligner of the request's scope.
func (g *API) aligner(c *call) (*align.Aligner, error) {
	return g.d.Aligner.For(c.ctx, scope.Of(c.ctx))
}

// alignView answers GET /ui/align.
func (g *API) alignView(c *call) (any, error) {
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.View(c.ctx)
}

// whoIn is a body that only names the reviewer.
type whoIn struct {
	Reviewer string `json:"reviewer"`
}

// alignRefresh answers POST /ui/align/refresh.
func (g *API) alignRefresh(c *call) (any, error) {
	in := whoIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.Refresh(c.ctx, in.Reviewer)
}

// decisionIn is the body of POST /ui/align/decide.
type decisionIn struct {
	ID       *string `json:"id"`
	Vocab    *string `json:"vocab"`
	Action   *string `json:"action"`
	Term     string  `json:"term"`
	Relation string  `json:"relation"`
	Note     string  `json:"note"`
	Reviewer string  `json:"reviewer"`
}

// alignDecide answers POST /ui/align/decide.
func (g *API) alignDecide(c *call) (any, error) {
	in := decisionIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.ID == nil || in.Vocab == nil || in.Action == nil {
		return nil, status(http.StatusUnprocessableEntity, "id, vocab and action are required")
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.Decide(c.ctx, align.Decision{ElementID: *in.ID, Vocab: *in.Vocab, Action: *in.Action, Term: in.Term,
		Relation: in.Relation, By: in.Reviewer, Note: in.Note})
}

// bulkIn is the body of POST /ui/align/bulk.
type bulkIn struct {
	MinConfidence float64 `json:"min_confidence"`
	Vocab         string  `json:"vocab"`
	Kind          string  `json:"kind"`
	Reviewer      string  `json:"reviewer"`
}

// alignBulk answers POST /ui/align/bulk.
func (g *API) alignBulk(c *call) (any, error) {
	in := bulkIn{MinConfidence: 0.9, Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.BulkAccept(c.ctx, in.MinConfidence, in.Vocab, in.Kind, in.Reviewer)
}

// alignHistory answers GET /ui/align/history.
func (g *API) alignHistory(c *call) (any, error) {
	id := c.q("id", "")
	if id == "" {
		return nil, status(http.StatusUnprocessableEntity, "id is required")
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.History(c.ctx, id, c.q("vocab", ""))
}

// alignOffers answers GET /ui/align/offers.
func (g *API) alignOffers(c *call) (any, error) {
	id, vocab := c.q("id", ""), c.q("vocab", "")
	if id == "" || vocab == "" {
		return nil, status(http.StatusUnprocessableEntity, "id and vocab are required")
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	return a.Offers(c.ctx, id, vocab)
}

// takeIn is the body of POST /ui/align/take.
type takeIn struct {
	ID       string       `json:"id"`
	Vocab    string       `json:"vocab"`
	Terms    []align.Take `json:"terms"`
	Reviewer string       `json:"reviewer"`
}

// taken is what taking terms over did. Failed has the ops that the ontology refused, with the reason.
type taken struct {
	ChangesetID string           `json:"changeset_id"`
	Added       []align.BulkItem `json:"added"`
	Matched     []align.BulkItem `json:"matched"`
	Failed      []review.Refused `json:"failed"`
}

// alignTake answers POST /ui/align/take: the ontology gets the properties and kinds as one change, each matched to the
// term it comes from.
func (g *API) alignTake(c *call) (any, error) {
	in := takeIn{Reviewer: "reviewer"}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	if in.ID == "" || in.Vocab == "" || len(in.Terms) == 0 {
		return nil, status(http.StatusUnprocessableEntity, "id, vocab and terms are required")
	}
	a, err := g.aligner(c)
	if err != nil {
		return nil, err
	}
	out := &taken{}
	err = g.d.Together(c.ctx, func(ctx context.Context) error {
		out = &taken{Added: []align.BulkItem{}, Matched: []align.BulkItem{}, Failed: []review.Refused{}}
		return g.take(ctx, a, in, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// take adds the terms to the ontology and accepts their matches.
func (g *API) take(ctx context.Context, a *align.Aligner, in takeIn, out *taken) error {
	plan, err := a.Taking(ctx, in.ID, in.Vocab, in.Reviewer, in.Terms)
	if err != nil {
		return err
	}
	planned, added := map[string]bool{}, map[string]bool{}
	for _, op := range plan.Ops {
		planned[store.Str(op, "id")] = true
	}
	if len(plan.Ops) > 0 {
		res, err := g.humanOps(ctx, plan.Ops, in.Reviewer, "taken over from "+in.Vocab)
		if err != nil {
			return err
		}
		out.ChangesetID, out.Failed = res.ChangesetID, res.Failed
		for _, op := range res.Result.Applied {
			added[store.Str(op, "id")] = true
		}
	}
	for _, m := range plan.Matches {
		if planned[m.ElementID] && !added[m.ElementID] {
			continue
		}
		if _, err := a.Decide(ctx, m); err != nil {
			return err
		}
		item := align.BulkItem{Element: m.ElementID, Term: m.Term}
		if added[m.ElementID] {
			out.Added = append(out.Added, item)
		} else {
			out.Matched = append(out.Matched, item)
		}
	}
	return nil
}

// alignTerms answers GET /ui/align/terms.
func (g *API) alignTerms(c *call) (any, error) {
	q, ok := c.r.URL.Query()["q"]
	if !ok {
		return nil, status(http.StatusUnprocessableEntity, "q is required")
	}
	limit, err := c.qint("limit", 12)
	if err != nil {
		return nil, err
	}
	ix, err := align.GetIndex("none")
	if err != nil {
		return nil, err
	}
	out := []align.TermBrief{}
	for _, t := range ix.SearchTerms(q[0], c.q("kind", ""), c.q("vocab", ""), min(limit, 40)) {
		out = append(out, t.Brief())
	}
	return out, nil
}

// alignTerm answers GET /ui/align/term.
func (g *API) alignTerm(c *call) (any, error) {
	id, ok := c.r.URL.Query()["id"]
	if !ok {
		return nil, status(http.StatusUnprocessableEntity, "id is required")
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return nil, err
	}
	return align.TermInfo(reg, id[0])
}

// alignVocabularies answers GET /ui/align/vocabularies.
func (g *API) alignVocabularies(*call) (any, error) {
	reg, err := align.Vocabularies()
	if err != nil {
		return nil, err
	}
	out := []align.VocabMeta{}
	for _, v := range reg.List() {
		out = append(out, v.Meta())
	}
	return out, nil
}

// exportOrder is the order the export formats are listed in.
var exportOrder = []string{"owl", "shacl", "jsonschema", "linkml", "json", "sssom", "jsonld-context", "instances",
	"instances-jsonld"}

// alignExport answers GET /ui/align/export: the files of the export panel, inline with preview.
func (g *API) alignExport(c *call) (any, error) {
	format := c.q("format", "owl")
	f, ok := registry.Formats[format]
	if !ok {
		return nil, status(http.StatusBadRequest, "format must be one of %s", strings.Join(exportOrder, ", "))
	}
	out, err := g.exported(c, format, "")
	if err != nil {
		return nil, err
	}
	if c.qbool("preview", false) {
		return &Raw{Media: "text/plain", Body: out.Body}, nil
	}
	attach(c, f.Filename, "")
	return out, nil
}
