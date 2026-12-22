// A document store in memory, for tests and for running the knowledge base without a database. It can also play a
// store that does less: made with fewer capabilities it keeps one text per source, hides offsets or has no feed.

package documents

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Input is a document to store in Memory.
type Input struct {
	SourceRef  string
	SourceType string
	Title      string
	Date       string
	Body       string
	Meta       map[string]any
	Segments   []Segment
	Readers    []string
}

// memScope is what one scope holds.
type memScope struct {
	docs    []*Document
	cut     map[string][]Passage
	changes []Change
	next    int
}

// Memory is a document store in memory. Its zero value is not usable, call NewMemory.
type Memory struct {
	caps   Capabilities
	mu     sync.RWMutex
	scopes map[Scope]*memScope
}

var _ Store = (*Memory)(nil)

// NewMemory makes an empty store with revisions, offsets and a feed.
func NewMemory() *Memory {
	return NewMemoryWith(Capabilities{Revisions: true, Offsets: true, Feed: true})
}

// NewMemoryWith makes an empty store that can do only what is said. It never keeps history and never ranks.
func NewMemoryWith(c Capabilities) *Memory {
	c.History, c.Search = false, false
	return &Memory{caps: c, scopes: map[Scope]*memScope{}}
}

// Name is memory.
func (m *Memory) Name() string {
	return "memory"
}

// Capabilities say what the store was made with.
func (m *Memory) Capabilities() Capabilities {
	return m.caps
}

// in returns what a scope holds, creating it. The caller holds the lock.
func (m *Memory) in(s Scope) *memScope {
	if m.scopes[s] == nil {
		m.scopes[s] = &memScope{}
	}
	return m.scopes[s]
}

// log appends a change. The caller holds the lock.
func (sc *memScope) log(c Change) {
	c.Cursor = strconv.Itoa(len(sc.changes) + 1)
	sc.changes = append(sc.changes, c)
}

// Put stores a document and returns its id. The same text under the same source reference changes nothing, another
// text is a new revision, or takes the place of the old one in a store without revisions.
func (m *Memory) Put(s Scope, in Input) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	var prev *Document
	for _, d := range sc.docs {
		if d.SourceRef == in.SourceRef && !d.Superseded {
			prev = d
		}
	}
	if prev != nil && prev.Body == in.Body {
		return prev.ID
	}
	sum := sha256.Sum256([]byte(in.Body))
	d := &Document{SourceRef: in.SourceRef, SourceType: in.SourceType, Title: in.Title, Revision: 1, Date: in.Date,
		CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00"), Stamp: hex.EncodeToString(sum[:]),
		Meta: in.Meta, Body: in.Body, Segments: in.Segments, Readers: in.Readers}
	change := Change{Kind: Put, SourceRef: in.SourceRef, ByKind: "agent", By: "memory"}
	switch {
	case prev == nil || m.caps.Revisions:
		sc.next++
		d.ID = fmt.Sprintf("mem_%04d", sc.next)
		if prev != nil {
			prev.Superseded, d.Revision, change.Previous = true, prev.Revision+1, prev.ID
		}
		sc.docs = append(sc.docs, d)
	default:
		d.ID, d.CreatedAt, change.Previous = prev.ID, prev.CreatedAt, prev.ID
		*prev = *d
	}
	change.DocID = d.ID
	sc.log(change)
	return d.ID
}

// Load stores documents that have their ids already, with the passages they were cut into.
func (m *Memory) Load(s Scope, docs []Document, passages []Passage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	sc.cut = map[string][]Passage{}
	for _, d := range docs {
		sc.docs = append(sc.docs, &d)
		sc.cut[d.ID] = []Passage{}
		sc.log(Change{Kind: Put, DocID: d.ID, SourceRef: d.SourceRef, ByKind: "agent", By: "memory"})
	}
	for _, p := range passages {
		sc.cut[p.DocID] = append(sc.cut[p.DocID], p)
	}
}

