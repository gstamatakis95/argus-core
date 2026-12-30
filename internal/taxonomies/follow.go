// The work on taxonomies. A change of the documents or of a tree files one job per scope and window. The job drafts a
// tree that has none yet, files the documents that changed, files again those that a change of the tree touches, has
// subjects learn from their documents, and looks for changes that the documents call for. It works in small steps, each
// of which can be repeated, and files another job when a minute was not enough.

package taxonomies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// FollowKind is the kind of the jobs that work on the taxonomies.
	FollowKind = "taxonomies.follow"

	window   = 5 * time.Second // changes are collected before a job looks at them together
	shift    = time.Minute     // one job goes on for this long
	lease    = 5 * time.Minute // a job that said nothing for this long is lost
	pageSize = 200             // documents read at a time

	claims = "taxonomies" // the lock over who works on which taxonomy

	versionKey = "taxonomies.version" // the state of the documents that every taxonomy has reached
)

// The states of the work on a taxonomy.
const (
	drafting = "drafting"
	filing   = "filing"
	ready    = "ready"
	failed   = "failed"
)

// Changed files a job after something in a scope changed. It costs next to nothing when it is called again in the same
// window, and three small reads when there is nothing to do.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	end := time.Now().UnixNano()/int64(window) + 1
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	c, st, err := s.in(ctx, sc)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, trees, nil); err != nil || n == 0 {
		return err
	}
	version, err := s.Docs.Version(c)
	if err != nil {
		return err
	}
	if known, err := st.KVGet(c, versionKey, ""); err != nil || known == version {
		return err
	}
	if err := s.file(ctx, sc, strconv.FormatInt(end, 10), time.Unix(0, end*int64(window))); err != nil {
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

// soon files a job that runs now. Its key is one that no job had, because that of a finished one stays taken.
func (s *Service) soon(ctx context.Context, sc scope.Scope) error {
	return s.file(ctx, sc, textutil.NewID("now"), time.Now())
}

// Rethink files a job after the settings of a scope changed, because they may name other algorithms.
func (s *Service) Rethink(ctx context.Context, sc scope.Scope) error {
	c, st, err := s.in(ctx, sc)
	if err != nil {
		return err
	}
	if n, err := st.Count(c, trees, nil); err != nil || n == 0 {
		return err
	}
	return s.soon(ctx, sc)
}

// busy says that a changed tree is not up to date, and files the job that brings it there. change is its id, empty when
// nothing changed.
func (s *Service) busy(ctx context.Context, st *store.Store, tax, change string) error {
	if change == "" {
		return nil
	}
	if err := ask(ctx, st, tax, store.Row{}); err != nil {
		return err
	}
	return s.soon(ctx, st.Scope())
}

// ask notes that there is new work on a taxonomy, also for a job that is at it. Its end does not say then that the
// taxonomy is ready.
func ask(ctx context.Context, st *store.Store, tax string, vals store.Row) error {
	return st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, tax)
		if err != nil || p == nil {
			return err
		}
		vals["asked"] = store.Int(p, "asked") + 1
		if store.Str(p, "state") == ready {
			vals["state"] = filing
		}
		return note(ctx, st, tax, vals)
	})
}

// Follow is the handler of taxonomies.follow jobs.
func (s *Service) Follow(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	left, err := s.CatchUp(ctx, j.Scope, time.Now().Add(shift))
	if left {
		at := time.Now().Add(time.Second)
		err = errors.Join(err, s.file(ctx, j.Scope, "after "+strconv.FormatInt(j.ID, 10), at))
	}
	return nil, err
}

// CatchUp works on every taxonomy of a scope until it is up to date or the time is over, and tells whether something is
// left to do. One that fails says so and does not keep the others waiting.
func (s *Service) CatchUp(ctx context.Context, sc scope.Scope, until time.Time) (bool, error) {
	ctx, st, err := s.in(ctx, sc)
	if err != nil {
		return false, err
	}
	if err := kset.Known(ctx); err != nil {
		return false, err
	}
	version, err := s.Docs.Version(ctx)
	if err != nil {
		return false, err
	}
	all, err := st.Rows(ctx, trees, store.Query{Order: byAge})
	if err != nil {
		return false, err
	}
	left := false
	var failures []error
	for _, tax := range all {
		more, err := s.work(ctx, st, tax, version, until)
		if ctx.Err() != nil {
			return false, errors.Join(err, ctx.Err())
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("the taxonomy %s: %w", store.Str(tax, "name"), err))
		}
		left = left || more
	}
	if left || len(failures) > 0 {
		return left, errors.Join(failures...)
	}
	return false, st.KVSet(ctx, versionKey, version)
}

