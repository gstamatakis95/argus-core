// Package docs is how the knowledge layer reads documents: any document store (ports/documents) bound to the scope
// and the point in time that the context carries. It also keeps out what the knowledge layer may not use yet: a
// document with a list of readers, because facts read out of it would be shown to everyone.
package docs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Reader reads documents in the context's scope as of the context's view.
type Reader struct {
	Store documents.Store
}

// at is the time the context looks at.
func at(ctx context.Context) documents.At {
	if p := store.ViewOf(ctx); p != nil {
		return documents.At{Valid: p.ValidAt, Recorded: p.TxAt}
	}
	return documents.At{}
}

// Get reads one document with its body and segments, documents.ErrNotFound when there is none to read.
func (r Reader) Get(ctx context.Context, id string) (*documents.Document, error) {
	d, err := r.Store.Get(ctx, scope.Of(ctx), id, at(ctx))
	if err == nil && len(d.Readers) > 0 {
		return nil, fmt.Errorf("%w: %s is not open to everyone in the namespace", documents.ErrNotFound, id)
	}
	return d, err
}

// List reads documents without their segments.
func (r Reader) List(ctx context.Context, q documents.Query) ([]documents.Document, error) {
	q.At = at(ctx)
	got, err := r.Store.List(ctx, scope.Of(ctx), q)
	if err != nil {
		return nil, err
	}
	out := got[:0]
	for _, d := range got {
		if len(d.Readers) == 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

// walled names a store and a scope of it.
type walled struct {
	store documents.Store
	scope scope.Scope
}

// wall is what was found out about the documents of a scope at one version of them: whether any has a list of readers.
type wall struct {
	version string
	up      bool
}

// walls holds the last wall of every scope. A Reader is a value that is copied, so it cannot keep them itself.
var walls sync.Map

// Count says how many documents a query selects, of those List returns. The store counts them, unless some document of
// the scope has a list of readers. The store has no question for that, so it is found out by listing, once per version
// of the documents. A count about the past always lists.
func (r Reader) Count(ctx context.Context, q documents.Query) (int, error) {
	q.At, q.Offset, q.Limit, q.Body = at(ctx), 0, 0, false
	if !q.At.Now() || !reflect.TypeOf(r.Store).Comparable() {
		return r.listed(ctx, q)
	}
	version, err := r.Version(ctx)
	if err != nil {
		return 0, err
	}
	key := walled{r.Store, scope.Of(ctx)}
	w, ok := walls.Load(key)
	if !ok || w.(wall).version != version {
		all, err := r.Store.List(ctx, key.scope, documents.Query{})
		if err != nil {
			return 0, err
		}
		w = wall{version, slices.ContainsFunc(all, func(d documents.Document) bool { return len(d.Readers) > 0 })}
		walls.Store(key, w)
	}
	if w.(wall).up {
		return r.listed(ctx, q)
	}
	return r.Store.Count(ctx, key.scope, q)
}

// listed counts what List returns.
func (r Reader) listed(ctx context.Context, q documents.Query) (int, error) {
	got, err := r.List(ctx, q)
	return len(got), err
}

// Passages reads the passages of documents, nil for every document, each with the header row of a table it goes on
// with. A document List leaves out has none.
func (r Reader) Passages(ctx context.Context, docIDs []string, segments bool) ([]documents.Passage, error) {
	open, err := r.List(ctx, documents.Query{IDs: docIDs})
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(open))
	for _, d := range open {
		ids[d.ID] = true
	}
	got, err := r.Store.Passages(ctx, scope.Of(ctx), documents.PassageQuery{DocIDs: docIDs, Segments: segments,
		At: at(ctx)})
	if err != nil {
		return nil, err
	}
	got = slices.DeleteFunc(got, func(p documents.Passage) bool { return !ids[p.DocID] })
	ps := make([]*documents.Passage, len(got))
	for i := range got {
		ps[i] = &got[i]
	}
	return got, r.withHeaders(ctx, ps)
}

// Documents reads documents by id, without their bodies. Ids that do not exist are left out.
func (r Reader) Documents(ctx context.Context, ids []string) (map[string]documents.Document, error) {
	out := map[string]documents.Document{}
	if len(ids) == 0 {
		return out, nil
	}
	got, err := r.List(ctx, documents.Query{IDs: ids})
	for _, d := range got {
		out[d.ID] = d
	}
	return out, err
}

// Version changes whenever any document of the scope does.
func (r Reader) Version(ctx context.Context) (string, error) {
	return r.Store.Version(ctx, scope.Of(ctx))
}

// Changes lists what happened to the documents after a cursor.
func (r Reader) Changes(ctx context.Context, after string, limit int) ([]documents.Change, error) {
	return r.Store.Changes(ctx, scope.Of(ctx), after, limit)
}

// Compare lists what happened since documents were seen, for a store without a feed.
func (r Reader) Compare(ctx context.Context, seen map[string]documents.Seen) ([]documents.Change, error) {
	return documents.Compare(ctx, r.Store, scope.Of(ctx), seen)
}

// Search ranks passages, or whole documents, for a text. A store that does not rank is put behind a finder when the
// process is wired (internal/kit/docsearch).
func (r Reader) Search(ctx context.Context, q documents.SearchQuery) ([]documents.Hit, error) {
	q.At = at(ctx)
	got, err := r.Store.Search(ctx, scope.Of(ctx), q)
	if err != nil {
		return nil, err
	}
	out := got[:0]
	var ps []*documents.Passage
	for _, h := range got {
		if len(h.Document.Readers) > 0 {
			continue
		}
		out = append(out, h)
		if h.Passage != nil {
			ps = append(ps, h.Passage)
		}
	}
	return out, r.withHeaders(ctx, ps)
}

// Refresh brings the store's search index up to date and says how many documents it wrote, none for a store that
// looks after its index itself.
func (r Reader) Refresh(ctx context.Context) (int, error) {
	if x, ok := r.Store.(documents.Indexed); ok {
		return x.Refresh(ctx, scope.Of(ctx))
	}
	return 0, nil
}

// Indexed counts what the store's search index holds by kind, nil when the store does not say.
func (r Reader) Indexed(ctx context.Context) (map[string]int, error) {
	if x, ok := r.Store.(documents.Indexed); ok {
		return x.Counts(ctx, scope.Of(ctx))
	}
	return nil, nil
}

// Reindex builds the store's search index again, for a store that lets others do so.
func (r Reader) Reindex(ctx context.Context) (map[string]int, error) {
	if x, ok := r.Store.(documents.Indexed); ok {
		return x.Reindex(ctx, scope.Of(ctx))
	}
	return nil, nil
}
