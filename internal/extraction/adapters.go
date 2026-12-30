// Documents as extraction reads them: any document store through kit/docs, and the marks of what population has read,
// which belong to this layer and not to the store.

package extraction

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Marks remember which text of which document population has read.
type Marks interface {
	// Mark records that a document was read.
	Mark(ctx context.Context, d documents.Document) error
	// Marked maps the ids of the documents that were read to the stamp of the text that was read.
	Marked(ctx context.Context) (map[string]string, error)
}

// holder is what Marks can do besides when changes of the document store are followed next to them.
type holder interface {
	// hold runs fn while no change is applied, unless the document is known to be gone.
	hold(ctx context.Context, id string, fn func(ctx context.Context) error) (bool, error)
}

// StoredDocs reads documents from a document store.
type StoredDocs struct {
	R     docs.Reader
	Marks Marks
}

var _ Docs = StoredDocs{}

// notRead wraps the store's answer for a missing document in this domain's error.
func notRead(id string, err error) error {
	if errors.Is(err, documents.ErrNotFound) {
		return fault.NotFound("document %s", id)
	}
	return err
}

// Document reads one stored document.
func (d StoredDocs) Document(ctx context.Context, id string) (*Document, error) {
	r, err := d.R.Get(ctx, id)
	if err != nil {
		return nil, notRead(id, err)
	}
	return &Document{ID: id, Title: r.Title, SourceType: r.SourceType, Body: r.Body, Date: r.Date,
		Period: r.Period, Revision: r.Revision, Stamp: r.Stamp, About: knowledge.AboutDocument(r)}, nil
}

// Chunks reads a document's passages with their segments, without those that have only fields of a record. For a store
// that does not say where a passage lies, it is looked up in the text.
func (d StoredDocs) Chunks(ctx context.Context, id string) ([]Chunk, error) {
	doc, err := d.R.Get(ctx, id)
	if err != nil {
		return nil, notRead(id, err)
	}
	ps, err := d.R.Passages(ctx, []string{id}, true)
	if err != nil {
		return nil, err
	}
	ps = slices.DeleteFunc(ps, onlyFields)
	offsets := d.R.Store.Capabilities().Offsets
	out := make([]Chunk, len(ps))
	for i, p := range ps {
		if !offsets {
			p.Start = max(documents.Find(doc.Body, p.Text), 0)
			p.End = p.Start + len([]rune(p.Text))
		}
		meta := map[string]any{}
		maps.Copy(meta, doc.Meta)
		meta["title"], meta["revision"] = doc.Title, int64(doc.Revision)
		if doc.Date != "" {
			meta["date"] = doc.Date
		}
		out[i] = Chunk{ID: p.ID, DocID: id, Idx: p.Idx, Start: p.Start, End: p.End, Text: p.Text,
			TableHeader: p.TableHeader, SourceType: doc.SourceType, DocMeta: meta}
		for _, s := range p.Segments {
			out[i].Segments = append(out[i].Segments, Segment{Start: s.Start, End: s.End, Kind: s.Kind,
				Speaker: s.Speaker, Role: s.Role, Heading: s.Heading})
		}
	}
	return out, nil
}

// onlyFields tells whether a passage has nothing but fields of a record. They are not read as text: the mapping of the
// kind of record says which of them are facts (internal/records).
func onlyFields(p documents.Passage) bool {
	return len(p.Segments) > 0 && !slices.ContainsFunc(p.Segments,
		func(s documents.Segment) bool { return s.Kind != record.Kind })
}

// Hold runs write while the document is there and still has the stamp.
func (d StoredDocs) Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error) {
	same := true
	checked := func(ctx context.Context) error {
		about, err := d.R.Documents(ctx, []string{id})
		if err != nil {
			return err
		}
		if doc, ok := about[id]; !ok || doc.Stamp != stamp {
			same = false
			return nil
		}
		return write(ctx)
	}
	h, ok := d.Marks.(holder)
	if !ok {
		err := checked(ctx)
		return same, err
	}
	there, err := h.hold(ctx, id, checked)
	return there && same, err
}

// MarkExtracted records that population read a document.
func (d StoredDocs) MarkExtracted(ctx context.Context, id, stamp string) error {
	about, err := d.R.Documents(ctx, []string{id})
	if err != nil {
		return err
	}
	doc, ok := about[id]
	if !ok {
		return notRead(id, documents.ErrNotFound)
	}
	doc.Stamp = cmp.Or(stamp, doc.Stamp)
	return d.Marks.Mark(ctx, doc)
}

// LatestDocs lists the newest revision of every source. With onlyNew, those whose text was not read yet. A
// document that was taken back is left out.
func (d StoredDocs) LatestDocs(ctx context.Context, onlyNew bool) ([]string, error) {
	all, err := d.R.List(ctx, documents.Query{Current: true})
	if err != nil {
		return nil, err
	}
	marked := map[string]string{}
	if onlyNew {
		if marked, err = d.Marks.Marked(ctx); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, doc := range all {
		if stamp, ok := marked[doc.ID]; !doc.Period.Void && (!ok || stamp != doc.Stamp) {
			out = append(out, doc.ID)
		}
	}
	return out, nil
}