// claim takes the right to work on a taxonomy, false when another job is working on it.
func claim(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	var out store.Row
	return out, st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, id)
		if err != nil || p == nil {
			return err
		}
		if until, err := time.Parse(time.RFC3339Nano, store.Str(p, "held_until")); err == nil &&
			time.Now().Before(until) {
			return nil
		}
		out = p
		return hold(ctx, st, id)
	})
}

// hold says that the work goes on.
func hold(ctx context.Context, st *store.Store, id string) error {
	return note(ctx, st, id, store.Row{"held_until": time.Now().Add(lease).UTC().Format(time.RFC3339Nano)})
}

// note writes how far the work on a taxonomy is.
func note(ctx context.Context, st *store.Store, id string, vals store.Row) error {
	_, err := st.Update(ctx, progress, expr.Eq("id", id), "", vals)
	return err
}

// work brings one taxonomy up to date and tells whether something is left to do.
func (s *Service) work(ctx context.Context, st *store.Store, tax store.Row, version string, until time.Time) (bool,
	error) {
	id := store.Str(tax, "id")
	p, err := claim(ctx, st, id)
	if err != nil || p == nil {
		return p == nil, err
	}
	vals, left, err := s.bring(ctx, st, tax, p, version, until)
	if vals == nil {
		vals = store.Row{}
		if err != nil && ctx.Err() == nil {
			vals["note"] = sentence(err)
		}
	}
	return left, errors.Join(err, release(context.WithoutCancel(ctx), st, id, vals, store.Int(p, "asked")))
}

// release notes what came of the work and lets go of the taxonomy. When its tree changed since asked, it is not ready,
// whatever the work found: another job counts again.
func release(ctx context.Context, st *store.Store, id string, vals store.Row, asked int64) error {
	return st.Exclusive(ctx, claims, func(ctx context.Context) error {
		p, err := st.Get(ctx, progress, id)
		if err != nil || p == nil {
			return err
		}
		if vals["state"] == ready && store.Int(p, "asked") != asked {
			vals["state"] = filing
		}
		vals["held_until"] = nil
		return note(ctx, st, id, vals)
	})
}

// bring does the work on a taxonomy that this job holds. It returns what to note at the end.
func (s *Service) bring(ctx context.Context, st *store.Store, tax, p store.Row, version string, until time.Time) (
	store.Row, bool, error) {
	said := ""
	if state := store.Str(p, "state"); state == drafting || state == failed {
		err := s.draft(ctx, st, tax)
		if errors.Is(err, errWaits) {
			return store.Row{"state": drafting, "note": sentence(err)}, false, nil
		}
		if err != nil && !errors.Is(err, shape.ErrModel) {
			return store.Row{"state": failed, "note": sentence(err)}, false, err
		}
		if err != nil {
			said = sentence(err)
		}
	}
	w, err := s.worker(ctx, st, tax)
	if err != nil {
		return nil, false, err
	}
	w.held = true
	if w.p, err = st.Get(ctx, progress, w.id); err != nil {
		return nil, false, err
	}
	more, err := w.round(ctx, version, until)
	if err != nil {
		return nil, false, err
	}
	stats, err := w.stats(ctx)
	if err != nil {
		return nil, false, err
	}
	if w.said != nil {
		said = sentence(w.said)
	}
	out := store.Row{"state": filing, "note": said, "stats": store.Normalize(stats)}
	if !more {
		out["state"] = ready
	}
	return out, more, nil
}

// round files what waits, and settles the tree once everything is filed. It is true when there is more to do.
func (w *worker) round(ctx context.Context, version string, until time.Time) (bool, error) {
	if err := w.switched(ctx); err != nil {
		return false, err
	}
	if store.Bool(w.p, "relearn") {
		return true, w.relearn(ctx)
	}
	if err := w.reconcile(ctx); err != nil {
		return false, err
	}
	done, err := w.feed(ctx, version, until)
	if err != nil || !done {
		return true, err
	}
	return w.settle(ctx)
}

// sentence is an error as a person reads it, cut when it is long.
func sentence(err error) string {
	r := []rune(strings.Join(strings.Fields(err.Error()), " "))
	if len(r) > 0 && r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r[:min(len(r), 300)])
}

