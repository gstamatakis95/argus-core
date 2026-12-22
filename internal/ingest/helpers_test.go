// Test helpers: a domain over a fresh schema with a folder for the bytes and a queue in its own schema, and fakes
// of the knowledge domain and of extraction.

package ingest

import (
	"context"
	"slices"
	"sync"
	"testing"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/blob"
)

// fakeDerived stands in for the knowledge domain: it counts facts per document as the fake extractor wrote them
// and records what it was asked.
type fakeDerived struct {
	mu      sync.Mutex
	facts   map[string]int
	removed [][]string
	revised [][2]string
}

// SourcesRemoved records the documents and retracts their facts.
func (f *fakeDerived) SourcesRemoved(_ context.Context, ids []string, _, _, _ string, purge bool) (*Removal,
	error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, ids)
	out := &Removal{}
	for _, id := range ids {
		out.FactsRetracted += f.facts[id]
		out.Evidence += f.facts[id]
		delete(f.facts, id)
	}
	if purge {
		out.PurgedVersions = 1
	}
	return out, nil
}

// Revised records the move from one revision to the next.
func (f *fakeDerived) Revised(_ context.Context, oldDoc, newDoc, _ string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revised = append(f.revised, [2]string{oldDoc, newDoc})
	return nil
}

// Counts returns the facts written for a document, and as many entities.
func (f *fakeDerived) Counts(_ context.Context, docID string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.facts[docID], f.facts[docID], nil
}

// fakeExtractor stands in for extraction: discovery proposes an ontology once it sees enough documents, and
// population writes one fact per chunk and marks the documents extracted.
type fakeExtractor struct {
	g          *Ingest
	d          *fakeDerived
	mu         sync.Mutex
	ontology   bool
	proposeAt  int
	failPop    string
	discovered [][]string
	populated  [][]string
	models     []*commonv1.Models
}

// HasOntology tells whether discovery proposed one yet.
func (f *fakeExtractor) HasOntology(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ontology, nil
}

// Discover proposes an ontology when it is shown enough documents.
func (f *fakeExtractor) Discover(_ context.Context, ids []string, m *commonv1.Models) (Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discovered = append(f.discovered, slices.Clone(ids))
	f.models = append(f.models, m)
	if f.proposeAt > 0 && len(ids) >= f.proposeAt {
		f.ontology = true
	}
	return Run{ID: "run_disc", Status: "done"}, nil
}

// Populate writes a fact per chunk of each document and marks it extracted.
func (f *fakeExtractor) Populate(ctx context.Context, ids []string, m *commonv1.Models) (Run, error) {
	f.mu.Lock()
	f.populated = append(f.populated, slices.Clone(ids))
	f.models = append(f.models, m)
	fail := f.failPop
	f.mu.Unlock()
	if fail != "" {
		return Run{ID: "run_pop", Status: "failed", Error: fail}, nil
	}
	for _, id := range ids {
		chunks, err := f.g.LoadChunks(ctx, id)
		if err != nil {
			return Run{}, err
		}
		f.d.mu.Lock()
		f.d.facts[id] = len(chunks) + 4
		f.d.mu.Unlock()
		if err := f.g.MarkExtracted(ctx, id); err != nil {
			return Run{}, err
		}
	}
	return Run{ID: "run_pop", Status: "done"}, nil
}

// env is a domain under test with its queue and fakes.
type env struct {
	g     *Ingest
	ctx   context.Context
	d     *fakeDerived
	x     *fakeExtractor
	w     *jobs.Worker
	blobs blob.Store
}

// open makes a domain over a fresh schema, with an ontology already in place.
func open(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Schema(t, store.Migrations(), Migrations())
	q := jobstest.Store(t)
	b, err := blob.NewFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDerived{facts: map[string]int{}}
	fx := &fakeExtractor{d: fd, ontology: true}
	g, err := Open(ctx, d, scope.Default, Options{Blobs: b, Jobs: q, Derived: fd, Extractor: fx})
	if err != nil {
		t.Fatal(err)
	}
	fx.g = g
	w := &jobs.Worker{Store: q, Kinds: []string{JobKind}, Handler: g.Handle, Concurrency: 1}
	return &env{g: g, ctx: ctx, d: fd, x: fx, w: w, blobs: b}
}

// drain runs the queue until nothing is left.
func (e *env) drain(t *testing.T) {
	t.Helper()
	for {
		n, err := e.w.RunOnce(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// drop accepts a file and reads it.
func (e *env) drop(t *testing.T, d Drop) UploadView {
	t.Helper()
	v, err := e.g.Accept(e.ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	e.drain(t)
	return must(e.g.Upload(e.ctx, v.ID))
}

// must panics on an error, which fails the test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// deref reads an optional value, its zero when nil.
func deref[T any](p *T) T {
	var z T
	if p == nil {
		return z
	}
	return *p
}

// check fails the test when any condition is false.
func check(t *testing.T, conds []bool, format string, args ...any) {
	t.Helper()
	for _, c := range conds {
		if !c {
			t.Fatalf(format, args...)
		}
	}
}

// all lists conditions for check.
func all(conds ...bool) []bool {
	return conds
}
