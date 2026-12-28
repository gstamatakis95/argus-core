// Keeping the index behind the store: what changed is asked of the store's feed, and only the documents named there
// are written again. A deletion, a text that changed behind its id, a store without a feed and a long list of changes
// all end in a full build, because the passages that went cannot be named.

package docsearch

import (
	"context"
	"errors"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

const (
	page    = 500 // changes read at a time
	mostPut = 200 // documents written one by one before a full build is cheaper
)

// Refresh brings the index of a scope up to date and says how many projected documents it wrote.
func (f *Finder) Refresh(ctx context.Context, s documents.Scope) (int, error) {
	ctx = scope.With(ctx, s)
	emb, err := f.o.Embedder(ctx)
	if err != nil {
		return 0, err
	}
	return f.refresh(ctx, s, emb)
}

// Counts brings the index up to date and says how many documents and passages it holds.
func (f *Finder) Counts(ctx context.Context, s documents.Scope) (map[string]int, error) {
	if _, err := f.Refresh(ctx, s); err != nil {
		return nil, err
	}
	all, err := f.o.Index.Counts(ctx, s)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, k := range search.DocumentKinds {
		out[k] = all[k]
	}
	return out, nil
}

// Reindex builds the index of a scope again.
func (f *Finder) Reindex(ctx context.Context, s documents.Scope) (map[string]int, error) {
	ctx = scope.With(ctx, s)
	emb, err := f.o.Embedder(ctx)
	if err != nil {
		return nil, err
	}
	st := f.standingOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	var out map[string]int
	err = f.exclusive(ctx, s, func(ctx context.Context) error {
		out, err = f.build(ctx, s, emb, st)
		return err
	})
	return out, err
}

// refresh compares the store with the index and writes what differs. It costs one question to the store when nothing
// does.
func (f *Finder) refresh(ctx context.Context, s scope.Scope, emb index.Embedder) (int, error) {
	st := f.standingOf(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	now, err := f.st.Version(ctx, s)
	if err != nil {
		return 0, err
	}
	_, shared := f.o.Index.(search.Keeper)
	if st.current(now, emb) && (!shared || time.Since(st.checked) < recheck) {
		return 0, nil
	}
	n := 0
	err = f.exclusive(ctx, s, func(ctx context.Context) error {
		if err := f.load(ctx, s, st); err != nil || st.current(now, emb) {
			return err
		}
		n, err = f.catchUp(ctx, s, emb, st, now)
		return err
	})
	return n, err
}

// current tells whether the index was built from this version of the store with this embedder.
func (st *standing) current(version string, emb index.Embedder) bool {
	return st.built && st.Sources == version && st.Embedder == emb.Name()
}

// exclusive runs fn, for a shared index under a database lock of the scope, so that processes take turns writing.
func (f *Finder) exclusive(ctx context.Context, s scope.Scope, fn func(ctx context.Context) error) error {
	if _, shared := f.o.Index.(search.Keeper); !shared || f.o.DB == nil {
		return fn(ctx)
	}
	return f.o.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "argus_index:"+search.DocumentLayer+":"+s.Key(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// load takes over the state that a shared index keeps.
func (f *Finder) load(ctx context.Context, s scope.Scope, st *standing) error {
	k, shared := f.o.Index.(search.Keeper)
	if !shared {
		return nil
	}
	got, ok, err := k.State(ctx, s, search.DocumentLayer)
	if err != nil {
		return err
	}
	st.State, st.built, st.checked = got, ok, time.Now()
	return nil
}

// save keeps the state beside the documents of a shared index, except for a visit to a scope that nobody made.
func (f *Finder) save(ctx context.Context, s scope.Scope, st *standing, next search.State) error {
	if k, shared := f.o.Index.(search.Keeper); shared && !scope.Visiting(ctx) {
		if err := k.Keep(ctx, s, search.DocumentLayer, next); err != nil {
			return err
		}
	}
	st.State, st.built, st.checked = next, true, time.Now()
	return nil
}

// catchUp writes what changed since the index was last written, or all of it.
func (f *Finder) catchUp(ctx context.Context, s scope.Scope, emb index.Embedder, st *standing, now string) (int,
	error) {
	if st.built && st.Embedder == emb.Name() {
		put, last, few, err := f.changes(ctx, s, st.Cursor)
		if err != nil {
			return 0, err
		}
		if few {
			next := st.State
			next.Cursor, next.Sources = last, now
			n, err := f.write(ctx, s, emb, put)
			if err != nil {
				return n, err
			}
			return n, f.save(ctx, s, st, next)
		}
	}
	got, err := f.build(ctx, s, emb, st)
	n := 0
	for _, k := range got {
		n += k
	}
	return n, err
}

// changes are the documents put since a cursor and the last cursor read. few is false when a full build is needed.
func (f *Finder) changes(ctx context.Context, s scope.Scope, after string) (put []string, last string, few bool,
	err error) {
	last = after
	for {
		got, err := f.st.Changes(ctx, s, last, page)
		if errors.Is(err, documents.ErrUnsupported) {
			return nil, after, false, nil
		}
		if err != nil {
			return nil, after, false, err
		}
		for _, c := range got {
			last = c.Cursor
			if c.Kind == documents.Deleted || c.Previous == c.DocID || len(put) > mostPut {
				return nil, after, false, nil
			}
			put = append(put, c.DocID)
			if c.Previous != "" {
				put = append(put, c.Previous)
			}
		}
		if len(got) < page {
			return put, last, true, nil
		}
	}
}

// write projects documents and their passages again.
func (f *Finder) write(ctx context.Context, s scope.Scope, emb index.Embedder, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	got, err := f.project(ctx, s, emb, ids, documents.At{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, kind := range search.DocumentKinds {
		if err := f.o.Index.Put(ctx, s, kind, got[kind]); err != nil {
			return n, err
		}
		n += len(got[kind])
	}
	return n, nil
}

// build projects every document. The version and the end of the feed are read first, so what is stored meanwhile is
// seen as a change next time.
func (f *Finder) build(ctx context.Context, s scope.Scope, emb index.Embedder, st *standing) (map[string]int, error) {
	next := search.State{Embedder: emb.Name(), BuiltAt: bitemporal.Today()}
	var err error
	if next.Sources, err = f.st.Version(ctx, s); err != nil {
		return nil, err
	}
	if next.Cursor, err = f.end(ctx, s, st.Cursor); err != nil {
		return nil, err
	}
	got, err := f.project(ctx, s, emb, nil, documents.At{})
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, kind := range search.DocumentKinds {
		if err := f.o.Index.Replace(ctx, s, kind, got[kind]); err != nil {
			return nil, err
		}
		out[kind] = len(got[kind])
	}
	return out, f.save(ctx, s, st, next)
}

// end is the last cursor of the feed, empty for a store without one.
func (f *Finder) end(ctx context.Context, s scope.Scope, after string) (string, error) {
	for {
		got, err := f.st.Changes(ctx, s, after, page)
		if errors.Is(err, documents.ErrUnsupported) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if len(got) > 0 {
			after = got[len(got)-1].Cursor
		}
		if len(got) < page {
			return after, nil
		}
	}
}

// project makes the index documents of the named documents, or of all, as they were known at a time.
func (f *Finder) project(ctx context.Context, s scope.Scope, emb index.Embedder, ids []string, at documents.At) (
	map[string][]search.Doc, error) {
	docs, err := f.st.List(ctx, s, documents.Query{IDs: ids, Body: true, At: at})
	if err != nil {
		return nil, err
	}
	passages, err := f.st.Passages(ctx, s, documents.PassageQuery{DocIDs: ids, At: at})
	if err != nil {
		return nil, err
	}
	out := map[string][]search.Doc{}
	by := map[string]documents.Document{}
	for _, d := range docs {
		by[d.ID] = d
		out["documents"] = append(out["documents"], DocumentRow(d))
	}
	var texts []string
	for _, p := range passages {
		if d, ok := by[p.DocID]; ok {
			out["chunks"] = append(out["chunks"], PassageRow(d, p))
			texts = append(texts, p.Text)
		}
	}
	if len(texts) == 0 {
		return out, nil
	}
	vs, err := emb.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	for i := range min(len(vs), len(texts)) {
		out["chunks"][i]["vector"] = vs[i]
	}
	return out, nil
}

// pastOf is an index in memory of the documents as they were known at an earlier moment.
func (f *Finder) pastOf(ctx context.Context, s scope.Scope, emb index.Embedder, at documents.At) (search.Index, error) {
	version, err := f.st.Version(ctx, s)
	if err != nil {
		return nil, err
	}
	key := s.Key() + "|" + at.Valid + "|" + at.Recorded + "|" + emb.Name() + "|" + version
	f.mu.Lock()
	for _, p := range f.past {
		if p.key == key {
			f.mu.Unlock()
			return p.ix, nil
		}
	}
	f.mu.Unlock()
	got, err := f.project(ctx, s, emb, nil, at)
	if err != nil {
		return nil, err
	}
	ix := index.NewLocal()
	for kind, docs := range got {
		if err := ix.Put(ctx, s, kind, docs); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.past = append(f.past, &pastIndex{key: key, ix: ix})
	f.past = f.past[max(0, len(f.past)-pastKept):]
	return ix, nil
}
