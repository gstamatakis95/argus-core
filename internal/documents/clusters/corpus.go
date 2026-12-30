// Taking in the documents. Every document is read once: its wording is kept in a table, and what changes after that is
// heard from the change feed of the document store. Each step takes in a page of changes and can be repeated. Looking
// at the clusters takes in what is new for a moment, and a job goes on when that was not enough. A process keeps the
// wordings in memory and reads only the steps it has not seen.

package clusters

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// pageSize is how many documents are read at a time.
	pageSize = 500
	// stepSize is how many changes one step takes in.
	stepSize = 2000
	// glance is how long somebody who looks waits for new documents to be taken in.
	glance = 2 * time.Second
	// shift is how long one job goes on.
	shift = time.Minute
	// taking keeps two processes from taking in the documents of a scope at once.
	taking = "clusters.places"
	// stateKey is where the state of a scope is kept.
	stateKey = "clusters.state"
)

// state is how far the documents of a scope were taken in.
type state struct {
	shape   string // the scope and the algorithm of the wordings
	epoch   string // another one after everything was started over
	cursor  string // the place in the change feed
	version string // of the documents, once all of them were taken in
	step    int64
}

// stateOf reads the state of a scope, nil before anything was taken in.
func stateOf(ctx context.Context, st *store.Store) (*state, error) {
	v, err := st.KVGet(ctx, stateKey, nil)
	r, _ := v.(map[string]any)
	if err != nil || r == nil {
		return nil, err
	}
	return &state{store.Str(r, "shape"), store.Str(r, "epoch"), store.Str(r, "cursor"), store.Str(r, "version"),
		store.Int(r, "step")}, nil
}

// save writes the state.
func (x *state) save(ctx context.Context, st *store.Store) error {
	return st.KVSet(ctx, stateKey, map[string]any{"shape": x.shape, "epoch": x.epoch, "cursor": x.cursor,
		"version": x.version, "step": x.step})
}

// patterner is the algorithm that the context's scope has for wordings, and its choice as text.
func patterner(ctx context.Context) (Patterner, string, error) {
	spec := kset.Algorithm(ctx, Patterns.Name())
	how, err := Patterns.Build(struct{}{}, spec, nil)
	if err != nil {
		return nil, "", err
	}
	shape, err := json.Marshal([]algo.Spec{spec})
	return how, string(shape), err
}

// taker takes in the documents of a scope.
type taker struct {
	s     *Service
	st    *store.Store
	how   Patterner
	shape string
	// behind are the documents that a store without a feed has otherwise, once compared is true.
	behind   []string
	compared bool
}

// take takes in what changed until a deadline, one step at least, and tells whether something is left. A scope without
// documents is left as it is.
func (s *Service) take(ctx context.Context, st *store.Store, until time.Time) (left bool, err error) {
	t := &taker{s: s, st: st}
	if t.how, t.shape, err = patterner(ctx); err != nil {
		return false, err
	}
	t.shape = st.Scope().Key() + " " + t.shape
	version, needed, err := t.needed(ctx)
	if err != nil || !needed {
		return false, err
	}
	for more := true; more; {
		err := st.Exclusive(ctx, taking, func(ctx context.Context) error {
			more, err = t.next(ctx, version)
			return err
		})
		if err != nil {
			return false, err
		}
		if more && !until.IsZero() && time.Now().After(until) {
			return true, nil
		}
	}
	return false, nil
}

// next takes one step. It is false when all documents are taken in.
func (t *taker) next(ctx context.Context, version string) (bool, error) {
	x, err := stateOf(ctx, t.st)
	if err != nil {
		return false, err
	}
	if x == nil || x.shape != t.shape {
		if x, err = t.startOver(ctx); err != nil {
			return false, err
		}
	}
	ids, cursor, err := t.changed(ctx, x.cursor)
	if err != nil {
		return false, err
	}
	x.step++
	if len(ids) == 0 {
		x.version = version
		if err := t.unread(ctx, traffic{}, x.step); err != nil {
			return false, err
		}
		return false, x.save(ctx, t.st)
	}
	x.cursor, x.version = cursor, ""
	return true, t.keep(ctx, x, ids)
}

// keep takes some documents in and writes how far that is.
func (t *taker) keep(ctx context.Context, x *state, ids []string) (err error) {
	ctx, done := telemetry.Work(ctx, "clusters", "take")
	defer func() { done(err) }()
	if err := t.settle(ctx, ids, x.step); err != nil {
		return err
	}
	if err := x.save(ctx, t.st); err != nil {
		return err
	}
	counted(stepTake, len(ids))
	return nil
}

// startOver forgets all wordings, because they were made another way or belong to the scope that this one was copied
// from.
func (t *taker) startOver(ctx context.Context) (*state, error) {
	for _, tab := range []*store.Table{places, wordings, fits} {
		if _, err := t.st.Delete(ctx, tab, nil); err != nil {
			return nil, err
		}
	}
	if _, err := t.st.Update(ctx, labellings, nil, "", store.Row{"step": int64(-1)}); err != nil {
		return nil, err
	}
	return &state{shape: t.shape, epoch: textutil.NewIDIn(ctx, "epoch")}, nil
}

// changed are the next documents that changed, and the place in the feed after them. A store without a feed is compared
// with what was taken in, once.
func (t *taker) changed(ctx context.Context, cursor string) (ids []string, next string, err error) {
	if !t.s.Docs.Store.Capabilities().Feed {
		if len(t.behind) == 0 && !t.compared {
			if t.behind, err = t.compare(ctx); err != nil {
				return nil, "", err
			}
			t.compared = true
		}
		n := min(len(t.behind), stepSize)
		ids, t.behind = t.behind[:n], t.behind[n:]
		return ids, "", nil
	}
	changes, err := t.s.Docs.Changes(ctx, cursor, stepSize)
	if err != nil || len(changes) == 0 {
		return nil, "", err
	}
	about := map[string]bool{}
	for _, c := range changes {
		about[c.DocID], about[c.Previous] = true, true
	}
	delete(about, "")
	return sortedKeys(about), changes[len(changes)-1].Cursor, nil
}

// compare finds the documents whose text is not the one that was taken in, and those that are gone.
func (t *taker) compare(ctx context.Context) ([]string, error) {
	was := map[string]string{}
	err := pages(ctx, t.st, places, expr.Ne("wording", ""), func(rows []store.Row) error {
		for _, r := range rows {
			was[store.Str(r, "id")] = store.Str(r, "stamp")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ds, err := t.s.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return nil, err
	}
	about := map[string]bool{}
	for _, d := range ds {
		if stamp, ok := was[d.ID]; !ok || stamp != d.Stamp {
			about[d.ID] = true
		}
		delete(was, d.ID)
	}
	for id := range was {
		about[id] = true
	}
	return sortedKeys(about), nil
}

// needed tells whether something may have changed since the last step, and the version of the documents now.
func (t *taker) needed(ctx context.Context) (version string, yes bool, err error) {
	if version, err = t.s.Docs.Version(ctx); err != nil {
		return "", false, err
	}
	now, err := stateOf(ctx, t.st)
	if err != nil || now != nil {
		return version, err == nil && (now.shape != t.shape || now.version != version), err
	}
	n, err := t.s.Docs.Count(ctx, documents.Query{})
	return version, n > 0, err
}

// settle brings the rows of some documents in line with them. The row of a document that is gone stays without a
// wording, so that every process hears of it.
func (t *taker) settle(ctx context.Context, ids []string, step int64) error {
	body, err := t.s.bodies(ctx, ids)
	if err != nil {
		return err
	}
	have, err := t.st.Rows(ctx, places, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return err
	}
	was := map[string]store.Row{}
	for _, r := range have {
		was[store.Str(r, "id")] = r
	}
	w := written{words: map[string]string{}}
	for _, id := range ids {
		d, here := body[id]
		w.settle(t.how, id, d, here && !d.Superseded, was[id], step)
	}
	if len(w.again) > 0 {
		if _, err := t.st.Delete(ctx, places, expr.In("id", w.again...)); err != nil {
			return err
		}
	}
	if err := t.st.InsertMany(ctx, places, w.rows); err != nil {
		return err
	}
	if w.come.wordings, err = t.know(ctx, w.words); err != nil {
		return err
	}
	if w.come.lost, err = t.forget(ctx, w.left); err != nil {
		return err
	}
	return t.unread(ctx, w.come, step)
}

// written is what a step writes: the rows of documents, those that replace one, the wordings that these had, and the
// words of all wordings by id.
type written struct {
	rows  []store.Row
	again []string
	left  []string
	words map[string]string
	come  traffic
}

// settle adds the row of a document when it differs from the one there is. here tells whether it is to be grouped.
func (w *written) settle(how Patterner, id string, d documents.Document, here bool, old store.Row,
	step int64) {
	if !here && old == nil || here && old != nil && store.Str(old, "stamp") == d.Stamp {
		return
	}
	r := store.Row{"id": id, "stamp": "", "wording": "", "taken": nil, "dated": "", "step": step}
	if here {
		words := how.Wording(d.Body)
		key := keyOf(words)
		w.words[key] = words
		r["stamp"], r["wording"], r["taken"], r["dated"] = d.Stamp, key, d.CreatedAt, d.Date
	}
	w.rows = append(w.rows, r)
	if old != nil {
		w.again, w.left = append(w.again, id), append(w.left, store.Str(old, "wording"))
	}
	was := store.Str(old, "wording") != ""
	switch {
	case here && !was:
		w.come.docs = append(w.come.docs, id)
	case !here && was:
		w.come.gone = append(w.come.gone, id)
	}
}

// keyOf is the id of a wording. It is never empty.
func keyOf(wording string) string {
	h := sha256.Sum256([]byte(wording))
	return hex.EncodeToString(h[:16])
}

// know keeps the wordings that are new, and returns them.
func (t *taker) know(ctx context.Context, words map[string]string) ([]string, error) {
	have, err := t.st.Rows(ctx, wordings, store.Query{Where: expr.In("id", sortedKeys(words)...), Cols: []string{"id"}})
	if err != nil {
		return nil, err
	}
	for _, r := range have {
		delete(words, store.Str(r, "id"))
	}
	fresh := sortedKeys(words)
	rows := make([]store.Row, len(fresh))
	for i, id := range fresh {
		rows[i] = store.Row{"id": id, "words": words[id]}
	}
	return fresh, t.st.InsertMany(ctx, wordings, rows)
}

// forget deletes the wordings that no document has any more, and returns them.
func (t *taker) forget(ctx context.Context, left []string) ([]string, error) {
	if len(left) == 0 {
		return nil, nil
	}
	used, err := t.st.Distinct(ctx, places, expr.In("wording", left...), "wording")
	if err != nil {
		return nil, err
	}
	slices.Sort(left)
	gone := slices.DeleteFunc(slices.Compact(left), func(w string) bool { return w == "" || used[w] })
	if len(gone) == 0 {
		return nil, nil
	}
	_, err = t.st.Delete(ctx, wordings, expr.In("id", gone...))
	return gone, err
}

// goneFrom takes deleted documents out at once, whatever the feed still has to say.
func (s *Service) goneFrom(ctx context.Context, st *store.Store, docs []string) error {
	x, err := stateOf(ctx, st)
	if err != nil || x == nil {
		return err
	}
	t := &taker{s: s, st: st}
	if t.how, _, err = patterner(ctx); err != nil {
		return err
	}
	return st.Exclusive(ctx, taking, func(ctx context.Context) error {
		x, err := stateOf(ctx, st)
		if err != nil || x == nil {
			return err
		}
		x.step++
		for some := range slices.Chunk(docs, stepSize) {
			if err := t.settle(ctx, some, x.step); err != nil {
				return err
			}
		}
		return x.save(ctx, st)
	})
}

// catchUp goes on taking in documents in a job, and tells whether the job is needed again.
func (s *Service) catchUp(ctx context.Context, sc scope.Scope, st *store.Store) (bool, error) {
	left, err := s.take(ctx, st, time.Now().Add(shift))
	if err != nil || !left {
		return false, err
	}
	return true, s.goOn(ctx, sc)
}

// goOn files a job that takes in documents now, at most one every second.
func (s *Service) goOn(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, FollowKind, "more "+strconv.FormatInt(time.Now().Unix(), 10), time.Time{})
}

// pages reads the matching rows of a table in the order of their ids, a few thousand at a time.
func pages(ctx context.Context, st *store.Store, t *store.Table, where expr.Expr, do func([]store.Row) error) error {
	var after expr.Expr
	for {
		rows, err := st.Rows(ctx, t, store.Query{Where: expr.And(where, after), Order: []expr.Order{expr.Asc("id")},
			Limit: rowsAtOnce})
		if err != nil || len(rows) == 0 {
			return err
		}
		if err := do(rows); err != nil {
			return err
		}
		if len(rows) < rowsAtOnce {
			return nil
		}
		after = expr.Gt("id", rows[len(rows)-1]["id"])
	}
}

// The documents of a scope as the groups are made from them. They stay in memory with their wordings, not with their
// texts. When documents come or go, only those are read from the tables, and only the families of their wordings are
// worked out again.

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
	wordings Collection

	snapshot
	topicer Topicer
	read    map[string]Vector // what the model read, by document
	model   string
	dims    int
	fits    map[string]*fit
	labels  map[string]*labelled // by choice, what is known of groups that are there already
	split   *split               // set for the corpus of some groups only
}

