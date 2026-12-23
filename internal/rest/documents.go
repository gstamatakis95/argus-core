// Documents as the REST API shows them. They come from the document store as typed values, and leave as the JSON
// objects the workbench reads, with the state that the knowledge layer keeps of them.

package rest

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/documents"
)

// documentRow is a document as a JSON object.
func documentRow(d documents.Document) store.Row {
	meta := d.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	return store.Row{"id": d.ID, "source_type": d.SourceType, "source_ref": d.SourceRef, "title": d.Title,
		"revision": d.Revision, "body": d.Body, "meta": meta, "created_at": d.CreatedAt}
}

// statedRow is a document with its status: superseded, extracted once population read its text, else chunked.
func statedRow(d documents.Document, read map[string]string) store.Row {
	r := documentRow(d)
	r["status"] = "chunked"
	if stamp, ok := read[d.ID]; ok && stamp == d.Stamp {
		r["status"] = "extracted"
	}
	if d.Superseded {
		r["status"] = "superseded"
	}
	return r
}

// segmentRows are the segments of a document as JSON objects.
func segmentRows(ctx context.Context, d *documents.Document) []map[string]any {
	out := make([]map[string]any, len(d.Segments))
	for i, s := range d.Segments {
		out[i] = withScope(ctx, store.Row{"id": s.ID, "doc_id": d.ID, "idx": s.Idx, "start": s.Start, "end": s.End,
			"kind": s.Kind, "speaker": loose.OrNil(s.Speaker), "role": loose.OrNil(s.Role),
			"heading": loose.OrNil(s.Heading), "t_start": loose.OrNil(s.TStart), "meta": s.Meta})
	}
	return out
}

// UploadView is an upload with how far the reading of its document got: the two layers as one line of progress.
type UploadView struct {
	ingest.UploadView
	Facts    *int    `json:"facts"`
	Entities *int    `json:"entities"`
	Pending  bool    `json:"pending"`
	Note     *string `json:"note"`
}

// UploadViews adds to uploads what became of their documents.
func (d *Domains) UploadViews(ctx context.Context, ups []ingest.UploadView) ([]UploadView, error) {
	var ids []string
	for _, u := range ups {
		if u.Status == "done" && u.DocID != nil {
			ids = append(ids, *u.DocID)
		}
	}
	ps, err := d.Extraction.Progress(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]UploadView, len(ups))
	for i, u := range ups {
		out[i] = UploadView{UploadView: u}
		if u.Status == "done" && u.DocID != nil {
			out[i].learned(ps[*u.DocID])
		}
	}
	return out, nil
}

// learned carries the progress of the document over to its upload.
func (v *UploadView) learned(p extraction.Progress) {
	switch p.State {
	case "waiting", "reading":
		v.Status, v.Stage, v.FinishedAt = "running", p.Stage, nil
		if v.Stage == "" {
			v.Stage = "reading"
		}
		return
	case "failed":
		why := "The file was stored, but extraction failed: " + p.Error
		v.Status, v.Stage, v.Error = "failed", "failed", &why
		return
	case "held":
		v.Pending = true
	}
	v.Facts, v.Entities = &p.Facts, &p.Entities
	if p.Note != "" {
		v.Note = &p.Note
	}
}
