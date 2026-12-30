// The documents of a scope as the groups are made from them. They stay in memory with their wordings, not with their
// texts. When documents come or go, only those are read from the tables, and only the families of their wordings are
// worked out again.

package clusters

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// mostHeld is how many documents of all scopes together stay in memory, with their labels.
	mostHeld = 3_000_000
	// rowsAtOnce is how many rows are read from the tables at a time.
	rowsAtOnce = 5000
	// near is the distance under which wordings count as one when topics are made.
	near = 0.3
)

// shelf holds the corpus of one scope. Its lock is held while the corpus is made or asked, so that a scope is worked
// out once however many people look.
type shelf struct {
	mu   sync.Mutex
	c    *corpus
	used time.Time // under the lock of the service
	size int
}

// entry is a document of a corpus.
type entry struct {
	id      string // empty for one that is gone
	stamp   string
	taken   int64 // when the document store took it in, in microseconds
	wording int
	step    int64 // the write that brought it here
	about   int64 // the day it is about, in microseconds, 0 without one
}

// corpus is the documents of a scope up to a step, with their wordings.
type corpus struct {
	epoch  string
	step   int64
	chosen string // the algorithm for topics

	docs     []entry
	at       map[string]int // the place of a document
	number   map[string]int // of a wording
	keys     []string       // the wording with a number
	holds    []int          // how many documents have a wording
	idle     []int          // wordings that may have none any more
	wordings grouping.Collection

	snapshot
	topicer grouping.Topicer
	read    map[string]grouping.Vector // what the model read, by document
	model   string
	dims    int
	fits    map[string]*fit
	labels  map[string]*labelled // by choice, what is known of groups that are there already
	split   *split               // set for the corpus of some groups only
}

// snapshot is what is worked out from the wordings at a step.
type snapshot struct {
	forest *grouping.Forest
	newest []int // the newest document of each leaf
	df     []int // in how many documents each word is
	// Topics are made of points, wordings that are nearly the same.
	base    []grouping.Group
	pointOf []int            // of each leaf
	words   *grouping.Points // the points as vectors of words, made when needed
	views   map[seenBy]*grouped
	parts   map[string]*corpus // the corpus split into groups that are there already, by how
	trials  map[pb.By][]grouping.Trial
}

// newCorpus starts without documents.
func newCorpus(ctx context.Context, epoch string) (*corpus, error) {
	how, _, err := patterner(ctx)
	if err != nil {
		return nil, err
	}
	return &corpus{epoch: epoch, at: map[string]int{}, number: map[string]int{}, wordings: how.Open(),
		read: map[string]grouping.Vector{}, fits: map[string]*fit{}, labels: map[string]*labelled{}}, nil
}

// withCorpus runs a piece of work on the corpus of the context's scope, as far as documents were taken in.
func (s *Service) withCorpus(ctx context.Context, st *store.Store, do func(c *corpus) error) error {
	h := s.shelfOf(st.Scope())
	h.mu.Lock()
	defer h.mu.Unlock()
	x, err := stateOf(ctx, st)
	if err != nil {
		return err
	}
	if x == nil {
		x = &state{}
	}
	if h.c == nil || h.c.epoch != x.epoch {
		if h.c, err = newCorpus(ctx, x.epoch); err != nil {
			return err
		}
	}
	c := h.c
	if c.step < x.step || c.forest == nil {
		loading, done := telemetry.Work(ctx, "clusters", "load")
		err := c.pull(loading, st, x.step)
		if err != nil {
			h.c = nil
			done(err)
			return err
		}
		c.work()
		done(nil)
	}
	if err := c.choose(ctx); err != nil {
		return err
	}
	err = do(c)
	s.makeRoom(h, c.size())
	return err
}

// shelfOf is the shelf of a scope.
func (s *Service) shelfOf(sc scope.Scope) *shelf {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[scope.Scope]*shelf{}
	}
	h := s.held[sc]
	if h == nil {
		h = &shelf{}
		s.held[sc] = h
	}
	h.used = time.Now()
	return h
}

