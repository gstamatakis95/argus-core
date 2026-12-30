// What the index holds of a document and of a passage.

package docsearch

import (
	"maps"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// DocumentRow projects a document.
func DocumentRow(d documents.Document) search.Doc {
	out := about(d)
	out["id"], out["body"], out["length"] = d.ID, d.Body, len([]rune(d.Body))
	return out
}

// PassageRow projects a passage with what is known of its document.
func PassageRow(d documents.Document, p documents.Passage) search.Doc {
	out := about(d)
	out["id"], out["doc_id"], out["idx"] = p.ID, p.DocID, p.Idx
	out["start"], out["end"], out["text"] = p.Start, p.End, p.Text
	if p.TableHeader != "" {
		out["table_header"] = p.TableHeader
	}
	return out
}

// about is what both rows say of a document. One that was cancelled before it began is found no more than an older
// revision is.
func about(d documents.Document) search.Doc {
	status := "current"
	if d.Superseded {
		status = "superseded"
	}
	out := search.Doc{"title": d.Name(), "source_type": d.SourceType, "source_ref": d.SourceRef, "status": status,
		"revision": d.Revision, "date": loose.NilIfBlank(d.Date),
		"created_at": loose.NilIfBlank(search.ISO(d.CreatedAt))}
	if len(d.Readers) > 0 {
		out["readers"] = d.Readers
	}
	from, to := d.Start(), d.Period.Until()
	if d.Never() {
		out["status"], to = "superseded", from
	}
	maps.Copy(out, index.Times(search.Doc{"created_at": d.CreatedAt, "valid_from": from, "valid_to": to}))
	return out
}
