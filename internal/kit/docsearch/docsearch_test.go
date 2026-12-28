// The finder in front of stores that do not rank, against the contract of the document port, and two finders over one
// shared index.

package docsearch_test

import (
	"context"
	"sync"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docsearch"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents/documentstest"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// TestOver runs the contract on a store with a feed and on one that does the least.
func TestOver(t *testing.T) {
	for name, caps := range map[string]documents.Capabilities{
		"full":  {Revisions: true, Offsets: true, Feed: true},
		"least": {},
	} {
		t.Run(name, func(t *testing.T) {
			documentstest.Run(t, func(*testing.T) documentstest.Harness {
				m := documents.NewMemoryWith(caps)
				return documentstest.Harness{Store: docsearch.Over(m, docsearch.Options{}),
					Put: func(_ context.Context, s documents.Scope, ref, title, date, body string) (string, error) {
						return m.Put(s, documents.Input{SourceRef: ref, SourceType: "page", Title: title, Date: date,
							Body: body}), nil
					},
					Delete: func(_ context.Context, s documents.Scope, id string, purge bool) error {
						return m.Delete(s, id, purge)
					}}
			})
		})
	}
}

// shared is an index that several processes would write. It counts what is written.
type shared struct {
	*index.Local
	mu           sync.Mutex
	kept         map[string]search.State
	puts, builds int
}

// Put counts and passes on.
func (s *shared) Put(ctx context.Context, sc search.Scope, kind string, docs []search.Doc) error {
	s.puts++
	return s.Local.Put(ctx, sc, kind, docs)
}

// Replace counts and passes on.
func (s *shared) Replace(ctx context.Context, sc search.Scope, kind string, docs []search.Doc) error {
	s.builds++
	return s.Local.Replace(ctx, sc, kind, docs)
}

// State reads what was kept.
func (s *shared) State(_ context.Context, sc search.Scope, layer string) (search.State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.kept[sc.Key()+layer]
	return st, ok, nil
}

// Keep keeps a state.
func (s *shared) Keep(_ context.Context, sc search.Scope, layer string, st search.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept[sc.Key()+layer] = st
	return nil
}

// refresh brings a finder up to date.
func refresh(t *testing.T, f *docsearch.Finder) int {
	t.Helper()
	n, err := f.Refresh(context.Background(), scope.Default)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestTheIndexIsBuiltOnceAndThenFollowed checks that a second process takes over the index of the first, that a new
// document writes only its own rows, and that a deletion builds the index again.
func TestTheIndexIsBuiltOnceAndThenFollowed(t *testing.T) {
	m, ix := documents.NewMemory(), &shared{Local: index.NewLocal(), kept: map[string]search.State{}}
	put := func(ref, body string) string {
		return m.Put(scope.Default, documents.Input{SourceRef: ref, Title: ref, Body: body})
	}
	put("a", "one\n\ntwo")
	first := docsearch.New(m, docsearch.Options{Index: ix})
	second := docsearch.New(m, docsearch.Options{Index: ix})
	if n := refresh(t, first); n != 3 || ix.builds != 2 {
		t.Fatalf("the first build wrote %d rows in %d builds", n, ix.builds)
	}
	if n := refresh(t, second); n != 0 || ix.builds != 2 || ix.puts != 0 {
		t.Fatalf("a second process wrote %d rows", n)
	}
	id := put("b", "three")
	if n := refresh(t, second); n != 2 || ix.builds != 2 {
		t.Fatalf("a new document wrote %d rows, %d builds", n, ix.builds)
	}
	if n := refresh(t, first); n != 0 {
		t.Fatalf("the first process wrote %d rows again", n)
	}
	if err := m.Delete(scope.Default, id, false); err != nil {
		t.Fatal(err)
	}
	if n := refresh(t, first); n != 3 || ix.builds != 4 {
		t.Fatalf("a deletion left %d rows, %d builds", n, ix.builds)
	}
}