// makeRoom notes the size of a corpus and drops those that nobody looked at for the longest time.
func (s *Service) makeRoom(h *shelf, size int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.size == size {
		return
	}
	h.size = size
	for {
		all, oldest := 0, scope.Scope{}
		var least *shelf
		for sc, x := range s.held {
			all += x.size
			if x != h && (least == nil || x.used.Before(least.used)) {
				least, oldest = x, sc
			}
		}
		if all <= mostHeld || least == nil {
			telemetry.Gauge("argus.clusters.held", float64(all), nil)
			return
		}
		delete(s.held, oldest)
	}
}

// choose takes the algorithm for topics that the settings name now.
func (c *corpus) choose(ctx context.Context) error {
	spec := kset.Algorithm(ctx, grouping.Topics.Name())
	raw, err := json.Marshal(spec)
	if err != nil || c.chosen == string(raw) {
		return err
	}
	if c.topicer, err = grouping.Topics.Build(struct{}{}, spec, nil); err != nil {
		return err
	}
	if c.chosen != "" {
		c.forget()
		c.fits, c.trials = map[string]*fit{}, map[pb.By][]grouping.Trial{}
	}
	c.chosen = string(raw)
	return nil
}

// pull reads the rows up to a step that are not in the corpus.
func (c *corpus) pull(ctx context.Context, st *store.Store, step int64) error {
	from, id := c.step, ""
	for {
		rows, err := st.Rows(ctx, places, store.Query{Where: expr.And(expr.Le("step", step), rowsAfter(from, id)),
			Order: []expr.Order{expr.Asc("step"), expr.Asc("id")}, Limit: rowsAtOnce})
		if err != nil {
			return err
		}
		words, err := c.unknown(ctx, st, rows)
		if err != nil {
			return err
		}
		for _, r := range rows {
			c.put(r, words)
		}
		c.dropIdle()
		if len(rows) < rowsAtOnce {
			c.step = step
			return nil
		}
		last := rows[len(rows)-1]
		from, id = store.Int(last, "step"), store.Str(last, "id")
	}
}

// rowsAfter are the rows after one, in the order of their step and id. The lower bound of step says nothing new, but
// with it Postgres starts at the right place of the index. Without it, every page goes over all rows before it again.
func rowsAfter(step int64, id string) expr.Expr {
	return expr.And(expr.Ge("step", step),
		expr.Or(expr.Gt("step", step), expr.And(expr.Eq("step", step), expr.Gt("id", id))))
}

// unknown reads the wordings of rows that the corpus does not have.
func (c *corpus) unknown(ctx context.Context, st *store.Store, rows []store.Row) (map[string]string, error) {
	need := map[string]bool{}
	for _, r := range rows {
		if w := store.Str(r, "wording"); w != "" {
			if _, ok := c.number[w]; !ok {
				need[w] = true
			}
		}
	}
	out := make(map[string]string, len(need))
	for some := range slices.Chunk(sortedKeys(need), pageSize) {
		got, err := st.Rows(ctx, wordings, store.Query{Where: expr.In("id", some...)})
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			out[store.Str(r, "id")] = store.Str(r, "words")
		}
	}
	return out, nil
}

// put takes in the row of a document. When its wording is not there any more, a later step has the document again.
func (c *corpus) put(r store.Row, words map[string]string) {
	id, key := store.Str(r, "id"), store.Str(r, "wording")
	if i, ok := c.at[id]; ok {
		c.docs[i].id = ""
		c.hold(c.docs[i].wording, -1)
		delete(c.at, id)
		if c.docs[i].stamp != store.Str(r, "stamp") {
			delete(c.read, id)
		}
	}
	if key == "" {
		return
	}
	n, ok := c.number[key]
	if !ok {
		w, ok := words[key]
		if !ok {
			return
		}
		n = c.wordings.Add(w)
		c.number[key], c.keys, c.holds = n, append(c.keys, key), append(c.holds, 0)
	}
	c.hold(n, 1)
	c.at[id] = len(c.docs)
	c.docs = append(c.docs, entry{id, store.Str(r, "stamp"), bitemporal.Moment(store.Str(r, "taken")).UnixMicro(), n,
		store.Int(r, "step"), dayOf(store.Str(r, "dated"))})
}

