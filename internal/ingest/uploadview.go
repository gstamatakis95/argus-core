// Reads of uploads, in the shape the workbench shows them.

package ingest

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// UploadView is one upload as the workbench shows it. A missing value is nil.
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
	Records    *int64  `json:"records"` // how many documents a file with several records became
	Duplicate  bool    `json:"duplicate"`
	Error      *string `json:"error"`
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

// viewOf shapes an upload row.
func viewOf(r store.Row) UploadView {
	p, s := store.Map(r, "params"), store.Map(r, "stats")
	stage := store.Str(s, "stage")
	if stage == "" {
		stage = store.Str(r, "status")
	}
	v := UploadView{ID: store.Str(r, "id"), Name: optStr(p, "name"), Size: optInt(p, "size"),
		By: optStr(p, "by"), At: optStr(r, "started_at"), FinishedAt: optStr(r, "finished_at"),
		Status: store.Str(r, "status"), Stage: stage, DocID: optStr(s, "doc_id"), Title: optStr(s, "title"),
		SourceType: optStr(s, "source_type"), Revision: optInt(s, "revision"), Pages: optInt(s, "pages"),
		Chars: optInt(s, "chars"), Records: optInt(s, "records"), Duplicate: store.Bool(s, "duplicate")}
	if k := parse.KindOf(store.Str(p, "name")); k != "" {
		v.Kind = &k
	}
	if e := firstLine(store.Str(r, "error")); e != "" {
		v.Error = &e
	}
	return v
}

// UploadRow reads the stored row of an upload, nil when there is none.
func (g *Ingest) UploadRow(ctx context.Context, id string) (store.Row, error) {
	return g.st.Get(ctx, runTable, id)
}

// UploadRows reads the stored rows of the newest uploads.
func (g *Ingest) UploadRows(ctx context.Context, limit int) ([]store.Row, error) {
	return g.st.Rows(ctx, runTable, store.Query{Order: []expr.Order{expr.Desc("started_at")}, Limit: limit})
}

// Upload reads one upload.
func (g *Ingest) Upload(ctx context.Context, id string) (UploadView, error) {
	r, err := g.st.Get(ctx, runTable, id)
	if err != nil {
		return UploadView{}, err
	}
	if r == nil || store.Str(r, "kind") != "upload" {
		return UploadView{}, fault.Missing(id)
	}
	return viewOf(r), nil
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
	rows, err := g.st.Rows(ctx, runTable, store.Query{Where: where, Order: []expr.Order{expr.Desc("started_at")},
		Limit: limit})
	if err != nil {
		return UploadList{}, err
	}
	out := UploadList{Items: []UploadView{}, Accepts: parse.Supported(), MaxMB: g.maxMB(ctx)}
	for _, r := range rows {
		out.Items = append(out.Items, viewOf(r))
	}
	return out, nil
}
