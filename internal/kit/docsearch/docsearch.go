// Package docsearch ranks the passages and documents of a document store (ports/documents) with an index
// (ports/search). It is the search half of the document layer: it needs no model and knows nothing of what is read
// out of documents. Core's own store is searched through it, and so is any other store that cannot rank by itself.
//
// The index follows the store. Before a search the store's version is compared with the one the index was built from.
// When they differ the change feed says which documents to write again, and without a feed all of them are. The
// embedder is a hash of words unless another is given.
package docsearch

import (
	"context"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// recheck is how long this process trusts what it knows of an index that others write too.
const recheck = 2 * time.Second

// pastKept is how many indexes of an earlier moment are kept in memory.
const pastKept = 4

// Options are the seams of a Finder. Every one may be left out.
type Options struct {
	// Index holds the projected passages (the memory of the process).
	Index search.Index
	// DB lets processes that share an index take turns writing it.
	DB db.DB
	// Embedder makes the vectors in the scope of the context (a hash of words).
	Embedder func(ctx context.Context) (index.Embedder, error)
}

// Finder searches one document store.
type Finder struct {
	st   documents.Store
	o    Options
	mu   sync.Mutex
	at   map[scope.Scope]*standing
	past []*pastIndex
}

// standing is where the index of one scope stands. mu is held while it is brought up to date.
type standing struct {
	search.State
	mu      sync.Mutex
	built   bool
	checked time.Time
}

// pastIndex is an index of the documents as they were known at an earlier moment.
type pastIndex struct {
	key string
	ix  *index.Local
}

// New makes a finder over a store.
func New(st documents.Store, o Options) *Finder {
	if o.Index == nil {
		o.Index = index.NewLocal()
	}
	if o.Embedder == nil {
		o.Embedder = func(context.Context) (index.Embedder, error) { return index.NewHashEmbedder(0), nil }
	}
	return &Finder{st: st, o: o, at: map[scope.Scope]*standing{}}
}

// ranker is a store with a finder in front of it.
type ranker struct {
	documents.Store
	*Finder
}

var _ documents.Indexed = ranker{}

// Over makes a store that ranks out of one that does not. A store that ranks by itself is returned as it is.
func Over(st documents.Store, o Options) documents.Store {
	if st.Capabilities().Search {
		return st
	}
	return ranker{Store: st, Finder: New(st, o)}
}

// Capabilities are those of the store, and search.
func (r ranker) Capabilities() documents.Capabilities {
	c := r.Store.Capabilities()
	c.Search = true
	return c
}

// Search ranks with the finder.
func (r ranker) Search(ctx context.Context, s documents.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	return r.Finder.Search(ctx, s, q)
}

// standingOf returns where a scope stands, creating it.
func (f *Finder) standingOf(s scope.Scope) *standing {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at[s] == nil {
		f.at[s] = &standing{}
	}
	return f.at[s]
}