// dayOf reads the day that a document is about, 0 when there is none that can be read.
func dayOf(s string) int64 {
	t, err := time.Parse(time.DateOnly, s[:min(len(s), len(time.DateOnly))])
	if err != nil {
		return 0
	}
	return t.UnixMicro()
}

// hold counts one document more or less with a wording.
func (c *corpus) hold(wording, by int) {
	c.holds[wording] += by
	if c.holds[wording] == 0 {
		c.idle = append(c.idle, wording)
		return
	}
	c.wordings.Weigh(wording, c.holds[wording])
}

// dropIdle forgets the wordings that no document has any more. One that comes again is a new one.
func (c *corpus) dropIdle() {
	for _, w := range c.idle {
		if c.holds[w] == 0 && c.number[c.keys[w]] == w {
			c.wordings.Weigh(w, 0)
			delete(c.number, c.keys[w])
		}
	}
	c.idle = c.idle[:0]
	if len(c.docs) < 2*len(c.at)+pageSize {
		return
	}
	c.docs = slices.DeleteFunc(c.docs, func(d entry) bool { return d.id == "" })
	for i, d := range c.docs {
		c.at[d.id] = i
	}
}

// work works out what follows from the wordings.
func (c *corpus) work() { c.plant(c.wordings.Forest()) }

// plant works out what follows from a forest of the documents.
func (c *corpus) plant(f *grouping.Forest) {
	c.snapshot = snapshot{forest: f, df: f.Frequencies(), base: f.Cut(near), views: map[seenBy]*grouped{},
		parts: map[string]*corpus{}, trials: map[pb.By][]grouping.Trial{}, newest: make([]int, len(f.Leaves))}
	c.pointOf = leavesOf(f, c.base)
	for i := range c.newest {
		c.newest[i] = -1
	}
	for i := range c.docs {
		if l := c.leaf(i); l >= 0 && (c.newest[l] < 0 || c.newer(i, c.newest[l]) < 0) {
			c.newest[l] = i
		}
	}
}

// newer orders two documents, the newer one first.
func (c *corpus) newer(a, b int) int {
	x, y := c.docs[a], c.docs[b]
	return cmp.Or(cmp.Compare(y.taken, x.taken), cmp.Compare(x.id, y.id))
}

// bodies reads some documents with their texts, by id.
func (s *Service) bodies(ctx context.Context, ids []string) (map[string]documents.Document, error) {
	out := make(map[string]documents.Document, len(ids))
	for some := range slices.Chunk(ids, pageSize) {
		got, err := s.Docs.List(ctx, documents.Query{IDs: some, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range got {
			out[d.ID] = d
		}
	}
	return out, nil
}

// leavesOf is the group of each leaf.
func leavesOf(f *grouping.Forest, gs []grouping.Group) []int {
	of := make([]int, len(f.Leaves))
	for g := range gs {
		for _, l := range gs[g].Leaves {
			of[l] = g
		}
	}
	return of
}

// leaf is the leaf that a document is in, -1 for one that is not grouped.
func (c *corpus) leaf(doc int) int {
	switch {
	case c.split != nil:
		return c.split.leaf[doc]
	case c.docs[doc].id == "":
		return -1
	}
	return c.forest.Of[c.docs[doc].wording]
}

// forget drops the groups that were made, because what they were made from is another one now.
func (c *corpus) forget() {
	clear(c.views)
	clear(c.parts)
}

// central is the document in the middle of a group: the newest one with the wording closest to all others.
func (c *corpus) central(g grouping.Group) string { return c.docs[c.newest[g.Medoid]].id }

// within are the documents whose leaf is wanted, the newest first.
func (c *corpus) within(wanted func(leaf int) bool) []int {
	var out []int
	for i := range c.docs {
		if l := c.leaf(i); l >= 0 && wanted(l) {
			out = append(out, i)
		}
	}
	slices.SortFunc(out, c.newer)
	return out
}

// sortedKeys are the keys of a map in order.
func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
