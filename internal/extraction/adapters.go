// The seams to the ingest domain: documents and chunks as extraction reads them, document dates as the knowledge
// domain reads them, and extraction as ingest's Extractor port (discovery and population after an upload).

package extraction

import (
	"context"
	"fmt"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/ingest"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// IngestDocs reads documents and chunks from the ingest domain.
type IngestDocs struct {
	G *ingest.Ingest
}

var _ Docs = IngestDocs{}

// Document reads one stored document.
func (d IngestDocs) Document(ctx context.Context, id string) (*Document, error) {
	r, err := d.G.Store().Get(ctx, ingest.Documents, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("%w: document %s", ErrNotFound, id)
	}
	return &Document{ID: id, Title: store.Str(r, "title"), SourceType: store.Str(r, "source_type"),
		Body: store.Str(r, "body"), Date: store.Str(store.Map(r, "meta"), "date"),
		Revision: int(store.Int(r, "revision")), Status: store.Str(r, "status")}, nil
}

// Chunks reads a document's chunks with their segments.
func (d IngestDocs) Chunks(ctx context.Context, id string) ([]Chunk, error) {
	cs, err := d.G.LoadChunks(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]Chunk, len(cs))
	for i, c := range cs {
		ch := Chunk{ID: c.ID, DocID: c.DocID, Idx: c.Idx, Start: c.Start, End: c.End, Text: c.Text,
			SourceType: c.SourceType, DocMeta: c.DocMeta}
		for _, s := range c.Segments {
			ch.Segments = append(ch.Segments, Segment{Start: int(fnum(s, "start", 0)), End: int(fnum(s, "end", 0)),
				Kind: gstr(s, "kind"), Speaker: gstr(s, "speaker"), Role: gstr(s, "role"), Heading: gstr(s, "heading")})
		}
		out[i] = ch
	}
	return out, nil
}

// MarkExtracted records that population read a document.
func (d IngestDocs) MarkExtracted(ctx context.Context, id string) error {
	return d.G.MarkExtracted(ctx, id)
}

// LatestDocs lists the newest revision of every source; with onlyNew, those not extracted yet.
func (d IngestDocs) LatestDocs(ctx context.Context, onlyNew bool) ([]string, error) {
	return d.G.LatestDocs(ctx, onlyNew)
}

// KnowledgeDocs gives the knowledge domain the titles and dates of documents.
type KnowledgeDocs struct {
	G *ingest.Ingest
}

var _ knowledge.Docs = KnowledgeDocs{}

// Documents reads documents by id.
func (d KnowledgeDocs) Documents(ctx context.Context, ids []string) (map[string]knowledge.Document, error) {
	got, err := d.G.Documents(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]knowledge.Document, len(got))
	for id, g := range got {
		out[id] = knowledge.Document{ID: g.ID, Title: g.Title, SourceRef: g.SourceRef, Date: g.Date,
			CreatedAt: g.CreatedAt}
	}
	return out, nil
}

// Extractor implements ingest's Extractor port over the extraction service, in the call's scope.
type Extractor struct {
	S *Service
}

var _ ingest.Extractor = Extractor{}

// HasOntology tells whether the registry has an active class to read with.
func (e Extractor) HasOntology(ctx context.Context) (bool, error) {
	b, err := e.S.bind(ctx, nil)
	if err != nil {
		return false, err
	}
	o, err := b.reg.Ontology(ctx, "")
	if err != nil {
		return false, err
	}
	return len(o.ActiveClasses()) > 0, nil
}

// Discover runs discovery over the documents.
func (e Extractor) Discover(ctx context.Context, docIDs []string, models *commonv1.Models) (ingest.Run, error) {
	return e.run(ctx, "discovery", docIDs, models)
}

// Populate runs population over the documents.
func (e Extractor) Populate(ctx context.Context, docIDs []string, models *commonv1.Models) (ingest.Run, error) {
	return e.run(ctx, "population", docIDs, models)
}

// run runs one kind of run and reports its outcome.
func (e Extractor) run(ctx context.Context, kind string, docIDs []string, models *commonv1.Models) (ingest.Run,
	error) {
	r, err := e.S.Run(ctx, nil, kind, docIDs, &RunParams{Models: models})
	if err != nil {
		return ingest.Run{}, err
	}
	return ingest.Run{ID: store.Str(r, "id"), Status: store.Str(r, "status"), Error: store.Str(r, "error")}, nil
}
