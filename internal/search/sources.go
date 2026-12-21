// The sources port: documents and their passages (chunks), which the ingest domain owns. Search projects them into
// passage and document results, and the fact views read document titles from it. MemSources serves tests and a
// process that runs without ingest.

package search

import (
	"context"
	"sort"
	"sync"
)

// Document is one source document.
type Document struct {
	ID         string
	Title      string
	SourceRef  string
	SourceType string
	Body       string
	Status     string
	Date       string
	Revision   int
	CreatedAt  string
}

// Chunk is one passage of a document.
type Chunk struct {
	ID    string
	DocID string
	Idx   int
	Start int
	End   int
	Text  string
}

// Sources reads documents and passages.
type Sources interface {
	Documents(ctx context.Context) ([]Document, error)
	Chunks(ctx context.Context) ([]Chunk, error)
	Stamp(ctx context.Context) (string, error)
}

// MemSources holds documents and passages in memory.
type MemSources struct {
	mu     sync.RWMutex
	docs   map[string]Document
	chunks map[string]Chunk
	gen    int
}

// NewMemSources makes an empty source store.
func NewMemSources() *MemSources {
	return &MemSources{docs: map[string]Document{}, chunks: map[string]Chunk{}}
}

// PutDocument adds or replaces a document.
func (m *MemSources) PutDocument(d Document) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docs[d.ID] = d
	m.gen++
}

// PutChunk adds or replaces a passage.
func (m *MemSources) PutChunk(c Chunk) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chunks[c.ID] = c
	m.gen++
}

// Documents lists the documents by id.
func (m *MemSources) Documents(context.Context) ([]Document, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Document, 0, len(m.docs))
	for _, d := range m.docs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Chunks lists the passages by id.
func (m *MemSources) Chunks(context.Context) ([]Chunk, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Chunk, 0, len(m.chunks))
	for _, c := range m.chunks {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Stamp changes whenever a document or passage is written.
func (m *MemSources) Stamp(context.Context) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return "mem-" + itoa(m.gen), nil
}

// titles maps document ids to their titles (the source reference when untitled).
func titles(ctx context.Context, s Sources) (map[string]Document, error) {
	out := map[string]Document{}
	if s == nil {
		return out, nil
	}
	docs, err := s.Documents(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if d.Title == "" {
			d.Title = d.SourceRef
		}
		out[d.ID] = d
	}
	return out, nil
}
