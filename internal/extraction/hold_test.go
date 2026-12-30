// Tests of what population does while a document is held: it writes, and never asks a model, because deletions and
// every other writer wait for it.

package extraction

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// heldDocs are documents that say when one is held, and that refuse to be held once for some.
type heldDocs struct {
	*memDocs
	held    atomic.Bool
	refuses map[string]bool
}

// Hold runs write with the flag up, unless the document is one that changed since.
func (d *heldDocs) Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error) {
	if d.refuses[id] {
		return false, nil
	}
	d.held.Store(true)
	defer d.held.Store(false)
	return d.memDocs.Hold(ctx, id, stamp, write)
}

// watchedBackend is the rule backend that notes each question asked while a document is held.
type watchedBackend struct {
	*Heuristic
	docs             *heldDocs
	verified, groups int
	inside           []string
}

// asked notes a question.
func (b *watchedBackend) asked(what string) {
	if b.docs.held.Load() {
		b.inside = append(b.inside, what)
	}
}

// Extract reads a chunk.
func (b *watchedBackend) Extract(ctx context.Context, ch Chunk, s *SchemaView, about map[string]any) (*Extraction,
	error) {
	b.asked("extract")
	return b.Heuristic.Extract(ctx, ch, s, about)
}

// Verify checks a fact against its quote.
func (b *watchedBackend) Verify(ctx context.Context, f *RawFact, text string) (bool, float64, error) {
	b.asked("verify " + f.Quote)
	b.verified++
	return b.Heuristic.Verify(ctx, f, text)
}

// ClusterEntities takes every name for the same thing.
func (b *watchedBackend) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	b.asked(fmt.Sprint("cluster ", names))
	b.groups++
	all := make([]int, len(names))
	for i := range all {
		all[i] = i
	}
	return [][]int{all}, nil
}

// pages puts pages of one sentence, and returns their ids: d0, d1 and so on.
func (d *heldDocs) pages(texts ...string) []string {
	ids := make([]string, len(texts))
	for i, text := range texts {
		ids[i] = fmt.Sprint("d", i)
		d.Put(&Document{ID: ids[i], SourceType: "page", Body: text, Date: "2026-05-01", Revision: 1}, []Chunk{{
			ID: ids[i] + "-0", DocID: ids[i], End: utf8.RuneCountInString(text), Text: text, SourceType: "page",
			DocMeta:  map[string]any{"date": "2026-05-01"},
			Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}})
	}
	return ids
}

// TestNoModelIsAskedWhileADocumentIsHeld reads documents of which one needs near names told apart and one changes
// before it is written. That one leaves nothing behind, not in the run either.
func TestNoModelIsAskedWhileADocumentIsHeld(t *testing.T) {
	w := newJobWorld(t)
	docs := &heldDocs{memDocs: newMemDocs(), refuses: map[string]bool{"d0": true}}
	be := &watchedBackend{Heuristic: NewHeuristic(), docs: docs}
	ids := docs.pages("Alice works for Northwind.", "Alice works for Northwind.", "Bob works for Nortwind.")
	stats, err := newPopulation(docs, w.reg, w.k, be, DefaultPopParams()).Run(w.ctx, ids, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(be.inside) > 0 || be.verified != 3 || be.groups != 1 {
		t.Errorf("asked while held: %v, %d facts verified, %d groups", be.inside, be.verified, be.groups)
	}
	if stats["documents_changed_since"] != 1 || stats["entities_created"] != 3 || stats["committed"] != 2 ||
		docs.Marked["d0"] || !docs.Marked["d2"] {
		t.Errorf("stats %v, marked %v", stats, docs.Marked)
	}
	rows, err := w.k.Store().Rows(w.ctx, knowledge.Entities, store.Query{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d entities, %v", len(rows), err)
	}
	if i := slices.IndexFunc(rows, func(r store.Row) bool { return store.Str(r, "name") == "Northwind" }); i < 0 ||
		!slices.Equal(store.Strings(rows[i], "aliases"), []string{"Nortwind"}) {
		t.Errorf("entities %v", rows)
	}
}
