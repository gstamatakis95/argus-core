// In-memory documents: a preview of pasted text, and tests that read fixtures instead of the ingest domain.

package extraction

import (
	"context"
	"fmt"
)

// MemDocs holds documents and their chunks in memory.
type MemDocs struct {
	Docs   map[string]*Document
	Parts  map[string][]Chunk
	Order  []string
	Marked map[string]bool
}

// NewMemDocs makes an empty store.
func NewMemDocs() *MemDocs {
	return &MemDocs{Docs: map[string]*Document{}, Parts: map[string][]Chunk{}, Marked: map[string]bool{}}
}

// Put adds a document with its chunks.
func (m *MemDocs) Put(d *Document, chunks []Chunk) {
	if _, ok := m.Docs[d.ID]; !ok {
		m.Order = append(m.Order, d.ID)
	}
	m.Docs[d.ID], m.Parts[d.ID] = d, chunks
}

// Document returns a document.
func (m *MemDocs) Document(_ context.Context, id string) (*Document, error) {
	d, ok := m.Docs[id]
	if !ok {
		return nil, fmt.Errorf("%w: document %s", ErrNotFound, id)
	}
	return d, nil
}

// Chunks returns a document's chunks.
func (m *MemDocs) Chunks(_ context.Context, id string) ([]Chunk, error) {
	if _, ok := m.Docs[id]; !ok {
		return nil, fmt.Errorf("%w: document %s", ErrNotFound, id)
	}
	return m.Parts[id], nil
}

// MarkExtracted records that a document was read.
func (m *MemDocs) MarkExtracted(_ context.Context, id string) error {
	m.Marked[id] = true
	if d, ok := m.Docs[id]; ok {
		d.Status = "extracted"
	}
	return nil
}

// LatestDocs lists the documents in the order they were added.
func (m *MemDocs) LatestDocs(_ context.Context, onlyNew bool) ([]string, error) {
	var out []string
	for _, id := range m.Order {
		if !onlyNew || m.Docs[id].Status != "extracted" {
			out = append(out, id)
		}
	}
	return out, nil
}