// worker files documents under one tree.
type worker struct {
	s     *Service
	st    *store.Store
	tax   store.Row
	id    string
	t     *shape.Tree
	p     store.Row
	filer shape.Filer
	spec  string        // which algorithm files, with its parameters
	pupil shape.Learner // the filer when it can learn, also while another one stands in for it
	said  error         // what a model did not do
	held  bool          // this job has claimed the taxonomy
}

// worker reads a tree to file documents under it.
func (s *Service) worker(ctx context.Context, st *store.Store, tax store.Row) (*worker, error) {
	t, err := s.load(ctx, st, tax)
	if err != nil {
		return nil, err
	}
	w := &worker{s: s, st: st, tax: tax, id: store.Str(tax, "id"), t: t}
	return w, w.choose(ctx)
}

// current reads those of some documents that hold now, with their texts.
func (s *Service) current(ctx context.Context, ids []string) ([]documents.Document, error) {
	var out []documents.Document
	for some := range slices.Chunk(ids, pageSize) {
		ds, err := s.Docs.List(ctx, documents.Query{IDs: some, Body: true})
		if err != nil {
			return nil, err
		}
		out = append(out, slices.DeleteFunc(ds, func(d documents.Document) bool {
			return d.Superseded || d.Period.Void
		})...)
	}
	return out, nil
}

// textOf is a document as the algorithms take it.
func textOf(d documents.Document) shape.Text {
	return shape.Text{ID: d.ID, Title: d.Title, Body: d.Body}
}

// refile files documents, whatever was known of them. One that is gone has no place any more.
func (w *worker) refile(ctx context.Context, ids []string) error {
	for some := range slices.Chunk(ids, pageSize) {
		ds, err := w.s.current(ctx, some)
		if err != nil {
			return err
		}
		ts := make([]shape.Text, len(ds))
		for i, d := range ds {
			ts[i] = textOf(d)
		}
		places, err := w.filer.File(ctx, w.t, ts)
		if errors.Is(err, shape.ErrModel) {
			w.said, err = err, nil
		}
		if err == nil && len(places) != len(ts) {
			err = fmt.Errorf("the algorithm that files gave %d answers for %d documents", len(places), len(ts))
		}
		if err != nil {
			return err
		}
		rows, err := w.decided(ctx, ds, ts, places)
		if err != nil {
			return err
		}
		if err := w.replace(ctx, some, rows); err != nil {
			return err
		}
		countFiled(rows)
		if err := w.goesOn(ctx); err != nil {
			return err
		}
	}
	return nil
}

// goesOn says that the job is still at the taxonomy. Work on one that nobody holds, such as filing a single document
// for a person, says nothing.
func (w *worker) goesOn(ctx context.Context) error {
	if !w.held {
		return nil
	}
	return hold(ctx, w.st, w.id)
}

// replace puts new rows in the place of those of some documents. They get the next step, under a lock that is held
// until they are there, so that who reads the steps in their order misses none.
func (w *worker) replace(ctx context.Context, ids []string, rows []store.Row) error {
	return w.st.Exclusive(ctx, "filings of "+w.id, func(ctx context.Context) error {
		p, err := w.st.Get(ctx, progress, w.id)
		if err != nil || p == nil {
			return err
		}
		step := store.Int(p, "step") + 1
		for _, r := range rows {
			r["step"] = step
		}
		if _, err := w.st.Delete(ctx, filings, of(w.id, expr.In("doc_id", ids...))); err != nil {
			return err
		}
		if err := w.st.InsertMany(ctx, filings, rows); err != nil {
			return err
		}
		return note(ctx, w.st, w.id, store.Row{"step": step})
	})
}

