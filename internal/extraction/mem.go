// In-memory documents: a preview of pasted text, and tests that read fixtures instead of a document store.

package extraction

import (
	"context"
	"maps"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// memDocs holds documents and their chunks in memory.
type memDocs struct {
	Docs   map[string]*Document
	Parts  map[string][]Chunk
	Order  []string
	Marked map[string]bool
}

// newMemDocs makes an empty store.
func newMemDocs() *memDocs {
	return &memDocs{Docs: map[string]*Document{}, Parts: map[string][]Chunk{}, Marked: map[string]bool{}}
}

// Put adds a document with its chunks.
func (m *memDocs) Put(d *Document, chunks []Chunk) {
	if _, ok := m.Docs[d.ID]; !ok {
		m.Order = append(m.Order, d.ID)
	}
	m.Docs[d.ID], m.Parts[d.ID] = d, chunks
}

// Document returns a document.
func (m *memDocs) Document(_ context.Context, id string) (*Document, error) {
	d, ok := m.Docs[id]
	if !ok {
		return nil, fault.NotFound("document %s", id)
	}
	return d, nil
}

// Chunks returns a document's chunks.
func (m *memDocs) Chunks(_ context.Context, id string) ([]Chunk, error) {
	if _, ok := m.Docs[id]; !ok {
		return nil, fault.NotFound("document %s", id)
	}
	return m.Parts[id], nil
}

// MarkExtracted records that a document was read.
func (m *memDocs) MarkExtracted(_ context.Context, id, _ string) error {
	m.Marked[id] = true
	if d, ok := m.Docs[id]; ok {
		d.Status = "extracted"
	}
	return nil
}

// Hold runs write: nothing is deleted or revised here.
func (m *memDocs) Hold(ctx context.Context, _, _ string, write func(ctx context.Context) error) (bool, error) {
	return true, write(ctx)
}

// LatestDocs lists the documents in the order they were added.
func (m *memDocs) LatestDocs(_ context.Context, onlyNew bool) ([]string, error) {
	var out []string
	for _, id := range m.Order {
		if !onlyNew || m.Docs[id].Status != "extracted" {
			out = append(out, id)
		}
	}
	return out, nil
}

// MemMarks keeps the marks of what was read in memory.
type MemMarks struct {
	mu   sync.Mutex
	read map[string]string
}

// NewMemMarks makes an empty set of marks.
func NewMemMarks() *MemMarks {
	return &MemMarks{read: map[string]string{}}
}

// Mark records that a document was read.
func (m *MemMarks) Mark(_ context.Context, d documents.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.read[d.ID] = d.Stamp
	return nil
}

// Marked lists what was read.
func (m *MemMarks) Marked(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.read), nil
}