// snapshot is what is worked out from the wordings at a step.
type snapshot struct {
	forest *Forest
	newest []int // the newest document of each leaf
	df     []int // in how many documents each word is
	// Topics are made of points, wordings that are nearly the same.
	base    []Group
	pointOf []int   // of each leaf
	words   *Points // the points as vectors of words, made when needed
	views   map[seenBy]*grouped
	parts   map[string]*corpus // the corpus split into groups that are there already, by how
	trials  map[pb.By][]Trial
}

// newCorpus starts without documents.
func newCorpus(ctx context.Context, epoch string) (*corpus, error) {
	how, _, err := patterner(ctx)
	if err != nil {
		return nil, err
	}
	return &corpus{epoch: epoch, at: map[string]int{}, number: map[string]int{}, wordings: how.Open(),
		read: map[string]Vector{}, fits: map[string]*fit{}, labels: map[string]*labelled{}}, nil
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
	spec := kset.Algorithm(ctx, Topics.Name())
	raw, err := json.Marshal(spec)
	if err != nil || c.chosen == string(raw) {
		return err
	}
	if c.topicer, err = Topics.Build(struct{}{}, spec, nil); err != nil {
		return err
	}
	if c.chosen != "" {
		c.forget()
		c.fits, c.trials = map[string]*fit{}, map[pb.By][]Trial{}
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
func (c *corpus) plant(f *Forest) {
	c.snapshot = snapshot{forest: f, df: f.Frequencies(), base: f.Cut(near), views: map[seenBy]*grouped{},
		parts: map[string]*corpus{}, trials: map[pb.By][]Trial{}, newest: make([]int, len(f.Leaves))}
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
func leavesOf(f *Forest, gs []Group) []int {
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
func (c *corpus) central(g Group) string { return c.docs[c.newest[g.Medoid]].id }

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

// Keeping clusters current. A change of the documents or of the graph files one job per scope and window. The job takes
// in the documents, adds those that fit to the pinned clusters, and brings the graph in line: every document
// of a pinned cluster is its evidence, and the entities in it are linked. What is there already costs one read, so a
// job that finds nothing to do is cheap.

const (
	// FollowKind is the kind of the jobs that keep pinned clusters current.
	FollowKind = "clusters.follow"

	// window is how long changes are collected before a job looks at them together.
	window = 30 * time.Second
	// lock keeps two jobs of a scope from changing the same pins at once.
	lock = "clusters.pins"
)

// errUnpinned ends the work on a pin that somebody took away meanwhile.
var errUnpinned = errors.New("the cluster is no longer pinned")

// argus is the author of what the service does on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and one small read in a scope whose clusters nobody ever looked at.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	x, err := stateOf(c, st)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, pins, nil); err != nil || x == nil && n == 0 {
		return err
	}
	if err := s.file(ctx, sc, FollowKind, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.filed == nil {
		s.filed = map[scope.Scope]int64{}
	}
	s.filed[sc] = max(s.filed[sc], end)
	s.mu.Unlock()
	return nil
}

// follow files a job that runs now, after somebody pinned a cluster.
func (s *Service) follow(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, FollowKind, "now "+strconv.FormatInt(time.Now().UnixNano(), 10), time.Time{})
}

// Follow is the handler of clusters.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	if left, err := s.catchUp(ctx, j.Scope, st); err != nil || left {
		return nil, err
	}
	rows, err := st.Rows(ctx, pins, store.Query{Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	w := &following{s: s, st: st}
	var failures []error
	for _, r := range rows {
		if err := w.settled(ctx, r); err != nil {
			failures = append(failures, fmt.Errorf("pinned cluster %s: %w", store.Str(r, "id"), err))
		}
	}
	return nil, errors.Join(append(failures, w.join(ctx))...)
}

// following is one run over the pins of a scope.
type following struct {
	s     *Service
	st    *store.Store
	pins  []pinned
	told  map[seen]*news // by how far pins were current
	moved bool           // a pin has other documents than before, or may have
}

// pinned is a pin that is current.
type pinned struct {
	Node
	pin string
}

// settled brings one pin up to date. Connecting many documents takes long, and somebody may unpin the cluster while it
// goes on. What was written after that is taken back.
func (w *following) settled(ctx context.Context, r store.Row) error {
	err := w.one(ctx, r)
	now, gone := w.st.Get(ctx, pins, store.Str(r, "id"))
	if gone != nil || now != nil {
		return errors.Join(err, gone)
	}
	w.pins = slices.DeleteFunc(w.pins, func(p pinned) bool { return p.pin == store.Str(r, "id") })
	_, undone := w.s.Graph.Withdraw(context.WithoutCancel(ctx), store.Str(r, "entity_id"), argus)
	if errors.Is(err, errUnpinned) {
		err = nil
	}
	return errors.Join(err, undone)
}

// one brings one pin up to date. A pin whose entity people rejected is dropped.
func (w *following) one(ctx context.Context, r store.Row) error {
	entity, _, err := w.s.Graph.Known(ctx, store.Str(r, "entity_id"))
	if err != nil {
		return err
	}
	if entity == "" {
		return w.s.drop(ctx, w.st, r)
	}
	n, err := w.news(ctx, r)
	if err != nil {
		return err
	}
	moved, waits := false, false
	err = w.s.withCorpus(ctx, w.st, func(c *corpus) (err error) {
		moved, waits, err = w.fit(ctx, c, r, n)
		return err
	})
	if err != nil {
		return err
	}
	moved = moved || n.all
	p := pinned{Node: nodeOf(r), pin: store.Str(r, "id")}
	p.Entity = entity
	w.pins, w.moved = append(w.pins, p), w.moved || moved
	if err := w.fields(ctx, r, moved); err != nil {
		return err
	}
	if err := w.connect(ctx, p, n); err != nil || waits {
		return err
	}
	return w.noted(ctx, r, n.now)
}

// fields says which documents are of the kind of records that a pin was read as, when that may be others now.
func (w *following) fields(ctx context.Context, r store.Row, moved bool) error {
	kind := store.Str(r, "record_kind")
	if kind == "" || !moved {
		return nil
	}
	docs, err := w.s.membersOf(ctx, w.st, r)
	if err != nil {
		return err
	}
	return w.s.Fields.Keep(ctx, w.st.Scope(), kind, docs)
}

// connect brings the graph in line with the documents of a pin that are to be looked at.
func (w *following) connect(ctx context.Context, p pinned, n *news) error {
	rows, err := w.rowsOf(ctx, p.pin, n)
	if err != nil {
		return err
	}
	var fixed map[int32]bool
	return w.s.Graph.Connect(ctx, p.Node, keptIn(rows), func(docs []string) (out map[string]Place, err error) {
		if p.Kind == pb.Kind_KIND_PATTERN && fixed == nil {
			if fixed, err = w.wording(ctx, p); err != nil {
				return nil, err
			}
		}
		err = w.s.withCorpus(ctx, w.st, func(c *corpus) error {
			out, err = c.places(ctx, w.s, docs, fixed)
			return err
		})
		return out, err
	})
}

// wording is what the documents of a pinned pattern have in common.
func (w *following) wording(ctx context.Context, p pinned) (out map[int32]bool, err error) {
	docs, err := w.docsOf(ctx, p)
	if err != nil {
		return nil, err
	}
	return out, w.s.withCorpus(ctx, w.st, func(c *corpus) error {
		out = c.wordingOf(c.present(docs))
		return nil
	})
}

// docsOf are the documents of a pin.
func (w *following) docsOf(ctx context.Context, p pinned) ([]string, error) {
	return w.s.membersOf(ctx, w.st, store.Row{"id": p.pin})
}

// present are the places of the documents that are in the corpus.
func (c *corpus) present(ids []string) []int {
	var out []int
	for _, id := range ids {
		if at, ok := c.doc(id); ok {
			out = append(out, at)
		}
	}
	return out
}

// fit adds the documents that came after the pin and are close enough to its centre. moved tells that the pin has other
// documents now, and waits that the new ones could not be compared yet.
func (w *following) fit(ctx context.Context, c *corpus, r store.Row, n *news) (moved, waits bool, err error) {
	id := store.Str(r, "id")
	ms, err := w.rowsOf(ctx, id, n)
	if err != nil {
		return false, false, err
	}
	in, moved, err := w.stay(ctx, c, id, ms)
	if err != nil {
		return false, false, err
	}
	fresh := c.since(r, in, n)
	if len(fresh) == 0 {
		return moved, false, nil
	}
	far, err := w.distances(ctx, c, r)
	if err != nil || far == nil {
		return moved, true, err
	}
	var add []string
	for _, d := range fresh {
		if far(d) <= store.Float(r, "reach")+1e-6 {
			add = append(add, c.docs[d].id)
		}
	}
	err = w.st.Exclusive(ctx, lock, func(ctx context.Context) error {
		if now, err := w.st.Get(ctx, pins, id); err != nil || now == nil {
			return cmp.Or(err, errUnpinned)
		}
		return addMembers(ctx, w.st, id, add, false)
	})
	if err != nil {
		return false, false, err
	}
	counted(stepFollow, len(add))
	return moved || len(add) > 0, false, nil
}

// stay lets go of the members of a pin whose documents are gone or have a newer text. in has the documents of those
// rows that are of the pin, and moved tells whether some may have left.
func (w *following) stay(ctx context.Context, c *corpus, pin string, ms []store.Row) (in map[string]bool, moved bool,
	err error) {
	in = map[string]bool{}
	var away, without []string
	for _, m := range ms {
		id := store.Str(m, "doc_id")
		in[id] = true
		if _, ok := c.at[id]; ok {
			continue
		}
		away = append(away, id)
		if store.Bool(m, "left_out") {
			without = append(without, id)
		}
	}
	if err := w.replaced(ctx, pin, without, in); err != nil {
		return nil, false, err
	}
	return in, len(away) > 0, w.leave(ctx, pin, away)
}

// since are the documents among the news that came after a pin, without those in it. They are told by the write that
// brought them here, because the document store may have had them for longer. When everything was started over since,
// they are told by the date.
func (c *corpus) since(pin store.Row, in map[string]bool, n *news) []int {
	var out []int
	at, step := bitemporal.Moment(store.Str(pin, "created_at")).UnixMicro(), store.Int(pin, "step")
	known := store.Str(pin, "epoch") == c.epoch
	for i, d := range c.docs {
		if d.id != "" && !in[d.id] && n.about(d.id) && (known && d.step > step || !known && d.taken > at) {
			out = append(out, i)
		}
	}
	return out
}

// replaced keeps the newer revisions of documents that somebody took out of a pin out of it too. in has the documents
// of the pin, and gets those.
func (w *following) replaced(ctx context.Context, pin string, without []string, in map[string]bool) error {
	for some := range slices.Chunk(without, pageSize) {
		ds, err := w.s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if !d.Superseded {
				continue
			}
			now, err := w.s.Docs.List(ctx, documents.Query{SourceRef: d.SourceRef, Current: true, Limit: 1})
			if err != nil {
				return err
			}
			if len(now) == 0 || in[now[0].ID] {
				continue
			}
			in[now[0].ID] = true
			if err := addMembers(ctx, w.st, pin, []string{now[0].ID}, false); err != nil {
				return err
			}
			if err := leaveOut(ctx, w.st, pin, []string{now[0].ID}, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// leave takes documents out of a pin that a newer revision replaced, or that not everybody may read any more. They
// are some of those that are not grouped. The others have yet to be taken in, and stay.
func (w *following) leave(ctx context.Context, pin string, away []string) error {
	for some := range slices.Chunk(away, pageSize) {
		ds, err := w.s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		old := slices.DeleteFunc(slices.Clone(some), func(id string) bool {
			d, ok := ds[id]
			return ok && !d.Superseded
		})
		gone := expr.And(expr.Eq("pin_id", pin), expr.In("doc_id", old...))
		if _, err := w.st.Delete(ctx, members, gone); err != nil {
			return err
		}
	}
	return nil
}

// distances measures how far documents are from the centre of a pin, by the documents it was pinned with. It is nil
// while that cannot be told, because the model has yet to read the new ones. When none of those it was pinned with is
// there any more, everything is far.
func (w *following) distances(ctx context.Context, c *corpus, r store.Row) (func(doc int) float64, error) {
	where := expr.And(belong(store.Str(r, "id")), expr.Eq("first", true))
	rows, err := w.st.Rows(ctx, members, store.Query{Where: where,
		Cols: []string{"doc_id"}, Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	first := c.present(keptIn(rows))
	if len(first) == 0 {
		return func(int) float64 { return math.Inf(1) }, nil
	}
	if kindIn(r) == pb.Kind_KIND_PATTERN {
		centre, ok := c.at[store.Str(r, "central")]
		if !ok {
			centre = first[0]
		}
		return func(doc int) float64 { return c.forest.Between(c.leaf(centre), c.leaf(doc)) }, nil
	}
	by := pb.By_BY_WORDS
	if store.Str(r, "found_by") == "meaning" {
		by = pb.By_BY_MEANING
		_, model, err := w.s.model(ctx)
		if err != nil || model == "" {
			return nil, err
		}
		reading, err := w.s.ready(ctx, w.st, c, model)
		if err != nil || !enough(reading) {
			return nil, err
		}
	}
	p := c.points(by)
	centre := c.centre(p, first)
	if centre == nil {
		return nil, nil
	}
	return func(doc int) float64 { return 1 - p.Vectors[c.pointOf[c.leaf(doc)]].Dot(centre) }, nil
}

// join says of every pinned pattern in which pinned topic most of its documents are. That can be another one only after
// a pin got or lost documents.
func (w *following) join(ctx context.Context) error {
	if !w.moved {
		return nil
	}
	docs := map[string][]string{}
	for _, p := range w.pins {
		ids, err := w.docsOf(ctx, p)
		if err != nil {
			return err
		}
		docs[p.pin] = ids
	}
	for _, t := range w.pins {
		if t.Kind != pb.Kind_KIND_TOPIC {
			continue
		}
		in := map[string]bool{}
		for _, d := range docs[t.pin] {
			in[d] = true
		}
		for _, p := range w.pins {
			if p.Kind != pb.Kind_KIND_PATTERN {
				continue
			}
			if err := w.part(ctx, p, t, docs[p.pin], in); err != nil {
				return err
			}
		}
	}
	return nil
}

// part says that a pattern is part of a topic when most of its documents are in it.
func (w *following) part(ctx context.Context, p, t pinned, docs []string, in map[string]bool) error {
	n, both := 0, ""
	for _, d := range docs {
		if in[d] {
			n++
			both = d
		}
	}
	if 2*n <= len(docs) {
		return nil
	}
	at, err := w.place(ctx, both)
	if err != nil {
		return err
	}
	return w.s.Graph.Join(ctx, p.Node, t.Node, at)
}

// place is the beginning of a document.
func (w *following) place(ctx context.Context, doc string) (Place, error) {
	body, err := w.s.bodies(ctx, []string{doc})
	if err != nil {
		return Place{}, err
	}
	return opening(doc, body[doc].Body), nil
}

// Gone settles the deletion of documents: what the model made of them goes, and they leave the pinned clusters. A
// cluster that has none left is taken out of the graph.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	if _, err := st.Delete(ctx, vectors, expr.In("id", docs...)); err != nil {
		return err
	}
	if err := errors.Join(unname(ctx, st, docs), s.goneFrom(ctx, st, docs)); err != nil {
		return err
	}
	lost, err := st.Distinct(ctx, members, expr.In("doc_id", docs...), "pin_id")
	if err != nil {
		return err
	}
	if _, err := st.Delete(ctx, members, expr.In("doc_id", docs...)); err != nil {
		return err
	}
	for id := range lost {
		pin, _ := id.(string)
		n, err := st.Count(ctx, members, belong(pin))
		if err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := s.Unpin(ctx, sc, pin, argus); err != nil && !errors.Is(err, fault.ErrNotFound) {
			return err
		}
	}
	return nil
}

// Groups that somebody asks for. The topics are what the documents say on their own. Somebody may want them sorted
// another way, such as by cause or by the team that has to act. The topics stay as they are and are only put together,
// so a wish costs a call or two however many documents there are. Without a model a wish is a list of words.

const (
	// RegroupStep is the step of the LLM Gateway that puts topics into groups.
	RegroupStep = "regroup_clusters"

	mostWish   = 500 // characters
	mostGroups = 30
	hasWord    = 1.0 / 3 // the share of the documents of a topic that must have a word
)

// part is a topic as a regrouper is told about it.
type part struct {
	Number    int      `json:"number"`
	Name      string   `json:"name"`
	Words     []string `json:"words"`
	Documents int      `json:"documents"`
	Examples  []string `json:"examples,omitempty"`
	// Shares are the words that many of its documents have, with the share of them that do.
	Shares map[string]float64 `json:"-"`
}

// pile is some topics that belong together, by number.
type pile struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Topics  []int  `json:"topics"`
}

// regrouper puts topics into the groups that somebody wants.
type regrouper interface {
	// Sizes are how many examples of each topic it wants and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Regroup(ctx context.Context, wish string, all []part) ([]pile, error)
}

// regroupers are the algorithms that do it.
var regroupers = algo.NewStage[llmgateway.Generator, regrouper]("cluster_regroup", "words")

// init registers the algorithms.
func init() {
	algo.Register(regroupers, "words", "Makes a group for each word of the wish, of the topics whose documents have "+
		"it. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (regrouper, error) { return byList{}, nil })
	algo.Register(regroupers, byAModel, "A language model puts the topics into the groups that a wish in plain words "+
		"asks for, and names them.", sizes{Examples: 1, Chars: 300},
		func(g llmgateway.Generator, z sizes) (regrouper, error) { return modelRegrouper{z, g}, nil })
}

// Regroup puts the topics of a view into the groups that somebody asks for.
func (s *Service) Regroup(ctx context.Context, sc scope.Scope, m *pb.RegroupClustersRequest) (
	*pb.RegroupClustersResponse, error) {
	wish := strings.Join(strings.Fields(m.Wish), " ")
	if wish == "" || len([]rune(wish)) > mostWish {
		return nil, fault.Invalid("say how to group the topics, in at most %d characters", mostWish)
	}
	out := &pb.RegroupClustersResponse{}
	var how regrouper
	var all []part
	var parts []*pb.Part
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, regroupers, RegroupStep, m.UseModel); err != nil {
			return err
		}
		out.View = x.g.message()
		if all, err = x.parts(ctx, how); err != nil {
			return err
		}
		for t, p := range all {
			parts = append(parts, &pb.Part{Id: x.topicID(t), Name: p.Name, Documents: basic.Int32(p.Documents)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	piles, err := how.Regroup(ctx, wish, all)
	if err != nil {
		return nil, err
	}
	sortInto(out, piles, parts)
	return out, nil
}

// parts are the topics with what a regrouper wants to know.
func (x *sight) parts(ctx context.Context, how regrouper) ([]part, error) {
	examples, chars := how.Sizes()
	out, shown, ids := make([]part, len(x.g.topics)), make([][]string, len(x.g.topics)), []string{}
	for t, d := range x.g.topics {
		name, _, err := x.called(ctx, t)
		if err != nil {
			return nil, err
		}
		out[t] = part{Number: t + 1, Name: name, Words: x.g.words[t], Documents: d.Texts, Shares: x.shares(t)}
		if examples > 0 {
			shown[t] = x.examples(t, examples)
			ids = append(ids, shown[t]...)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	for t := range out {
		for _, id := range shown[t] {
			out[t].Examples = append(out[t].Examples, Short(body[id].Body, chars))
		}
	}
	return out, nil
}

// shares are the words that at least a third of the documents of a topic have.
func (x *sight) shares(t int) map[string]float64 {
	f, topic := x.c.forest, x.g.topics[t]
	n, seen, leaves := make([]int, f.Words.Len()), make([]int, f.Words.Len()), 0
	for _, p := range topic.Points {
		for _, l := range x.c.base[p].Leaves {
			leaves++
			for _, w := range f.Leaves[l].Words {
				if seen[w] != leaves {
					seen[w], n[w] = leaves, n[w]+f.Leaves[l].Texts
				}
			}
		}
	}
	out := map[string]float64{}
	for w, k := range n {
		if share := float64(k) / float64(max(1, topic.Texts)); share >= hasWord {
			out[f.Words.Word(int32(w))] = share //nolint:gosec // the number of a word
		}
	}
	return out
}

// sortInto writes the groups, the largest first. A topic is in the first group that names it, and what is in none is
// the rest.
func sortInto(out *pb.RegroupClustersResponse, piles []pile, parts []*pb.Part) {
	in := make([]bool, len(parts))
	for _, p := range piles[:min(len(piles), mostGroups)] {
		g := &pb.Regrouped{Name: Short(p.Name, mostTitle), Summary: Short(p.Summary, mostSummary)}
		for _, n := range p.Topics {
			if n < 1 || n > len(parts) || in[n-1] {
				continue
			}
			in[n-1] = true
			g.Topics, g.Documents = append(g.Topics, parts[n-1]), g.Documents+parts[n-1].Documents
		}
		if g.Name != "" && len(g.Topics) > 0 {
			out.Groups = append(out.Groups, g)
		}
	}
	slices.SortStableFunc(out.Groups, func(a, b *pb.Regrouped) int { return cmp.Compare(b.Documents, a.Documents) })
	for i, p := range parts {
		if !in[i] {
			out.Rest = append(out.Rest, p)
		}
	}
}

// byList makes a group for each word of a list.
type byList struct{}

// Sizes is nothing.
func (byList) Sizes() (examples, chars int) { return 0, 0 }

// Regroup puts a topic into the group of the words that most of its documents have, if enough of them do.
func (byList) Regroup(_ context.Context, wish string, all []part) ([]pile, error) {
	var out []pile
	var words [][]string
	for one := range strings.FieldsFuncSeq(wish, func(r rune) bool { return r == ',' || r == ';' }) {
		var keys []string
		for _, t := range textutil.FormTokens(one, 10) {
			keys = append(keys, t.Key)
		}
		if len(keys) > 0 {
			out, words = append(out, pile{Name: strings.TrimSpace(one)}), append(words, keys)
		}
	}
	for _, p := range all {
		best, most := -1, 0.0
		for i, w := range words {
			has := 1.0
			for _, key := range w {
				has = min(has, p.Shares[key])
			}
			if has > most {
				best, most = i, has
			}
		}
		if best >= 0 {
			out[best].Topics = append(out[best].Topics, p.Number)
		}
	}
	return out, nil
}

// modelRegrouper has a language model make the groups.
type modelRegrouper struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelRegrouper) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Regroup makes one call.
func (m modelRegrouper) Regroup(ctx context.Context, wish string, all []part) ([]pile, error) {
	list, err := lines(all)
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []pile `json:"groups"`
	}
	err = ask(ctx, m.gen, question{step: RegroupStep, system: prompts.Text("clusters/regroup"),
		text: prompts.Fill("clusters/regroup_message", "wish", wish, "topics", list),
		answer: map[string]any{"groups": listOf(map[string]any{"name": aText, "summary": aText,
			"topics": numbers})}}, &out)
	return out.Groups, err
}

// A corpus in parts. When the groups are there already, or when somebody looks inside one of them, the documents are
// split into parts first, and the patterns and topics are found in those. The parts share the wordings and their
// distances with the whole corpus, so that nothing is compared again.

// mostParts is how many ways to split a corpus are kept.
const mostParts = 8

// inside is one group that somebody looks into.
type inside struct {
	by    pb.By
	of    string
	label string
	on    bool
}

// piled is a group of documents that is there already.
type piled struct {
	Label
	rest pb.Rest
	n    int
}

// split is a corpus of the documents in some groups.
type split struct {
	whole *corpus
	was   []int // the leaf of the whole corpus that each leaf is a part of
	leaf  []int // of each document, -1 for one that is not in it
	part  []int // the group of each leaf
	piles []piled
}

// divided is the corpus of the documents that a view is about: all of them, or those inside a group, in parts when by
// names groups that are there already. level counts from the group that the view is inside of. The reading is not nil
// while labels are still being read.
func (x *sight) divided(ctx context.Context, v view, given bool) (*corpus, *pb.Reading, error) {
	var in, by *labelled
	var err error
	key := ""
	if v.inside.on {
		if in, err = x.labels(ctx, v.inside.by, v.inside.of); err != nil {
			return nil, nil, err
		}
		if v.inside.label != "" && len(in.path(v.inside.label)) == 0 {
			return nil, nil, fault.NotFound("there is no group %s any more", v.inside.label)
		}
		key = fmt.Sprintf("%v %s", v.inside, in.version())
	}
	if given {
		if by, err = x.labels(ctx, v.by, v.of); err != nil {
			return nil, nil, err
		}
		key += fmt.Sprintf(" by %v %d %s", v.by, v.level, by.version())
	}
	var reading *pb.Reading
	for _, l := range []*labelled{in, by} {
		if l != nil && !l.done && (reading == nil || basic.Int32(len(l.in)) < reading.Done) {
			reading = &pb.Reading{Done: basic.Int32(min(len(l.in), len(x.c.at))), Total: basic.Int32(len(x.c.at))}
		}
	}
	if c := x.c.parts[key]; c != nil {
		return c, reading, nil
	}
	of, piles := pilesBy(by, v)
	c := x.c.divide(sorter(in, v.inside), of, piles)
	if len(x.c.parts) >= mostParts {
		clear(x.c.parts)
	}
	x.c.parts[key] = c
	return c, reading, nil
}

// sorter tells which documents are inside a group. Without labels all are.
func sorter(l *labelled, v inside) func(doc string) bool {
	if l == nil {
		return func(string) bool { return true }
	}
	within := make([]bool, len(l.names))
	for i, name := range l.names {
		p := l.path(name)
		within[i] = v.label == "" && len(p) == 0 || v.label != "" && slices.Contains(p, v.label)
	}
	return func(doc string) bool {
		n, ok := l.labelOf(doc)
		if n < 0 {
			return ok && v.label == ""
		}
		return within[n]
	}
}

// piler tells which group a document is in, and all groups. ok is false for a document that is not known yet.
type piler func(doc string) (group int, ok bool)

// pilesBy makes the groups of labels at the level of a view. The first group is that of the documents without a label.
// Without labels there is one group.
func pilesBy(l *labelled, v view) (piler, []piled) {
	if l == nil {
		return func(string) (int, bool) { return 0, true }, []piled{{}}
	}
	level := max(1, v.level) + len(l.path(v.below()))
	out, at := []piled{{rest: pb.Rest_REST_NONE}}, map[string]int{}
	group := make([]int, len(l.names))
	for i, name := range l.names {
		p := l.path(name)
		if len(p) == 0 {
			continue
		}
		label := p[min(len(p), level)-1]
		if _, ok := at[label]; !ok {
			at[label] = len(out)
			out = append(out, piled{Label: l.group(label)})
		}
		group[i] = at[label]
	}
	return func(doc string) (int, bool) {
		n, ok := l.labelOf(doc)
		if n < 0 {
			return 0, ok
		}
		return group[n], true
	}, out
}

// divide makes the corpus of the documents that are wanted, a part for each of their groups.
func (c *corpus) divide(wanted func(doc string) bool, of piler, piles []piled) *corpus {
	in := make([]int, len(c.docs))
	for i, d := range c.docs {
		in[i] = -1
		if d.id == "" || !wanted(d.id) {
			continue
		}
		if g, ok := of(d.id); ok {
			in[i] = g
			piles[g].n++
		}
	}
	to, piles := ordered(piles)
	shares := map[[2]int]int{}
	for i, g := range in {
		if g >= 0 {
			in[i] = to[g]
			shares[[2]int{to[g], c.forest.Of[c.docs[i].wording]}]++
		}
	}
	all := make([]Share, 0, len(shares))
	for k, n := range shares {
		all = append(all, Share{Part: k[0], Leaf: k[1], Texts: n})
	}
	out := *c
	f := c.forest.Split(all)
	s := &split{whole: c, was: make([]int, len(all)), leaf: in, part: make([]int, len(all)), piles: piles}
	for i, x := range all {
		s.was[i], s.part[i] = x.Leaf, x.Part
		shares[[2]int{x.Part, x.Leaf}] = i
	}
	for i, g := range in {
		if g >= 0 {
			in[i] = shares[[2]int{g, c.forest.Of[c.docs[i].wording]}]
		}
	}
	out.split = s
	out.plant(f)
	return &out
}

// ordered puts the largest group first and what is left over last. Groups beyond the most that there may be are put
// together as others. to is the new place of each group, and empty groups have none.
func ordered(all []piled) (to []int, out []piled) {
	order := make([]int, 0, len(all))
	for i, p := range all {
		if p.n > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(all[a].rest, all[b].rest), cmp.Compare(all[b].n, all[a].n),
			cmp.Compare(all[a].Name, all[b].Name), cmp.Compare(all[a].ID, all[b].ID))
	})
	to = make([]int, len(all))
	for _, i := range order {
		if len(order) > mostTopics && all[i].rest == 0 && len(out) >= mostTopics-2 {
			if len(out) == mostTopics-2 {
				out = append(out, piled{rest: pb.Rest_REST_OTHERS})
			}
			to[i] = len(out) - 1
			out[to[i]].n += all[i].n
			continue
		}
		to[i] = len(out)
		out = append(out, all[i])
	}
	return to, out
}

// count is how many documents are grouped.
func (c *corpus) count() int {
	if c.split != nil {
		return c.forest.Texts
	}
	return len(c.at)
}

// doc is the place of a document that is grouped.
func (c *corpus) doc(id string) (int, bool) {
	i, ok := c.at[id]
	return i, ok && c.leaf(i) >= 0
}

// restOf is what a label is when it is empty: that of the documents that have none.
func restOf(label string) pb.Rest {
	if label == "" {
		return pb.Rest_REST_NONE
	}
	return pb.Rest_REST_UNSPECIFIED
}

// below is the subject that a view by subjects is inside of, when both are of one tree.
func (v view) below() string {
	if v.inside.on && v.inside.by == v.by && v.inside.of == v.of {
		return v.inside.label
	}
	return ""
}

// named is what a group is called.
func (p piled) named(by pb.By) string {
	switch {
	case p.rest == pb.Rest_REST_OTHERS:
		return "All others"
	case p.rest == pb.Rest_REST_NONE && by == pb.By_BY_SUBJECT:
		return "In no subject"
	case p.rest == pb.Rest_REST_NONE && by == pb.By_BY_LABEL:
		return "No label fits"
	case p.rest == pb.Rest_REST_NONE:
		return "No value"
	}
	return p.Name
}

// The parts of documents that clusters quote: the line that a pattern is named after, or the beginning of a document.

// quoteLong is the longest quote, in characters.
const quoteLong = 300

// places finds the part of each document to quote. fixed are the words of a pattern, nil for the beginning of the
// documents.
func (c *corpus) places(ctx context.Context, s *Service, ids []string, fixed map[int32]bool) (map[string]Place, error) {
	body, err := s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Place, len(ids))
	for id, d := range body {
		if fixed == nil {
			out[id] = opening(id, d.Body)
			continue
		}
		l := c.forest.Tell(d.Body, fixed, c.df)
		out[id] = placeOf(id, d.Body, l.Start, l.End)
	}
	return out, nil
}

// opening is the first line of a document that says something.
func opening(id, text string) Place {
	start := strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
	if start < 0 {
		return Place{DocID: id}
	}
	end := len(text)
	if i := strings.IndexAny(text[start:], "\r\n"); i >= 0 {
		end = start + i
	}
	return placeOf(id, text, start, end)
}

// placeOf is a part of a text, given in bytes. A long one is cut.
func placeOf(id, text string, start, end int) Place {
	quote := []rune(text[start:end])
	if len(quote) > quoteLong {
		quote = quote[:quoteLong]
	}
	at := utf8.RuneCountInString(text[:start])
	return Place{DocID: id, Start: at, End: at + len(quote), Quote: string(quote)}
}

// wordingOf are the words that the documents of a group share, by the leaves of the documents.
func (c *corpus) wordingOf(docs []int) map[int32]bool {
	g := Group{}
	seen := map[int]bool{}
	for _, d := range docs {
		if l := c.leaf(d); !seen[l] {
			seen[l] = true
			g.Leaves = append(g.Leaves, l)
			g.Texts += c.forest.Leaves[l].Texts
		}
	}
	return c.forest.Fixed(g)
}

// Which patterns some documents follow. Forty documents that say a fact may be forty copies of one message, and whoever
// weighs the fact should see that.

// mostAsked is how many documents can be asked about at once.
const mostAsked = 1000

// Find says which patterns some documents follow. It starts no work: in a namespace whose clusters nobody ever looked
// at, all of the documents are unknown.
func (s *Service) Find(ctx context.Context, sc scope.Scope, m *pb.FindClustersRequest) (*pb.FindClustersResponse,
	error) {
	if len(m.DocumentIds) > mostAsked {
		return nil, fault.Invalid("ask about at most %d documents at once", mostAsked)
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := &pb.FindClustersResponse{Unknown: basic.Int32(len(m.DocumentIds))}
	known, err := stateOf(ctx, st)
	if err != nil || known == nil || len(m.DocumentIds) == 0 {
		return out, err
	}
	n, err := st.Count(ctx, places, expr.And(expr.In("id", m.DocumentIds...), expr.Ne("wording", "")))
	if err != nil || n == 0 {
		return out, err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.viewOf(nil, model != "")
	if err != nil {
		return nil, err
	}
	x := &sight{s: s, st: st, model: model}
	return out, x.look(ctx, v, func(ctx context.Context, x *sight) error {
		return x.follows(ctx, m.DocumentIds, out)
	})
}

// follows sorts documents by the patterns that they are in.
func (x *sight) follows(ctx context.Context, docs []string, out *pb.FindClustersResponse) error {
	in := map[int][]string{}
	out.Unknown = 0
	for _, id := range docs {
		at, ok := x.c.doc(id)
		if !ok {
			out.Unknown++
			continue
		}
		p := x.holding(pb.Kind_KIND_PATTERN, at)
		if x.g.patterns[p].Texts < x.g.minSize {
			out.Alone++
			continue
		}
		in[p] = append(in[p], id)
	}
	all := sortedInts(in)
	names, err := x.lines(ctx, all)
	if err != nil {
		return err
	}
	for _, p := range all {
		pin := x.pinOf(pb.Kind_KIND_PATTERN, p)
		name := names[p].Name
		for _, r := range x.pins {
			if pin != "" && store.Str(r, "id") == pin {
				name = store.Str(r, "name")
			}
		}
		out.Patterns = append(out.Patterns, &pb.Follows{Id: x.patternID(p), Name: name, PinId: pin,
			Documents: basic.Int32(x.g.patterns[p].Texts), DocumentIds: in[p]})
	}
	slices.SortStableFunc(out.Patterns, func(a, b *pb.Follows) int {
		return cmp.Compare(len(b.DocumentIds), len(a.DocumentIds))
	})
	return nil
}

// sortedInts are the keys of a map in order.
func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// How far a pin is current. The job that follows changes notes for each pin up to which step of the documents and which
// place in the history of the graph it has looked. The next one looks at the documents that changed since, and reads
// all documents of a pin only when it is new, when somebody changed it, or when too much changed to tell it one by one.

// mostTold is how many changed documents a job looks at one by one. With more it reads all documents of a pin.
const mostTold = 20_000

// seen is how far a pin is current.
type seen struct {
	Epoch string `json:"epoch"` // of the documents
	Step  int64  `json:"step"`
	Graph string `json:"graph"` // the place in the history of the graph
}

// seenOf reads how far a pin is current, nil when all its documents are to be looked at.
func seenOf(pin store.Row) *seen {
	var out seen
	if json.Unmarshal([]byte(store.Str(pin, "seen")), &out) != nil || out.Epoch == "" || out.Graph == "" {
		return nil
	}
	return &out
}

// disturb changes a pin, and has the next job look at all of its documents, also when one is at it now.
func disturb(ctx context.Context, st *store.Store, pin string, vals store.Row) error {
	vals["seen"] = "changed " + strconv.FormatInt(time.Now().UnixNano(), 10)
	_, err := st.Update(ctx, pins, expr.Eq("id", pin), "", vals)
	return err
}

// news is what a job has to look at for a pin.
type news struct {
	now  seen            // what the pin is current with after that
	all  bool            // every document of the pin
	docs map[string]bool // else these, whether they are of the pin or not
	ids  []string        // the same in order
}

// about tells whether a document is to be looked at.
func (n *news) about(doc string) bool { return n.all || n.docs[doc] }

// news finds out what changed since a pin was looked at. Pins that were looked at together have the same news.
func (w *following) news(ctx context.Context, pin store.Row) (*news, error) {
	was := seenOf(pin)
	key := seen{}
	if was != nil {
		key = *was
	}
	if n := w.told[key]; n != nil {
		return n, nil
	}
	x, err := stateOf(ctx, w.st)
	if err != nil {
		return nil, err
	}
	if x == nil {
		x = &state{}
	}
	touched, now, all, err := w.s.Graph.Touched(ctx, key.Graph, mostTold)
	if err != nil {
		return nil, err
	}
	n := &news{now: seen{Epoch: x.epoch, Step: x.step, Graph: now}, docs: map[string]bool{},
		all: all || was == nil || was.Epoch != x.epoch}
	if !n.all {
		rows, err := w.st.Rows(ctx, places, store.Query{Where: expr.And(expr.Gt("step", was.Step),
			expr.Le("step", x.step)), Cols: []string{"id"}, Limit: mostTold + 1})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			n.docs[store.Str(r, "id")] = true
		}
		for _, d := range touched {
			n.docs[d] = true
		}
		n.ids, n.all = sortedKeys(n.docs), len(n.docs) > mostTold
	}
	if w.told == nil {
		w.told = map[seen]*news{}
	}
	w.told[key] = n
	return n, nil
}

// noted writes that a pin is current, unless somebody changed it meanwhile.
func (w *following) noted(ctx context.Context, pin store.Row, now seen) error {
	raw, err := json.Marshal(now)
	if err != nil || string(raw) == store.Str(pin, "seen") {
		return err
	}
	_, err = w.st.Update(ctx, pins, expr.And(expr.Eq("id", store.Str(pin, "id")),
		expr.Eq("seen", store.Str(pin, "seen"))), "", store.Row{"seen": string(raw)})
	return err
}

// rowsOf reads the members of a pin that a job has to look at, those that somebody took out with them.
func (w *following) rowsOf(ctx context.Context, pin string, n *news) ([]store.Row, error) {
	of, cols := expr.Eq("pin_id", pin), []string{"doc_id", "left_out"}
	if n.all {
		return w.st.Rows(ctx, members, store.Query{Where: of, Cols: cols, Order: []expr.Order{expr.Asc("doc_id")}})
	}
	var out []store.Row
	for some := range slices.Chunk(n.ids, pageSize) {
		got, err := w.st.Rows(ctx, members, store.Query{Where: expr.And(of, expr.In("doc_id", some...)), Cols: cols,
			Order: []expr.Order{expr.Asc("doc_id")}})
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// keptIn are the documents of rows that nobody took out.
func keptIn(rows []store.Row) []string {
	var out []string
	for _, r := range rows {
		if !store.Bool(r, "left_out") {
			out = append(out, store.Str(r, "doc_id"))
		}
	}
	return out
}

// What the groups of documents come from. Each source is behind one interface: meaning and words find topics that
// nobody named, a field and a taxonomy have groups already. Another source is one more entry in sourcesOf, or one more
// of the Labels that a host gives the service.

// source is something that documents are grouped by.
type source interface {
	// by names it.
	by() pb.By
	// about says what can be chosen of it in the scope of the context, and what is missing when nothing can.
	about(ctx context.Context) (*pb.Source, error)
	// given tells whether the groups are there already, so that the corpus is split into them.
	given() bool
	// vectors is what the documents are compared by: meaning or words.
	vectors() pb.By
	// topics gives every point its topic, and says how many there are.
	topics(ctx context.Context, x *sight, g *grouped) (of []int, n int, err error)
}

// sourcesOf are the sources there are, the ones that fit best first. meaning tells whether a model is set up.
func (s *Service) sourcesOf(meaning bool) []source {
	measured := pb.By_BY_WORDS
	if meaning {
		measured = pb.By_BY_MEANING
	}
	var out []source
	for _, l := range s.Labels {
		if l.By() == pb.By_BY_SUBJECT {
			out = append(out, labelsSource{l, measured})
		}
	}
	out = append(out, vectorSource{pb.By_BY_MEANING, meaning}, vectorSource{pb.By_BY_WORDS, true})
	for _, l := range s.Labels {
		if l.By() != pb.By_BY_SUBJECT {
			out = append(out, labelsSource{l, measured})
		}
	}
	return out
}

// sourceOf finds the source that a view names, nil when there is none.
func (s *Service) sourceOf(by pb.By, meaning bool) source {
	for _, x := range s.sourcesOf(meaning) {
		if x.by() == by {
			return x
		}
	}
	return nil
}

// mostly is the part of the documents that a taxonomy has to have filed to be what the topics come from by itself.
const mostly = 0.5

// usual fills in the subjects of a taxonomy where a view leaves open what the topics come from. It stays as it is when
// it names a number of topics or a group to look inside, and when no taxonomy has most of the documents.
func (s *Service) usual(ctx context.Context, m *pb.View) (*pb.View, error) {
	if m.GetBy() != pb.By_BY_UNSPECIFIED || m.GetTopics() != 0 || m.GetInside() != nil {
		return m, nil
	}
	for _, l := range s.Labels {
		if l.By() != pb.By_BY_SUBJECT {
			continue
		}
		all, err := l.Choices(ctx)
		if err != nil || len(all) == 0 || all[0].Share < mostly {
			return m, err
		}
		return &pb.View{By: pb.By_BY_SUBJECT, Of: all[0].Of, Level: m.GetLevel(), Distance: m.GetDistance(),
			MinSize: m.GetMinSize()}, nil
	}
	return m, nil
}

// Sources says what the documents of a scope can be grouped by.
func (s *Service) Sources(ctx context.Context, sc scope.Scope) (*pb.ListClusterSourcesResponse, error) {
	ctx, _, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return nil, err
	}
	out := &pb.ListClusterSourcesResponse{}
	for _, x := range s.sourcesOf(model != "") {
		one, err := x.about(ctx)
		if err != nil {
			return nil, err
		}
		out.Sources = append(out.Sources, one)
	}
	return out, nil
}

// vectorSource finds topics among vectors of the documents.
type vectorSource struct {
	from  pb.By
	ready bool
}

// by is meaning or words.
func (f vectorSource) by() pb.By { return f.from }

// vectors is the same.
func (f vectorSource) vectors() pb.By { return f.from }

// given is false: the topics have to be found.
func (vectorSource) given() bool { return false }

// about says that meaning needs a model.
func (f vectorSource) about(context.Context) (*pb.Source, error) {
	out := &pb.Source{By: f.from}
	if !f.ready {
		out.Missing = "Set up an embedding model"
	}
	return out, nil
}

// topics finds the centres and gives every point the nearest one. What the model has yet to read goes by its words.
// Documents of which no two share a word have nothing to compare, and are one topic.
func (vectorSource) topics(ctx context.Context, x *sight, g *grouped) ([]int, int, error) {
	suggested, err := x.fitOf(ctx, g, 0)
	if err != nil {
		return nil, 0, err
	}
	centres := suggested.centres
	g.suggested = len(centres)
	if n := g.view.topics; n > 0 && n != len(centres) {
		chosen, err := x.fitOf(ctx, g, n)
		if err != nil {
			return nil, 0, err
		}
		centres = chosen.centres
	}
	if len(centres) == 0 {
		centres, g.suggested = [][]float32{make([]float32, g.points.Dims)}, 1
	}
	of := g.points.Assign(centres)
	if g.from == pb.By_BY_MEANING {
		g.points.Complete(x.c.points(pb.By_BY_WORDS), of, len(centres))
	}
	return of, len(centres), nil
}

// labelsSource has groups already. They are compared by meaning where a model is set up.
type labelsSource struct {
	Labels
	measured pb.By
}

// by is that of the labels.
func (f labelsSource) by() pb.By { return f.By() }

// vectors is what the groups are measured by.
func (f labelsSource) vectors() pb.By { return f.measured }

// given is true.
func (labelsSource) given() bool { return true }

// about lists the fields or the taxonomies.
func (f labelsSource) about(ctx context.Context) (*pb.Source, error) {
	out := &pb.Source{By: f.By()}
	var err error
	if out.Choices, err = f.Choices(ctx); err != nil {
		return nil, err
	}
	switch {
	case len(out.Choices) > 0:
	case f.By() == pb.By_BY_SUBJECT:
		out.Missing = "Make a taxonomy first"
	case f.By() == pb.By_BY_LABEL:
		out.Missing = "Have a language model label the documents first"
	default:
		out.Missing = "No field has a few values that many documents share"
	}
	return out, nil
}

// topics are the parts that the corpus was split into.
func (labelsSource) topics(_ context.Context, x *sight, g *grouped) ([]int, int, error) {
	of := make([]int, len(x.c.base))
	for p, b := range x.c.base {
		of[p] = x.c.split.part[b.Medoid]
	}
	g.piles = x.c.split.piles
	return of, len(g.piles), nil
}

// Facts from patterns. The documents of a pattern say the same thing with other values, so the pattern is read once and
// not every document: each place where they differ gets a name. From there on the documents are records with those
// fields, and the records domain takes them to the graph the way people set it (Fields). A model is asked once for a
// pattern at most, however many documents follow it or are yet to come.

const (
	// FieldStep is the step of the LLM Gateway that names the fields of a pattern.
	FieldStep = "read_pattern"

	mostGaps    = 40  // read of one pattern, the ones with the most different values
	firstRead   = 200 // the documents that the fields are proposed from
	mostExample = 4000
	mostField   = 40 // characters of the name of a field
	mostKind    = 60 // characters of the name of a kind
)

// gap is a place where the documents of a pattern differ, as a reader is told about it.
type gap struct {
	Before string   `json:"before"`
	After  string   `json:"after"`
	Values []string `json:"values"`
}

// wording is a pattern as a reader is told about it.
type wording struct {
	Name    string
	Example string
	Gaps    []gap
	Classes []string // of the graph, with entities in the documents
}

// fieldReader names what stands in the gaps of a pattern, and may say where each field goes. It returns a field for
// each gap, in their order, one without a name for a gap that is not worth reading.
type fieldReader interface {
	Read(ctx context.Context, w wording) (name string, fields []Field, err error)
}

// readers are the algorithms that read a pattern.
var readers = algo.NewStage[llmgateway.Generator, fieldReader]("pattern_fields", "words")

// init registers the algorithms.
func init() {
	algo.Register(readers, "words", "Names each place where the documents of a pattern differ by the words around it "+
		"and by what the values look like. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (fieldReader, error) { return nearWords{}, nil })
	algo.Register(readers, byAModel, "A language model reads one document of a pattern and the values in it, names "+
		"the fields, and says which are things and which are facts. One call for a pattern.", struct{}{},
		func(g llmgateway.Generator, _ struct{}) (fieldReader, error) { return modelReader{g}, nil })
}

// ReadPattern reads a pinned pattern and makes its documents records.
func (s *Service) ReadPattern(ctx context.Context, sc scope.Scope, m *pb.ReadPatternRequest, by *commonv1.Author) (
	*pb.Pin, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := pinNamed(ctx, st, m.PinId)
	if err != nil {
		return nil, err
	}
	was := store.Str(r, "record_kind")
	if kindIn(r) != pb.Kind_KIND_PATTERN {
		return nil, fault.Invalid("only a pattern can be read as fields. The documents of a topic have no " +
			"wording in common")
	}
	if was != "" && !m.Again {
		return nil, fault.Invalid("this pattern was read already")
	}
	how, _, err := choose(ctx, s, readers, FieldStep, m.UseModel)
	if err != nil {
		return nil, err
	}
	docs, err := s.membersOf(ctx, st, r)
	if err != nil {
		return nil, err
	}
	got, err := s.read(ctx, how, store.Str(r, "name"), docs)
	if err != nil {
		return nil, err
	}
	if was != "" {
		if err := s.Fields.Drop(ctx, sc, was); err != nil {
			return nil, err
		}
	}
	kind, err := s.Fields.Make(ctx, sc, got, docs[:min(len(docs), firstRead)], by)
	if err != nil {
		return nil, err
	}
	if err := disturb(ctx, st, m.PinId, store.Row{"record_kind": kind}); err != nil {
		return nil, err
	}
	r["record_kind"] = kind
	out, err := s.pinsOf(ctx, st, []store.Row{r})
	if err != nil {
		return nil, err
	}
	return out[0], s.follow(ctx, sc)
}

// membersOf are the documents of a pin, the central one first.
func (s *Service) membersOf(ctx context.Context, st *store.Store, pin store.Row) ([]string, error) {
	rows, err := st.Rows(ctx, members, store.Query{Where: belong(store.Str(pin, "id")), Cols: []string{"doc_id"},
		Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	docs := make([]string, len(rows))
	for i, r := range rows {
		docs[i] = store.Str(r, "doc_id")
	}
	if i := slices.Index(docs, store.Str(pin, "central")); i > 0 {
		docs[0], docs[i] = docs[i], docs[0]
	}
	return docs, nil
}

// read sets some documents side by side, and names the places where they differ.
func (s *Service) read(ctx context.Context, how fieldReader, name string, docs []string) (Reading, error) {
	some := make([]string, 0, setSide)
	for i := range min(len(docs), setSide) {
		some = append(some, docs[i*len(docs)/min(len(docs), setSide)])
	}
	body, err := s.bodies(ctx, some)
	if err != nil {
		return Reading{}, err
	}
	var all []string
	for _, id := range some {
		d, ok := body[id]
		if _, is := record.Of(d.Meta); is {
			return Reading{}, fault.Invalid("these documents are records with fields already. Open Records to " +
				"choose which fields go to the graph")
		}
		if ok {
			all = append(all, d.Body)
		}
	}
	f, ds := textutil.LearnForm(all)
	if len(ds) == 0 {
		return Reading{}, fault.Invalid("the documents of this pattern do not differ, so there are no " +
			"fields to read")
	}
	f, ds = largest(f, ds)
	w := wording{Name: name, Example: Short(all[0], mostExample)}
	for _, d := range ds {
		g := gap{Before: d.Before, After: d.After}
		for _, v := range d.Values[:min(len(d.Values), mostValues)] {
			g.Values = append(g.Values, v.Text)
		}
		w.Gaps = append(w.Gaps, g)
	}
	classes, err := s.classes(ctx, some)
	if err != nil {
		return Reading{}, err
	}
	for _, c := range classes {
		w.Classes = append(w.Classes, c.Label)
	}
	called, fields, err := how.Read(ctx, w)
	if err != nil {
		return Reading{}, err
	}
	return readingOf(cmp.Or(called, kindName(name)), f, fields)
}

// largest keeps the gaps with the most different values when there are too many, in the order of the text.
func largest(f textutil.Form, ds []textutil.Difference) (textutil.Form, []textutil.Difference) {
	if len(ds) <= mostGaps {
		return f, ds
	}
	order := make([]int, len(ds))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(ds[b].Different, ds[a].Different) })
	order = order[:mostGaps]
	slices.Sort(order)
	out, kept := textutil.Form{Words: f.Words}, make([]textutil.Difference, 0, mostGaps)
	for _, i := range order {
		out.Gaps, kept = append(out.Gaps, f.Gaps[i]), append(kept, ds[i])
	}
	return out, kept
}

// readingOf puts the names into the form. No two fields have the same name, and gaps without one are left out.
func readingOf(name string, f textutil.Form, fields []Field) (Reading, error) {
	out := Reading{Name: Short(name, mostKind), Form: textutil.Form{Words: f.Words}}
	taken, now := map[string]bool{}, map[string]string{}
	for i, x := range fields[:min(len(fields), len(f.Gaps))] {
		if x.Name == "" {
			continue
		}
		said := fieldName(x.Name)
		x.Name = said
		for n := 2; taken[x.Name]; n++ {
			x.Name = said + "_" + strconv.Itoa(n)
		}
		taken[x.Name] = true
		if _, ok := now[said]; !ok {
			now[said] = x.Name
		}
		g := f.Gaps[i]
		g.Name = x.Name
		out.Form.Gaps = append(out.Form.Gaps, g)
		if x.Called != "" {
			out.Fields = append(out.Fields, x)
		}
	}
	for i, x := range out.Fields {
		if x.About != "" {
			out.Fields[i].About = now[fieldName(x.About)]
		}
	}
	if len(out.Form.Gaps) == 0 {
		return out, fault.Invalid("nothing in this pattern is worth reading as a field")
	}
	return out, nil
}

// fieldName is a name as fields have it: small letters, digits and underscores.
func fieldName(s string) string {
	parts := strings.FieldsFunc(textutil.Fold(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	name := strings.Join(parts, "_")
	if r := []rune(name); len(r) > mostField {
		name = strings.TrimRight(string(r[:mostField]), "_")
	}
	return cmp.Or(name, "value")
}

// nearWords names a gap after the word before or behind it, or after what its values look like.
type nearWords struct{}

// small are the words that say nothing about what follows them.
var small = strings.Fields("a an the for on in at by of with after before is are was were and or as to from into " +
	"than via it its has had have been be not no")

// Read names the gaps. The records domain proposes where they go.
func (nearWords) Read(_ context.Context, w wording) (string, []Field, error) {
	out := make([]Field, len(w.Gaps))
	for i, g := range w.Gaps {
		out[i].Name = g.name()
	}
	return "", out, nil
}

// name finds a name for one gap.
func (g gap) name() string {
	before, after := strings.Fields(textutil.Fold(g.Before)), strings.Fields(textutil.Fold(g.After))
	last, first, shape := "", "", g.shape()
	if len(before) > 0 {
		last = letters(before[len(before)-1])
	}
	if len(after) > 0 {
		first = letters(after[0])
	}
	way := last == "from" || last == "to"
	switch {
	case shape != "" && shape != "number":
		return shaped(last, shape, way)
	case telling(last):
		return last
	case shape == "number" && telling(first):
		return first
	case way:
		return last
	}
	for _, b := range slices.Backward(before) {
		if b = letters(b); telling(b) {
			return b
		}
	}
	return "value"
}

// shaped is the name for values that look like something of their own, such as from_ip.
func shaped(last, shape string, way bool) string {
	if way {
		return last + "_" + shape
	}
	return shape
}

// telling tells whether a word says something about what stands beside it.
func telling(word string) bool { return word != "" && !slices.Contains(small, word) }

// letters is the last run of letters of a word, such as user of "for:user=".
func letters(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

// shape is what all values look like, empty when they have nothing in common.
func (g gap) shape() string {
	for _, s := range []struct {
		name string
		is   func(string) bool
	}{
		{"ip", func(v string) bool { _, err := netip.ParseAddr(v); return err == nil }},
		{"number", func(v string) bool { return expr.IsNumber(strings.TrimSuffix(v, "%")) }},
		{"time", isTime},
		{"url", func(v string) bool { u, err := url.Parse(v); return err == nil && u.Scheme != "" && u.Host != "" }},
		{"email", func(v string) bool { return strings.Count(v, "@") == 1 && strings.Contains(v, ".") }},
		{"path", func(v string) bool { return strings.HasPrefix(v, "/") || strings.Contains(v, `:\`) }},
	} {
		full := slices.DeleteFunc(slices.Clone(g.Values), func(v string) bool { return v == "" })
		if len(full) > 0 && !slices.ContainsFunc(full, func(v string) bool { return !s.is(v) }) {
			return s.name
		}
	}
	return ""
}

// isTime tells whether a value is a date or a time of the day.
func isTime(v string) bool {
	if expr.IsDate(v) {
		return true
	}
	digits := 0
	for _, r := range v {
		switch {
		case unicode.IsDigit(r):
			digits++
		case !strings.ContainsRune(":-/.,+TZ ", r):
			return false
		}
	}
	return digits >= 4 && strings.ContainsAny(v, ":-/")
}

// kindName makes a name for one document of a pattern from that of the pattern: its words up to the first gap, without
// those that lead to it.
func kindName(name string) string {
	words := strings.Fields(strings.ReplaceAll(name, Gap, " "+Gap+" "))
	if at := slices.Index(words, Gap); at >= 0 {
		words = words[:at]
		if len(words) > 2 {
			words = words[:len(words)-1]
		}
		for len(words) > 1 && slices.Contains(small, textutil.Fold(words[len(words)-1])) {
			words = words[:len(words)-1]
		}
	}
	out := strings.Trim(strings.Join(words[:min(len(words), 6)], " "), ",;:.-()[]\"' ")
	if utf8.RuneCountInString(out) < 3 {
		return "Message"
	}
	r, n := utf8.DecodeRuneInString(out)
	return string(unicode.ToUpper(r)) + out[n:]
}

// modelReader has a language model read a pattern.
type modelReader struct{ gen llmgateway.Generator }

// saidField is what the model says about a gap.
type saidField struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
	Goes   string `json:"goes"`
	Called string `json:"called"`
	About  int    `json:"about"`
}

// Read makes one call.
func (m modelReader) Read(ctx context.Context, w wording) (string, []Field, error) {
	type numberedGap struct {
		Number int `json:"number"`
		gap
	}
	gaps := make([]numberedGap, len(w.Gaps))
	for i, g := range w.Gaps {
		gaps[i] = numberedGap{i + 1, g}
	}
	list, err := lines(gaps)
	if err != nil {
		return "", nil, err
	}
	var out struct {
		Name   string      `json:"name"`
		Fields []saidField `json:"fields"`
	}
	err = ask(ctx, m.gen, question{step: FieldStep, system: prompts.Text("clusters/read_pattern"),
		text: prompts.Fill("clusters/read_pattern_message", "pattern", w.Name, "example", w.Example, "gaps", list,
			"classes", cmp.Or(strings.Join(w.Classes, ", "), "none yet")),
		answer: map[string]any{"name": aText, "fields": listOf(map[string]any{"number": aNumber, "name": aText,
			"goes": oneOf("thing", "fact", "nothing"), "called": aText, "about": aNumber})}}, &out)
	if err != nil {
		return "", nil, err
	}
	fields := fieldsOf(out.Fields, len(gaps))
	if !slices.ContainsFunc(fields, func(f Field) bool { return f.Name != "" }) {
		return "", nil, fmt.Errorf("the model named no field")
	}
	return strings.TrimSpace(out.Name), fields, nil
}

// fieldsOf reads what a model says about the gaps. A fact about something that is no thing is about the document.
func fieldsOf(list []saidField, gaps int) []Field {
	out := make([]Field, gaps)
	by := map[int]saidField{}
	for _, f := range list {
		if f.Number >= 1 && f.Number <= gaps && strings.TrimSpace(f.Name) != "" {
			by[f.Number] = f
		}
	}
	for n, f := range by {
		x := Field{Name: f.Name, Thing: f.Goes == "thing"}
		if f.Goes == "thing" || f.Goes == "fact" {
			plain := strings.ReplaceAll(fieldName(f.Name), "_", " ")
			x.Called = Short(cmp.Or(strings.TrimSpace(f.Called), plain), mostTitle)
		}
		if about := by[f.About]; f.Goes == "fact" && f.About != n && about.Goes == "thing" {
			x.About = about.Name
		}
		out[n-1] = x
	}
	return out
}

// Topics by meaning need a vector from an embedding model for each wording. A job has the model read one document of
// each, a slice at a time, so that a slow model on the same machine is fine too. Only one job reads for a scope at a
// time, and nothing is read twice.

const (
	// ReadKind is the kind of the jobs that have a model read documents.
	ReadKind = "clusters.read"

	slice     = 960              // the documents of one job
	batch     = 96               // the documents of one call
	readChars = 6000             // of a document
	silent    = 2 * time.Minute  // a job that said nothing for this long is lost
	pause     = 10 * time.Minute // after a model did not answer

	// readingKey is where it says that a model is reading, or why it is not, with the name of the model behind it.
	readingKey = "clusters.reading "
)

// know loads what the model has read from the store. A corpus that was asked before has most of it already.
func (s *Service) know(ctx context.Context, st *store.Store, c *corpus, model string) error {
	if c.model != model {
		c.model, c.dims, c.read = model, 0, map[string]Vector{}
		c.forget()
		return pages(ctx, st, vectors, expr.Eq("model", model), c.learn)
	}
	for some := range slices.Chunk(c.unread(), pageSize) {
		rows, err := st.Rows(ctx, vectors, store.Query{Where: expr.And(expr.Eq("model", model),
			expr.In("id", some...))})
		if err != nil {
			return err
		}
		if err := c.learn(rows); err != nil {
			return err
		}
	}
	return nil
}

// learn takes in vectors. One of an older text of its document does not count.
func (c *corpus) learn(rows []store.Row) error {
	for _, r := range rows {
		i, ok := c.at[store.Str(r, "id")]
		if !ok || c.docs[i].stamp != store.Str(r, "stamp") {
			continue
		}
		v, err := unpack(store.Str(r, "vector"))
		if err != nil {
			return err
		}
		if c.dims == 0 {
			c.dims = len(v.Small)
		}
		if len(v.Small) == c.dims && c.read[c.docs[i].id].Empty() {
			c.read[c.docs[i].id] = v
			c.forget()
		}
	}
	return nil
}

// enough tells whether the model has read so much that topics can be found by meaning. The few documents that are left
// go to the topic whose wording is the closest until they are read too.
func enough(r *pb.Reading) bool { return r == nil || 10*(r.Total-r.Done) <= r.Total }

// ready brings what the model read up to date. While documents are missing, it has them read
// and tells how far that is.
func (s *Service) ready(ctx context.Context, st *store.Store, c *corpus, model string) (*pb.Reading, error) {
	if err := s.know(ctx, st, c, model); err != nil {
		return nil, err
	}
	left := len(c.unread())
	if left == 0 {
		return nil, nil
	}
	out := &pb.Reading{Done: basic.Int32(len(c.base) - left), Total: basic.Int32(len(c.base))}
	note, at, err := heard(ctx, st, model)
	if err != nil {
		return nil, err
	}
	if note != "" && time.Since(at) < pause {
		out.Note = note
		return out, nil
	}
	return out, s.fileReading(ctx, st)
}

// fileReading files a job that goes on reading, at most one every ten seconds. Nothing is read for somebody who may
// not ask a model.
func (s *Service) fileReading(ctx context.Context, st *store.Store) error {
	if !mayAsk(ctx) {
		return nil
	}
	return s.file(ctx, st.Scope(), ReadKind, strconv.FormatInt(time.Now().Unix()/10, 10), time.Time{})
}

// claim takes the right to read for a job, false when another one is reading.
func claim(ctx context.Context, st *store.Store, model string) (bool, error) {
	mine := false
	err := st.Exclusive(ctx, "clusters.read", func(ctx context.Context) error {
		note, at, err := heard(ctx, st, model)
		if err != nil {
			return err
		}
		if note == "" && time.Since(at) < silent {
			return nil
		}
		mine = true
		return say(ctx, st, model, "")
	})
	return mine, err
}

// say writes that a model is reading, or why it is not.
func say(ctx context.Context, st *store.Store, model, note string) error {
	return st.KVSet(ctx, readingKey+model, map[string]any{"note": note, "at": store.Now()})
}

// heard is what say wrote last about a model and when, long ago when it is not reading.
func heard(ctx context.Context, st *store.Store, model string) (note string, at time.Time, err error) {
	v, err := st.KVGet(ctx, readingKey+model, nil)
	r, _ := v.(map[string]any)
	return store.Str(r, "note"), bitemporal.Moment(store.Str(r, "at")), err
}

// Read is the handler of clusters.read jobs. It reads a slice of the documents and files the next one.
func (s *Service) Read(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	e, model, err := s.model(ctx)
	if err != nil || e == nil {
		return nil, err
	}
	if mine, err := claim(ctx, st, model); err != nil || !mine {
		return nil, err
	}
	more, err := s.readSlice(ctx, st, e)
	if err != nil {
		slog.WarnContext(ctx, "documents could not be read for clusters", "model", model, "error", err)
		return nil, say(context.WithoutCancel(ctx), st, model, "The embedding model did not answer: "+
			Short(err.Error(), 200))
	}
	if err := st.KVSet(ctx, readingKey+model, nil); err != nil {
		return nil, err
	}
	if more {
		return nil, s.file(ctx, j.Scope, ReadKind, "after "+strconv.FormatInt(j.ID, 10), time.Time{})
	}
	return nil, s.Changed(ctx, j.Scope)
}

// readSlice reads the next documents and tells whether there are more.
func (s *Service) readSlice(ctx context.Context, st *store.Store, e docs.Embedder) (bool, error) {
	var ids []string
	stamps, all := map[string]string{}, map[string]bool{}
	more := false
	err := s.withCorpus(ctx, st, func(c *corpus) error {
		if err := s.know(ctx, st, c, e.Name()); err != nil {
			return err
		}
		ids = c.unread()
		more = len(ids) > slice
		ids = ids[:min(len(ids), slice)]
		for _, id := range ids {
			stamps[id] = c.docs[c.at[id]].stamp
		}
		if len(ids) == 0 {
			for id := range c.at {
				all[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return false, forgetOld(ctx, st, all)
	}
	for some := range slices.Chunk(ids, batch) {
		if err := s.readSome(ctx, st, e, some, stamps); err != nil {
			return false, err
		}
	}
	return more, nil
}

// readSome has the model read a few documents and keeps the vectors.
func (s *Service) readSome(ctx context.Context, st *store.Store, e docs.Embedder, ids []string,
	stamps map[string]string) error {
	body, err := s.bodies(ctx, ids)
	if err != nil {
		return err
	}
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = wordsFor(body[id])
	}
	vs, err := e.Embed(ctx, texts)
	if err != nil {
		return err
	}
	if len(vs) != len(ids) {
		return fmt.Errorf("it gave %d vectors for %d texts", len(vs), len(ids))
	}
	rows := make([]store.Row, len(ids))
	for i, id := range ids {
		rows[i] = store.Row{"id": id, "model": e.Name(), "stamp": stamps[id], "vector": pack(vs[i])}
	}
	err = st.InTx(ctx, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, vectors, expr.In("id", ids...)); err != nil {
			return err
		}
		if err := st.InsertMany(ctx, vectors, rows); err != nil {
			return err
		}
		return say(ctx, st, e.Name(), "")
	})
	if err != nil {
		return err
	}
	counted(stepRead, len(ids))
	return s.lost(ctx, ids, func(gone []string) error {
		_, err := st.Delete(ctx, vectors, expr.In("id", gone...))
		return err
	})
}

// wordsFor is what the model reads of a document: its title and its beginning. A source without a title is called by
// its reference, such as the number of a ticket, which says nothing about its subject.
func wordsFor(d documents.Document) string {
	s := d.Body
	if d.Title != "" && d.Title != d.SourceRef {
		s = d.Title + "\n" + s
	}
	if utf8.RuneCountInString(s) > readChars {
		s = string([]rune(s)[:readChars])
	}
	return s
}

// forgetOld drops the vectors of documents that are not grouped any more.
func forgetOld(ctx context.Context, st *store.Store, all map[string]bool) error {
	have, err := st.Distinct(ctx, vectors, nil, "id")
	if err != nil {
		return err
	}
	var old []string
	for id := range have {
		if s, ok := id.(string); ok && !all[s] {
			old = append(old, s)
		}
	}
	for some := range slices.Chunk(old, pageSize) {
		if _, err := st.Delete(ctx, vectors, expr.In("id", some...)); err != nil {
			return err
		}
	}
	return nil
}

//nolint:gosec // it is cut to fit