// decided puts what people decided before what was found, and makes the rows.
func (w *worker) decided(ctx context.Context, ds []documents.Document, ts []shape.Text, places [][]shape.Place) (
	[]store.Row, error) {
	refs := make([]string, len(ds))
	for i, d := range ds {
		refs[i] = d.SourceRef
	}
	got, err := w.st.Rows(ctx, choices, store.Query{Where: of(w.id, expr.In("source_ref", refs...))})
	if err != nil {
		return nil, err
	}
	by := map[string][]store.Row{}
	for _, c := range got {
		by[store.Str(c, "source_ref")] = append(by[store.Str(c, "source_ref")], c)
	}
	var out []store.Row
	for i, d := range ds {
		found := w.checked(places[i], ts[i])
		for _, c := range by[d.SourceRef] {
			sub := store.Str(c, "subject_id")
			found = slices.DeleteFunc(found, func(p shape.Place) bool { return p.Subject == sub })
			if _, there := w.t.Get(sub); there && !store.Bool(c, "keep_out") {
				out = append(out, w.row(d, shape.PlaceIn(w.t, sub, ts[i]), byPerson))
				found = append(found, shape.Place{})
			}
		}
		if len(found) == 0 {
			out = append(out, w.row(d, shape.Opening(ts[i]), byArgus))
		}
		for _, p := range found {
			if p.Subject != "" {
				out = append(out, w.row(d, p, map[bool]string{true: byModel, false: byArgus}[p.ByModel]))
			}
		}
	}
	return out, nil
}

// checked leaves out places under subjects that are not there, and finds a quote for those without one.
func (w *worker) checked(found []shape.Place, x shape.Text) []shape.Place {
	var out []shape.Place
	for _, p := range found {
		if _, ok := w.t.Get(p.Subject); !ok {
			continue
		}
		if p.Quote == "" {
			q := shape.PlaceIn(w.t, p.Subject, x)
			p.Quote, p.Start, p.End = q.Quote, q.Start, q.End
		}
		out = append(out, p)
	}
	return out
}

// Who filed a document, as rows hold it.
const (
	byArgus  = "argus" // without a language model
	byModel  = "model"
	byPerson = "person"
)

// row is a document under a subject, or under none for an empty place.
func (w *worker) row(d documents.Document, p shape.Place, by string) store.Row {
	return store.Row{"taxonomy_id": w.id, "subject_id": p.Subject, "doc_id": d.ID, "day": dayOf(d), "score": p.Score,
		"found_by": by,
		"quote":    p.Quote, "from_at": p.Start, "to_at": p.End}
}

// feed files the documents that changed, by the change feed when the document store keeps one. It is false when the
// time was over before the end. A scope that was copied from another one starts from the beginning, because the feed
// of its documents is another one.
func (w *worker) feed(ctx context.Context, version string, until time.Time) (bool, error) {
	if !w.s.Docs.Store.Capabilities().Feed {
		return true, w.compare(ctx, version)
	}
	at, own := store.Str(w.p, "feed"), w.st.Scope().Key()
	if store.Str(w.p, "scope") != own {
		at = ""
	}
	for {
		got, err := w.s.Docs.Changes(ctx, at, pageSize)
		if err != nil || len(got) == 0 {
			return err == nil, err
		}
		var ids []string
		for _, c := range got {
			for _, id := range []string{c.Previous, c.DocID} {
				if id != "" && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		if err := w.refile(ctx, ids); err != nil {
			return false, err
		}
		at = got[len(got)-1].Cursor
		if err := note(ctx, w.st, w.id, store.Row{"feed": at, "scope": own}); err != nil {
			return false, err
		}
		if err := hold(ctx, w.st, w.id); err != nil {
			return false, err
		}
		if time.Now().After(until) {
			return false, nil
		}
	}
}

// compare files the documents that are not filed, and those with another text, for a document store without a feed.
func (w *worker) compare(ctx context.Context, version string) error {
	if version != "" && store.Str(w.p, "version") == version {
		return nil
	}
	have, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id), Cols: []string{"doc_id", "created_at"}})
	if err != nil {
		return err
	}
	since := map[string]string{}
	for _, r := range have {
		since[store.Str(r, "doc_id")] = store.Str(r, "created_at")
	}
	ds, err := w.s.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(ds)+len(since))
	for _, d := range ds {
		ids = append(ids, d.ID)
		delete(since, d.ID)
	}
	for id := range since {
		ids = append(ids, id)
	}
	if err := w.refile(ctx, ids); err != nil {
		return err
	}
	return note(ctx, w.st, w.id, store.Row{"version": version, "scope": w.st.Scope().Key()})
}

// sign says what a subject is found by while it has learned nothing: its name, and how it is described. After that it
// is the words it learned, which are others when it absorbed a subject.
func sign(s shape.Subject) string {
	without := strings.Join(append([]string{""}, s.Without...), " -")
	if len(s.Words) > 0 {
		return "learned " + s.WordsID + without
	}
	return s.Label + "\n" + strings.Join(s.Others, "\n") + "\n" + s.Definition + without
}