// Delete removes every revision of a document's source.
func (m *Memory) Delete(s Scope, id string, purge bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sc := m.in(s)
	i := slices.IndexFunc(sc.docs, func(d *Document) bool { return d.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	ref := sc.docs[i].SourceRef
	var kept []*Document
	for _, d := range sc.docs {
		if d.SourceRef != ref {
			kept = append(kept, d)
			continue
		}
		sc.log(Change{Kind: Deleted, DocID: d.ID, SourceRef: ref, Purged: purge, ByKind: "human", By: "reviewer"})
	}
	sc.docs = kept
	return nil
}

// Get reads one document.
func (m *Memory) Get(_ context.Context, s Scope, id string, at At) (*Document, error) {
	if !at.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if sc := m.scopes[s]; sc != nil {
		for _, d := range sc.docs {
			if d.ID == id {
				out := *d
				return &out, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// matches tells whether a document is selected.
func (q Query) matches(d *Document) bool {
	text := strings.ToLower(strings.TrimSpace(q.Text))
	return (q.IDs == nil || slices.Contains(q.IDs, d.ID)) && (q.SourceRef == "" || d.SourceRef == q.SourceRef) &&
		(q.SourceType == "" || d.SourceType == q.SourceType) && (!q.Current || !d.Superseded) &&
		(text == "" || strings.Contains(strings.ToLower(d.Body), text) ||
			strings.Contains(strings.ToLower(d.Title), text))
}

// Sort puts documents, given oldest first, in one of List's orders.
func Sort(docs []Document, order string) {
	switch order {
	case Newest:
		slices.Reverse(docs)
	case LatestDate:
		slices.SortStableFunc(docs, func(a, b Document) int {
			return cmp.Or(cmp.Compare(b.Date, a.Date), cmp.Compare(b.Name(), a.Name()))
		})
	}
}

// Cut is the part of a list that an offset and a limit select.
func Cut[T any](xs []T, offset, limit int) []T {
	xs = xs[min(max(offset, 0), len(xs)):]
	if limit > 0 {
		xs = xs[:min(limit, len(xs))]
	}
	return xs
}

// List reads documents.
func (m *Memory) List(_ context.Context, s Scope, q Query) ([]Document, error) {
	if !q.At.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Document{}
	if sc := m.scopes[s]; sc != nil {
		for _, d := range sc.docs {
			if q.matches(d) {
				c := *d
				c.Segments = nil
				if !q.Body {
					c.Body = ""
				}
				out = append(out, c)
			}
		}
	}
	Sort(out, q.Order)
	return Cut(out, q.Offset, q.Limit), nil
}

// Count says how many documents a query selects.
func (m *Memory) Count(ctx context.Context, s Scope, q Query) (int, error) {
	q.Offset, q.Limit = 0, 0
	docs, err := m.List(ctx, s, q)
	return len(docs), err
}

// Passages cuts documents at their empty lines.
func (m *Memory) Passages(_ context.Context, s Scope, q PassageQuery) ([]Passage, error) {
	if !q.At.Now() {
		return nil, ErrUnsupported
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Passage{}
	sc := m.scopes[s]
	if sc == nil {
		return out, nil
	}
	for _, d := range sc.docs {
		if q.DocIDs != nil && !slices.Contains(q.DocIDs, d.ID) {
			continue
		}
		if cut, ok := sc.cut[d.ID]; ok {
			out = append(out, cut...)
			continue
		}
		for i, sp := range paragraphs(d.Body) {
			p := Passage{ID: fmt.Sprintf("%s_%d", d.ID, i), DocID: d.ID, Idx: i,
				Text: Quote(d.Body, sp[0], sp[1])}
			if m.caps.Offsets {
				p.Start, p.End = sp[0], sp[1]
			}
			if q.Segments {
				p.Segments = Overlapping(d.Segments, sp[0], sp[1])
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// paragraphs are the spans of a text between its empty lines.
func paragraphs(body string) [][2]int {
	var out [][2]int
	pos := 0
	for _, part := range strings.Split(body, "\n\n") {
		n := len([]rune(part))
		if n > 0 {
			out = append(out, [2]int{pos, pos + n})
		}
		pos += n + 2
	}
	return out
}

// Overlapping are the segments that reach into a span, cut to it and counted from its start.
func Overlapping(segs []Segment, start, end int) []Segment {
	out := []Segment{}
	for _, s := range segs {
		if s.Start >= end || s.End <= start {
			continue
		}
		s.Start, s.End = max(s.Start, start)-start, min(s.End, end)-start
		out = append(out, s)
	}
	return out
}

// Changes lists what happened after a cursor.
func (m *Memory) Changes(_ context.Context, s Scope, after string, limit int) ([]Change, error) {
	if !m.caps.Feed {
		return nil, ErrUnsupported
	}
	from := 0
	if after != "" {
		var err error
		if from, err = strconv.Atoi(after); err != nil {
			return nil, fmt.Errorf("cursor %q: %w", after, err)
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.scopes[s] == nil {
		return nil, nil
	}
	return slices.Clone(Cut(m.scopes[s].changes, from, limit)), nil
}

// Version is the number of changes so far.
func (m *Memory) Version(_ context.Context, s Scope) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.scopes[s] == nil {
		return "0", nil
	}
	return strconv.Itoa(len(m.scopes[s].changes)), nil
}

// Search is not something this store does. The knowledge base ranks its passages itself.
func (m *Memory) Search(context.Context, Scope, SearchQuery) ([]Hit, error) {
	return nil, ErrUnsupported
}
