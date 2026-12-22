// Test helpers: a domain over a fresh schema with a folder for the bytes and a queue in its own schema.

package ingest

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs"
	"github.com/gstamatakis95/argus-core/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/blob"
)

// env is a domain under test with its queue and fakes.
type env struct {
	g     *Ingest
	ctx   context.Context
	w     *jobs.Worker
	blobs blob.Store
}

// open makes a domain over a fresh schema.
func open(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Schema(t, store.Migrations(), Migrations())
	q := jobstest.Store(t)
	b, err := blob.NewFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g, err := Open(ctx, d, scope.Default, Options{Blobs: b, Jobs: q})
	if err != nil {
		t.Fatal(err)
	}
	w := &jobs.Worker{Store: q, Kinds: []string{JobKind}, Handler: g.Handle, Concurrency: 1}
	return &env{g: g, ctx: ctx, w: w, blobs: b}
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