// reconcile files documents again that a change of the tree touches. All of them are filed again, page by page, when a
// person's new subject at the top may be about any document, or when the filer compares with the whole tree.
func (w *worker) reconcile(ctx context.Context) error {
	now := map[string]any{}
	for _, x := range w.t.Subjects {
		now[x.ID] = sign(x)
	}
	in, again := w.touched(store.Map(w.p, "tree"), now)
	if len(in) == 0 {
		return nil
	}
	if flat, ok := w.filer.(shape.Flat); again || ok && flat.Flat() {
		if err := w.afresh(ctx, nil); err != nil {
			return err
		}
	}
	ids, err := w.docs(ctx, expr.In("subject_id", in...))
	if err != nil {
		return err
	}
	if err := w.refile(ctx, ids); err != nil {
		return err
	}
	return note(ctx, w.st, w.id, store.Row{"tree": now})
}

// touched are the subjects whose documents may belong elsewhere now: those that are gone, and those beside a subject
// that is new or found by other words. It is true when a person made one at the top.
func (w *worker) touched(was, now map[string]any) ([]string, bool) {
	var in []string
	again := false
	for _, x := range w.t.Subjects {
		switch {
		case was[x.ID] == now[x.ID]:
		case x.Parent == "":
			in = append(append(in, w.t.Below(x.ID)...), "")
			again = again || x.ByPerson
		default:
			in = append(in, w.t.Below(x.Parent)...)
		}
	}
	for id := range was {
		if now[id] == nil {
			in = append(in, id)
		}
	}
	return in, again
}

// docs are the documents filed in some places, each once.
func (w *worker) docs(ctx context.Context, where expr.Expr) ([]string, error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id, where), Cols: []string{"doc_id"},
		Order: []expr.Order{expr.Asc("doc_id")}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if id := store.Str(r, "doc_id"); len(out) == 0 || out[len(out)-1] != id {
			out = append(out, id)
		}
	}
	return out, nil
}

const (
	learnFrom = 5   // documents that a subject learns from at least
	learnMost = 500 // and at most
)

// settle does what follows once every document is filed: subjects learn from their documents, changes are looked for
// and the graph is brought in line. It is true when the tree is another one now.
func (w *worker) settle(ctx context.Context) (bool, error) {
	if again, err := w.recount(ctx); err != nil || again {
		return again, err
	}
	learned, err := w.learn(ctx)
	if err != nil {
		return false, err
	}
	taught, err := w.teach(ctx)
	if err != nil {
		return false, err
	}
	learned = learned || taught
	grew, err := w.keep(ctx)
	if err != nil || learned || grew {
		return learned || grew, err
	}
	return false, w.show(ctx)
}

// recount counts anew which words are common once there are four times the documents they were counted in, because a
// few documents say little about that. The subjects learn again then, and every document is filed again.
func (w *worker) recount(ctx context.Context) (bool, error) {
	last := store.Int(w.p, "counted")
	if last >= sample/4 {
		return false, nil
	}
	n, err := w.s.Docs.Count(ctx, documents.Query{Current: true})
	if err != nil || n < fewest || int64(n) < 4*last {
		return false, err
	}
	ts, err := w.s.newest(ctx)
	if err != nil {
		return false, err
	}
	bs := make([]shape.Bag, len(ts))
	for i, t := range ts {
		bs[i] = shape.BagOf(t)
	}
	w.t.Common = shape.CommonOf(bs)
	docs, err := w.filed(ctx)
	if err != nil {
		return false, err
	}
	for _, x := range w.t.Subjects {
		if ids := under(w.t, docs, x.ID); len(ids) >= learnFrom {
			if err := w.s.learnOne(ctx, w.st, w.id, x.WordsID, ids, len(ids), w.t.Common); err != nil {
				return false, err
			}
		}
	}
	return true, note(ctx, w.st, w.id, store.Row{"common": store.Normalize(w.t.Common), "counted": len(ts), "feed": "",
		"version": ""})
}

// under are the documents of a subject and of those under it.
func under(t *shape.Tree, docs map[string][]string, id string) []string {
	var ids []string
	for _, x := range t.Below(id) {
		ids = append(ids, docs[x]...)
	}
	return ids
}

