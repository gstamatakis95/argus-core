// Reads of uploads, in the shape the workbench shows them.

package ingest

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// UploadView is one upload as the workbench shows it; a missing value is nil, as Python's None.
type UploadView struct {
	ID         string  `json:"id"`
	Name       *string `json:"name"`
	Size       *int64  `json:"size"`
	Kind       *string `json:"kind"`
	By         *string `json:"by"`
	At         *string `json:"at"`
	FinishedAt *string `json:"finished_at"`
	Status     string  `json:"status"`
	Stage      string  `json:"stage"`
	DocID      *string `json:"doc_id"`
	Title      *string `json:"title"`
	SourceType *string `json:"source_type"`
	Revision   *int64  `json:"revision"`
	Pages      *int64  `json:"pages"`
	Chars      *int64  `json:"chars"`
	Facts      *int64  `json:"facts"`
	Entities   *int64  `json:"entities"`
	Duplicate  bool    `json:"duplicate"`
	Pending    bool    `json:"pending"`
	Note       *string `json:"note"`
	Error      *string `json:"error"`
	Run        *string `json:"-"` // the population run that read it
}

// UploadList is a page of uploads with what the workbench accepts.
type UploadList struct {
	Items   []UploadView `json:"items"`
	Accepts []string     `json:"accepts"`
	MaxMB   int          `json:"max_mb"`
}

// optStr is a text value or nil.
func optStr(m map[string]any, k string) *string {
	s, ok := m[k].(string)
	if !ok {
		return nil
	}
	return &s
}

// optInt is a whole number or nil.
func optInt(m map[string]any, k string) *int64 {
	switch m[k].(type) {
	case int, int32, int64, float64:
		n := store.Int(m, k)
		return &n
	}
	return nil
}

// View shapes an upload row. The stage of a running upload whose document is already extracted reads linking;
// one stored while there was no ontology, and read by a later batch since, is no longer pending.
func (g *Ingest) View(ctx context.Context, r store.Row) (UploadView, error) {
	p, s := store.Map(r, "params"), store.Map(r, "stats")
	stage := store.Str(s, "stage")
	if stage == "" {
		stage = store.Str(r, "status")
	}
	docID := store.Str(s, "doc_id")
	var doc store.Row
	if docID != "" && (stage == "facts" || store.Bool(s, "pending")) {
		var err error
		if doc, err = g.st.Get(ctx, Documents, docID); err != nil {
			return UploadView{}, err
		}
	}
	status := store.Str(doc, "status")
	if store.Str(r, "status") == "running" && stage == "facts" && status == "extracted" {
		stage = "linking"
	}
	if store.Bool(s, "pending") && (status == "extracted" || status == "superseded") {
		c, err := g.counts(ctx, docID)
		if err != nil {
			return UploadView{}, err
		}
		s = merged(s, c)
		s["pending"], s["note"] = false, nil
	}
	v := UploadView{ID: store.Str(r, "id"), Name: optStr(p, "name"), Size: optInt(p, "size"),
		By: optStr(p, "by"), At: optStr(r, "started_at"), FinishedAt: optStr(r, "finished_at"),
		Status: store.Str(r, "status"), Stage: stage, DocID: optStr(s, "doc_id"), Title: optStr(s, "title"),
		SourceType: optStr(s, "source_type"), Revision: optInt(s, "revision"), Pages: optInt(s, "pages"),
		Chars: optInt(s, "chars"), Facts: optInt(s, "facts"), Entities: optInt(s, "entities"),
		Duplicate: store.Bool(s, "duplicate"), Pending: store.Bool(s, "pending"), Note: optStr(s, "note"),
		Run: optStr(s, "population_run")}
	if k := parse.KindOf(store.Str(p, "name")); k != "" {
		v.Kind = &k
	}
	if e := firstLine(store.Str(r, "error")); e != "" {
		v.Error = &e
	}
	return v, nil
}

// Upload reads one upload.
func (g *Ingest) Upload(ctx context.Context, id string) (UploadView, error) {
	r, err := g.st.Get(ctx, Runs, id)
	if err != nil {
		return UploadView{}, err
	}
	if r == nil || store.Str(r, "kind") != "upload" {
		return UploadView{}, notFound(id)
	}
	return g.View(ctx, r)
}

// Uploads lists the newest uploads first, only those named when ids are given.
func (g *Ingest) Uploads(ctx context.Context, ids []string, limit int) (UploadList, error) {
	if limit <= 0 {
		limit = 30
	}
	where := expr.Eq("kind", "upload")
	if len(ids) > 0 {
		where = expr.And(where, expr.In("id", ids...))
	}
	rows, err := g.st.Rows(ctx, Runs, store.Query{Where: where, Order: []expr.Order{expr.Desc("started_at")},
		Limit: limit})
	if err != nil {
		return UploadList{}, err
	}
	out := UploadList{Items: []UploadView{}, Accepts: parse.Supported(), MaxMB: g.maxMB(ctx)}
	for _, r := range rows {
		v, err := g.View(ctx, r)
		if err != nil {
			return UploadList{}, err
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}
