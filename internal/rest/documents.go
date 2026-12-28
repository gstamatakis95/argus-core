// Documents as the REST API shows them. They come from the document store as typed values, and leave as the JSON
// objects the workbench reads, with the state that the knowledge layer keeps of them.

package rest

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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