// learn has subjects learn the words of their documents: those that have learned nothing yet, and those that have twice
// the documents they learned from. It is true when a subject is found by other words now.
func (w *worker) learn(ctx context.Context) (bool, error) {
	if len(w.t.Common) == 0 {
		return false, nil
	}
	rows, err := w.st.Rows(ctx, profiles, store.Query{Where: of(w.id), Cols: []string{"id", "docs"}})
	if err != nil {
		return false, err
	}
	from := map[string]int64{}
	for _, r := range rows {
		from[store.Str(r, "id")] = store.Int(r, "docs")
	}
	docs, err := w.filed(ctx)
	if err != nil {
		return false, err
	}
	first := false
	for _, x := range w.t.Subjects {
		ids := under(w.t, docs, x.ID)
		if len(ids) < learnFrom || from[x.WordsID] > 0 && int64(len(ids)) < 2*from[x.WordsID] {
			continue
		}
		if err := w.s.learnOne(ctx, w.st, w.id, x.WordsID, ids, len(ids), w.t.Common); err != nil {
			return false, err
		}
		first = first || len(x.Words) == 0
		if err := w.goesOn(ctx); err != nil {
			return false, err
		}
	}
	return first, nil
}

// relearn has all subjects learn again from the documents they have now, after one they may have learned from was
// purged. Words of subjects that are gone go too. Every document is filed again after that.
func (w *worker) relearn(ctx context.Context) error {
	docs, err := w.filed(ctx)
	if err != nil {
		return err
	}
	for _, t := range []*store.Table{profiles, lessons} {
		if _, err := w.st.Delete(ctx, t, of(w.id)); err != nil {
			return err
		}
	}
	for _, x := range w.t.Subjects {
		if ids := under(w.t, docs, x.ID); len(ids) > 0 {
			if err := w.s.learnOne(ctx, w.st, w.id, x.WordsID, ids, len(ids), w.t.Common); err != nil {
				return err
			}
			if err := w.goesOn(ctx); err != nil {
				return err
			}
		}
	}
	return w.afresh(ctx, store.Row{"relearn": false})
}

// learnNew has new subjects learn from the documents they were made with.
func (s *Service) learnNew(ctx context.Context, st *store.Store, tax string, from map[string][]string) error {
	p, err := st.Get(ctx, progress, tax)
	if err != nil {
		return err
	}
	common := shape.Common{}
	for w := range store.Map(p, "common") {
		common[w] = store.Float(store.Map(p, "common"), w)
	}
	for id, docs := range from {
		if len(docs) == 0 {
			continue
		}
		if err := s.learnOne(ctx, st, tax, id, docs, len(docs), common); err != nil {
			return err
		}
	}
	return nil
}

// learnOne writes the words of a subject from its documents. n is how many it has.
func (s *Service) learnOne(ctx context.Context, st *store.Store, tax, id string, docs []string, n int,
	common shape.Common) error {
	if len(docs) > learnMost {
		docs = docs[len(docs)-learnMost:]
	}
	ts, err := s.texts(ctx, docs)
	if err != nil || len(ts) == 0 {
		return err
	}
	bs := make([]shape.Bag, len(ts))
	for i, t := range ts {
		bs[i] = shape.BagOf(t)
	}
	return keepWords(ctx, st, tax, id, shape.ProfileOf(bs, common), n)
}

// keepWords stores the words of a subject.
func keepWords(ctx context.Context, st *store.Store, tax, id string, p shape.Profile, docs int) error {
	return st.InTx(ctx, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, profiles, expr.Eq("id", id)); err != nil {
			return err
		}
		_, err := st.Insert(ctx, profiles, store.Row{"id": id, "taxonomy_id": tax, "words": store.Normalize(p),
			"docs": docs})
		return err
	})
}

// filed are the documents right under each subject, and under an empty id those that fit none.
func (w *worker) filed(ctx context.Context) (map[string][]string, error) {
	docs, _, err := w.filedOn(ctx)
	return docs, err
}

// filedOn are the same documents with the day that each is about.
func (w *worker) filedOn(ctx context.Context) (docs map[string][]string, days map[string]string, err error) {
	rows, err := w.st.Rows(ctx, filings, store.Query{Where: of(w.id), Cols: []string{"subject_id", "doc_id", "day"}})
	if err != nil {
		return nil, nil, err
	}
	docs, days = map[string][]string{}, map[string]string{}
	for _, r := range rows {
		id, doc := store.Str(r, "subject_id"), store.Str(r, "doc_id")
		docs[id] = append(docs[id], doc)
		days[doc] = store.Str(r, "day")
	}
	return docs, days, nil
}
