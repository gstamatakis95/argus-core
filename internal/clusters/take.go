// Taking in the documents. Every document is read once: its wording is kept in a table, and what changes after that is
// heard from the change feed of the document store. Each step takes in a page of changes and can be repeated. Looking
// at the clusters takes in what is new for a moment, and a job goes on when that was not enough. A process keeps the
// wordings in memory (corpus.go) and reads only the steps it has not seen.

package clusters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
func patterner(ctx context.Context) (grouping.Patterner, string, error) {
	spec := kset.Algorithm(ctx, grouping.Patterns.Name())
	how, err := grouping.Patterns.Build(struct{}{}, spec, nil)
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
	how   grouping.Patterner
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
func (w *written) settle(how grouping.Patterner, id string, d documents.Document, here bool, old store.Row,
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
