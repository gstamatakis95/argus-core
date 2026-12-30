// Docsearch ranks the passages and documents of a document store (ports/documents) with an index
// (ports/search). It is the search half of the document layer: it needs no model and knows nothing of what is read
// out of documents. Core's own store is searched through it, and so is any other store that cannot rank by itself.
//
// The index follows the store. Before a search the store's version is compared with the one the index was built from.
// When they differ the change feed says which documents to write again, and without a feed all of them are. The
// embedder is a hash of words unless another is given.

package docs

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// recheck is how long this process trusts what it knows of an index that others write too.
const recheck = 2 * time.Second

// pastKept is how many indexes of an earlier moment are kept in memory.
const pastKept = 4

// FinderOptions are the seams of a Finder. Every one may be left out.
type FinderOptions struct {
	// Index holds the projected passages (the memory of the process).
	Index search.Index
	// DB lets processes that share an index take turns writing it.
	DB db.DB
	// Embedder makes the vectors in the scope of the context (a hash of words).
	Embedder func(ctx context.Context) (Embedder, error)
}

// Finder searches one document store.
type Finder struct {
	st   documents.Store
	o    FinderOptions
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
	ix  *LocalIndex
}

// NewFinder makes a finder over a store.
func NewFinder(st documents.Store, o FinderOptions) *Finder {
	if o.Index == nil {
		o.Index = NewLocalIndex()
	}
	if o.Embedder == nil {
		o.Embedder = func(context.Context) (Embedder, error) { return NewHashEmbedder(0), nil }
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
func Over(st documents.Store, o FinderOptions) documents.Store {
	if st.Capabilities().Search {
		return st
	}
	return ranker{Store: st, Finder: NewFinder(st, o)}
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

// Keeping the index behind the store: what changed is asked of the store's feed, and only the documents named there
// are written again. A deletion, a text that changed behind its id, a store without a feed and a long list of changes
// all end in a full build, because the passages that went cannot be named.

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
func (f *Finder) refresh(ctx context.Context, s scope.Scope, emb Embedder) (int, error) {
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
func (st *standing) current(version string, emb Embedder) bool {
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
func (f *Finder) catchUp(ctx context.Context, s scope.Scope, emb Embedder, st *standing, now string) (int,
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
func (f *Finder) write(ctx context.Context, s scope.Scope, emb Embedder, ids []string) (int, error) {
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
func (f *Finder) build(ctx context.Context, s scope.Scope, emb Embedder, st *standing) (map[string]int, error) {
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
func (f *Finder) project(ctx context.Context, s scope.Scope, emb Embedder, ids []string, at documents.At) (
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
func (f *Finder) pastOf(ctx context.Context, s scope.Scope, emb Embedder, at documents.At) (search.Index, error) {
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
	ix := NewLocalIndex()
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

// Ranking: a question becomes one request to the index, and what the index returns becomes hits, joined by reciprocal
// rank.

// methods maps the names of the document port to those of the index port.
var methods = map[string]string{documents.Lexical: "bm25", documents.Vector: "vector"}

// Search ranks the passages or the documents of a scope for a text.
func (f *Finder) Search(ctx context.Context, s documents.Scope, q documents.SearchQuery) ([]documents.Hit, error) {
	out := []documents.Hit{}
	text := strings.TrimSpace(q.Text)
	if text == "" || (q.DocIDs != nil && len(q.DocIDs) == 0) {
		return out, nil
	}
	ctx = scope.With(ctx, s)
	emb, err := f.o.Embedder(ctx)
	if err != nil {
		return nil, err
	}
	ix, err := f.indexFor(ctx, s, emb, q.At, q.Since != "")
	if err != nil {
		return nil, err
	}
	iq, err := request(ctx, emb, text, q)
	if err != nil {
		return nil, err
	}
	got, err := ix.Rank(ctx, s, iq)
	if err != nil {
		return nil, err
	}
	return documents.Cut(hits(got, q), 0, q.Limit), nil
}

// indexFor is the index for the time asked about, up to date. The index of now also answers for a valid time, since its
// rows say when they hold.
func (f *Finder) indexFor(ctx context.Context, s scope.Scope, emb Embedder, at documents.At,
	since bool) (search.Index, error) {
	if at.Recorded != "" {
		if since {
			at.Valid = ""
		}
		return f.pastOf(ctx, s, emb, at)
	}
	_, err := f.refresh(ctx, s, emb)
	return f.o.Index, err
}

// request is the question as the index port asks it.
func request(ctx context.Context, emb Embedder, text string, q documents.SearchQuery) (search.Query, error) {
	iq := search.Query{Kind: "chunks", Text: text, Size: cmp.Or(q.Pool, 50), Filters: map[string]any{},
		Vectors: q.Vectors}
	var err error
	if iq.When, err = holding(q); err != nil {
		return iq, err
	}
	idField := "doc_id"
	if q.Whole {
		iq.Kind, idField = "documents", "id"
	}
	if q.DocIDs != nil {
		iq.Filters[idField] = q.DocIDs
	}
	if q.SourceType != "" {
		iq.Filters["source_type"] = q.SourceType
	}
	for _, m := range q.Methods {
		iq.Methods = append(iq.Methods, cmp.Or(methods[m], m))
	}
	if !search.HasVector(iq.Kind) || !iq.Wants("vector") {
		return iq, nil
	}
	vs, err := emb.Embed(ctx, []string{text})
	if err != nil {
		return iq, err
	}
	iq.Vec = vs[0]
	return iq, nil
}

// holding is when what is found must hold: at a moment, or at some time in a period. The index of a past moment was
// made for the valid time asked about, unless that is a period.
func holding(q documents.SearchQuery) (search.When, error) {
	switch {
	case q.Since != "":
		return search.When{ValidFrom: q.Since, ValidTo: q.At.Valid}.Norm()
	case q.At.Recorded == "":
		return search.When{ValidAt: q.At.Valid}.Norm()
	}
	return search.When{}, nil
}

// hits joins the lists of an index by reciprocal rank, ties by id.
func hits(got search.Ranked, q documents.SearchQuery) []documents.Hit {
	at := map[string]map[string]documents.Placed{}
	sum := map[string]float64{}
	var ids []string
	for _, m := range got.Order {
		for i, id := range got.Lists[m] {
			if at[id] == nil {
				at[id] = map[string]documents.Placed{}
				ids = append(ids, id)
			}
			at[id][m] = documents.Placed{Score: got.Scores[m][id], Rank: i + 1}
			sum[id] += 1 / float64(RRFK+i+1)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(sum[b], sum[a]), cmp.Compare(a, b)) })
	out := make([]documents.Hit, len(ids))
	for i, id := range ids {
		out[i] = hitOf(got.Docs[id], q)
		out[i].Score, out[i].Methods = sum[id], at[id]
	}
	return out
}

// hitOf reads a projected passage or document back.
func hitOf(d search.Doc, q documents.SearchQuery) documents.Hit {
	doc := documents.Document{ID: d.Str("id"), Title: d.Str("title"), SourceRef: d.Str("source_ref"),
		SourceType: d.Str("source_type"), Revision: number(d, "revision"), Date: d.Str("date"),
		Period:    documents.Period{From: d.Str("valid_from"), To: d.Str("valid_to")},
		CreatedAt: d.Str("created_at"), Readers: d.Strings("readers"), Body: d.Str("body")}
	h := documents.Hit{Document: doc}
	if q.Vectors {
		h.Vector = d.Vector()
	}
	if q.Whole {
		return h
	}
	h.Document.ID = d.Str("doc_id")
	h.Passage = &documents.Passage{ID: d.Str("id"), DocID: d.Str("doc_id"), Idx: number(d, "idx"),
		Start: number(d, "start"), End: number(d, "end"), Text: d.Str("text")}
	return h
}

// number reads a whole number, also one that has been through JSON.
func number(d search.Doc, k string) int {
	switch v := d[k].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// What the index holds of a document and of a passage.

// DocumentRow projects a document.
func DocumentRow(d documents.Document) search.Doc {
	out := about(d)
	out["id"], out["body"], out["length"] = d.ID, d.Body, len([]rune(d.Body))
	return out
}

// PassageRow projects a passage with what is known of its document.
func PassageRow(d documents.Document, p documents.Passage) search.Doc {
	out := about(d)
	out["id"], out["doc_id"], out["idx"] = p.ID, p.DocID, p.Idx
	out["start"], out["end"], out["text"] = p.Start, p.End, p.Text
	if p.TableHeader != "" {
		out["table_header"] = p.TableHeader
	}
	return out
}

// about is what both rows say of a document. One that was cancelled before it began is found no more than an older
// revision is.
func about(d documents.Document) search.Doc {
	status := "current"
	if d.Superseded {
		status = "superseded"
	}
	out := search.Doc{"title": d.Name(), "source_type": d.SourceType, "source_ref": d.SourceRef, "status": status,
		"revision": d.Revision, "date": basic.NilIfBlank(d.Date),
		"created_at": basic.NilIfBlank(search.ISO(d.CreatedAt))}
	if len(d.Readers) > 0 {
		out["readers"] = d.Readers
	}
	from, to := d.Start(), d.Period.Until()
	if d.Never() {
		out["status"], to = "superseded", from
	}
	maps.Copy(out, Times(search.Doc{"created_at": d.CreatedAt, "valid_from": from, "valid_to": to}))
	return out
}
