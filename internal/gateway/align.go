// The routes of the Standards screen (lab/http/align.py): the alignment view, matching again, decisions, bulk
// accept, the term finder, the vocabularies and the export drawer.

package gateway

import (
	"net/http"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/align"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// alignRoutes registers /ui/align*.
func (g *Gateway) alignRoutes() {
	g.handle("GET /ui/align", g.alignView)
	g.handle("POST /ui/align/refresh", g.alignRefresh)
	g.handle("POST /ui/align/decide", g.alignDecide)
	g.handle("POST /ui/align/bulk", g.alignBulk)
	g.handle("GET /ui/align/terms", g.alignTerms)
	g.handle("GET /ui/align/term", g.alignTerm)
	g.handle("GET /ui/align/vocabularies", g.alignVocabularies)
	g.handle("GET /ui/align/export", g.alignExport)
}

// aligner is the aligner of the request's scope.
func (g *Gateway) aligner(c *call) (*align.Aligner, error) {
	return g.D.Aligner.For(c.ctx, scoped(c.ctx))
}

// alignView answers GET /ui/align.
func (g *Gateway) alignView(c *call) (any, error) {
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
func (g *Gateway) alignRefresh(c *call) (any, error) {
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
func (g *Gateway) alignDecide(c *call) (any, error) {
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
func (g *Gateway) alignBulk(c *call) (any, error) {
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

// alignTerms answers GET /ui/align/terms.
func (g *Gateway) alignTerms(c *call) (any, error) {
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
func (g *Gateway) alignTerm(c *call) (any, error) {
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
func (g *Gateway) alignVocabularies(*call) (any, error) {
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

// exportOrder lists the export formats as Python lists them.
var exportOrder = []string{"owl", "shacl", "jsonschema", "linkml", "json", "sssom", "jsonld-context", "instances",
	"instances-jsonld"}

// alignExport answers GET /ui/align/export: the files of the export panel, inline with preview.
func (g *Gateway) alignExport(c *call) (any, error) {
	format := c.q("format", "owl")
	f, ok := registry.Formats[format]
	if !ok {
		return nil, status(http.StatusBadRequest, "format must be one of %s", strings.Join(exportOrder, ", "))
	}
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	text, media, err := registry.Export(c.ctx, o, format, registry.ExportOptions{
		Mappings: c.q("mappings", "accepted"), Review: c.qbool("review", true), Point: store.ViewOf(c.ctx),
		Store: true, Extras: g.D.Registry.Extras})
	if err != nil {
		return nil, err
	}
	if c.qbool("preview", false) {
		return &Raw{Media: "text/plain", Body: text}, nil
	}
	c.w.Header().Set("content-disposition", `attachment; filename="`+f.Filename+`"`)
	return &Raw{Media: media, Body: text}, nil
}
