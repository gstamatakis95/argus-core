// Keeping documents current. A write to the graph files one check per scope and window, however many writes there are.
// The check compares the sources of every section with those it was written from, marks the document, and files the
// writing when the document wants that. A document is written by one job at a time, the one that holds its turn.

package livedocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	// CheckKind is the kind of the jobs that look for what changed.
	CheckKind = "livedocs.check"
	// WriteKind is the kind of the jobs that write one document.
	WriteKind = "livedocs.write"

	// window is how long changes are collected before a check looks at them together.
	window = 30 * time.Second
	// lost is how long a document may be in the works before its job counts as lost.
	lost = time.Hour

	ready   = "ready"
	waiting = "waiting"
	writing = "writing"
	failed  = "failed"

	maxReasons = 20 // of one section
)

// The ways a source can differ from what was read.
const (
	isNew     = "new"
	isChanged = "changed"
	isGone    = "gone"
)

// order is what a writing job is asked for. Turn is the job's right to write.
type order struct {
	Doc     string `json:"doc"`
	Turn    string `json:"turn"`
	Force   bool   `json:"force,omitempty"`   // also what did not change
	Section string `json:"section,omitempty"` // only this one
}

// Changed files a check of a scope after something in it changed. It costs next to nothing when it is called again in
// the same window, and one small read when the scope has no documents.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	return s.fileCheck(ctx, sc, time.Now().UnixNano()/int64(window)+1, false)
}

// fileCheck files a check at the end of a window, once per window.
func (s *Service) fileCheck(ctx context.Context, sc scope.Scope, end int64, known bool) error {
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	if !known {
		c, st, err := s.Home.In(ctx, sc)
		if err != nil {
			return err
		}
		n, err := st.Count(c, documents, nil)
		if err != nil {
			return err
		}
		known = n > 0
	}
	if known {
		if err := jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: CheckKind, DedupeKey: strconv.FormatInt(end, 10),
			RunAfter: time.Unix(0, end*int64(window))}); err != nil {
			return err
		}
		s.mu.Lock()
		if s.filed == nil {
			s.filed = map[scope.Scope]int64{}
		}
		s.filed[sc] = max(s.filed[sc], end)
		s.mu.Unlock()
	}
	return nil
}

// newDay files a check when a document that somebody reads was last checked before today. Facts end and begin by
// themselves as days pass, and no write tells of it.
func (s *Service) newDay(ctx context.Context, rows []store.Row) error {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for _, r := range rows {
		last := bitemporal.Moment(r["checked_at"])
		if t := bitemporal.Moment(r["written_at"]); t.After(last) {
			last = t
		}
		if !last.IsZero() && last.Before(today) {
			return s.fileCheck(ctx, scope.Of(ctx), time.Now().UnixNano()/int64(window)+1, true)
		}
	}
	return nil
}

// Check is the handler of livedocs.check jobs. A document that is being written is looked at again later.
func (s *Service) Check(ctx context.Context, j jobs.Job) (_ json.RawMessage, err error) {
	ctx, done := telemetry.Work(ctx, "livedocs", "check")
	defer func() { done(err) }()
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, documents, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	busy := false
	var failures []error
	for _, r := range rows {
		b, err := s.checkOne(ctx, st, r)
		busy = busy || b
		if err != nil {
			failures = append(failures, fmt.Errorf("live document %s: %w", store.Str(r, "id"), err))
		}
	}
	if busy {
		failures = append(failures, s.fileCheck(ctx, j.Scope, time.Now().UnixNano()/int64(window)+2, true))
	}
	return nil, errors.Join(failures...)
}

// kept is what is stored about the text of one document.
type kept struct {
	state store.Row // nil for a document that is gone
	text  *pb.Text
	bases map[string]basis
}

// keptOf reads the state, the text and what each section rests on.
func keptOf(ctx context.Context, st *store.Store, id string) (*kept, error) {
	state, err := st.Get(ctx, states, id)
	if err != nil {
		return nil, err
	}
	bases, err := basesOf(state)
	if err != nil {
		return nil, err
	}
	row, err := st.Get(ctx, texts, id)
	if err != nil {
		return nil, err
	}
	text, err := textOf(row)
	return &kept{state: state, text: text, bases: bases}, err
}

// recently tells whether the document got a status a short while ago, so that somebody still works on it.
func (k *kept) recently(status string) bool {
	return store.Str(k.state, "status") == status && time.Since(bitemporal.Moment(k.state["since"])) < lost
}

// checkOne looks for what changed for one document, keeps it, and files the writing. It tells whether the document is
// in the works.
func (s *Service) checkOne(ctx context.Context, st *store.Store, r store.Row) (bool, error) {
	id := store.Str(r, "id")
	k, err := keptOf(ctx, st, id)
	if err != nil || k.state == nil {
		return false, err
	}
	if k.recently(writing) {
		return true, nil
	}
	d, err := definitionOf(r)
	if err != nil {
		return false, err
	}
	reasons, write, err := s.reasons(ctx, d, k)
	if err != nil {
		return false, err
	}
	n, err := st.Update(ctx, states, expr.And(expr.Eq("id", id), expr.Ne("status", writing)), "", store.Row{
		"checked_at": store.Now(), "stale": len(reasons) > 0, "reasons": reasons})
	if err != nil || n == 0 {
		return err == nil, err
	}
	if !write || d.Refresh == pb.RefreshMode_REFRESH_MODE_MANUAL || k.recently(waiting) {
		return false, nil
	}
	return false, s.file(ctx, st, order{Doc: id}, notBefore(d, k.text, bitemporal.Moment(k.state["since"])))
}

// reasons are what changed for each section, as it is stored, and whether argus has a section to write again.
func (s *Service) reasons(ctx context.Context, d *pb.Definition, k *kept) (all []any, write bool, err error) {
	all = []any{}
	for _, p := range partsOf(d) {
		x := section(k.text, p.Id)
		if x == nil {
			continue
		}
		found, err := s.differences(ctx, taskOf(d, p), k.bases[p.Id])
		if err != nil {
			return nil, false, err
		}
		write = write || len(found) > 0 && x.OwnWords == ""
		for _, f := range found[:min(len(found), maxReasons)] {
			all = append(all, store.Normalize(map[string]any{"sectionId": p.Id, "change": f.change, "kind": f.Kind,
				"id": f.ID, "text": f.Text, "docs": f.Docs}))
		}
	}
	return all, write, nil
}

// notBefore is when a refresh that a change starts may run. Only a model costs something, so only a text by a model
// waits.
func notBefore(d *pb.Definition, t *pb.Text, last time.Time) time.Time {
	wait := time.Duration(d.MinMinutes) * time.Minute
	if wait == 0 {
		for _, x := range t.Sections {
			if x.Writer == byModel {
				wait = standardWait * time.Minute
			}
		}
	}
	return last.Add(wait)
}

// difference is a source that is not as it was read, and how it differs.
type difference struct {
	change string
	Mark
}

// comparison sets the sources of a section now against those it was written from.
type comparison struct {
	b     basis
	cited map[string]bool
	seen  map[string]bool
	out   []difference
}

// see compares one source. A summary or an inference counts only when the section cites it: it is made of facts, and
// those are compared themselves.
func (c *comparison) see(m Mark) {
	if c.seen[m.key()] {
		return
	}
	c.seen[m.key()] = true
	was, had := c.b.Read[m.key()]
	switch {
	case had && was == m.Sum, m.made() && !c.cited[m.key()]:
	case had:
		c.add(isChanged, m)
	default:
		c.add(isNew, m)
	}
}

// add notes a difference.
func (c *comparison) add(change string, m Mark) {
	c.out = append(c.out, difference{change, m})
}

// differences are the sources of a section that are new, changed or gone since it was written. Cited sources that the
// look did not find again are asked for by their id.
func (s *Service) differences(ctx context.Context, t Task, b basis) ([]difference, error) {
	now, err := s.Writer.Look(ctx, t)
	if err != nil {
		return nil, err
	}
	c := &comparison{b: b, cited: map[string]bool{}, seen: map[string]bool{}}
	for _, m := range b.Cited {
		c.cited[m.key()] = true
	}
	for _, m := range now {
		c.see(m)
	}
	var rest []Mark
	for _, m := range b.Cited {
		if !c.seen[m.key()] && !m.made() {
			rest = append(rest, m)
		}
	}
	if len(rest) == 0 {
		return c.out, nil
	}
	stand, err := s.Writer.Standing(ctx, t, rest)
	if err != nil {
		return nil, err
	}
	for _, m := range stand {
		c.see(m)
	}
	for _, m := range rest {
		if !c.seen[m.key()] {
			c.add(isGone, m)
		}
	}
	return c.out, nil
}

// file queues the writing of a document, not before a time. An order that waits already is replaced. One that is being
// carried out is told that it has to look again.
func (s *Service) file(ctx context.Context, st *store.Store, o order, after time.Time) error {
	o.Turn = textutil.NewID("turn")
	free := expr.Or(expr.Ne("status", writing), expr.Lt("since", time.Now().Add(-lost).UTC().Format(time.RFC3339Nano)))
	n, err := st.Update(ctx, states, expr.And(expr.Eq("id", o.Doc), free), "", store.Row{"status": waiting,
		"since": store.Now(), "turn": o.Turn, "again": false})
	if err != nil {
		return err
	}
	if n == 0 {
		_, err := st.Update(ctx, states, expr.Eq("id", o.Doc), "", store.Row{"again": true})
		return err
	}
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	j := jobs.Job{Kind: WriteKind, Payload: b, DedupeKey: o.Turn}
	if after.After(time.Now()) {
		j.RunAfter = after
	}
	if _, err = s.Jobs.Enqueue(ctx, st.Scope(), j); err != nil {
		_, undone := st.Update(context.WithoutCancel(ctx), states, expr.And(expr.Eq("id", o.Doc),
			expr.Eq("turn", o.Turn)), "", store.Row{"status": failed, "note": "the document could not be queued"})
		return errors.Join(err, undone)
	}
	return nil
}

// Handle is the handler of livedocs.write jobs. A job whose turn has passed does nothing.
func (s *Service) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var o order
	if err := json.Unmarshal(j.Payload, &o); err != nil {
		return nil, jobs.Fatal(err)
	}
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	mine := expr.And(expr.Eq("id", o.Doc), expr.Eq("turn", o.Turn))
	begun := store.Row{"status": writing, "since": store.Now()}
	if j.Attempts <= 1 {
		begun["spend_usd"] = 0.0
	}
	n, err := st.Update(ctx, states, mine, "", begun)
	if err != nil || n == 0 {
		return nil, err
	}
	w := &work{s: s, st: st, order: o, last: j.Attempts >= j.MaxAttempts, mine: mine}
	if w.err = kset.Known(ctx); w.err == nil {
		w.err = w.all(ctx)
	}
	return nil, w.end(ctx)
}

// work is the writing of one document.
type work struct {
	s     *Service
	st    *store.Store
	order order
	style string // the mark of what people say about how documents read
	last  bool   // no further try follows
	mine  expr.Expr
	spent float64 // what this refresh has cost, the tries before this one included
	wrote int
	notes []string // why sections keep their old text
	err   error
}

// all writes the sections that need it.
func (w *work) all(ctx context.Context) error {
	r, err := w.st.Get(ctx, documents, w.order.Doc)
	if err != nil || r == nil {
		return err
	}
	d, err := definitionOf(r)
	if err != nil {
		return err
	}
	state, err := w.st.Get(ctx, states, w.order.Doc)
	if err != nil {
		return err
	}
	w.spent = store.Float(state, "spend_usd")
	w.style = styleOf(ctx, d)
	for _, p := range partsOf(d) {
		if w.order.Section != "" && w.order.Section != p.Id {
			continue
		}
		if err := w.one(ctx, d, p); err != nil {
			return err
		}
	}
	return nil
}

// one writes a section when it was never written, asks for something else now, or rests on something that changed.
func (w *work) one(ctx context.Context, d *pb.Definition, p *pb.SectionDefinition) (err error) {
	ctx, done := telemetry.Work(ctx, "livedocs", "section")
	defer func() { done(err) }()
	k, err := keptOf(ctx, w.st, w.order.Doc)
	if err != nil {
		return err
	}
	was, b := section(k.text, p.Id), k.bases[p.Id]
	if was.GetOwnWords() != "" {
		return nil
	}
	want, err := asked(d, p)
	if err != nil {
		return err
	}
	t := taskOf(d, p)
	why, err := w.why(ctx, t, was, b, want)
	if err != nil {
		return err
	}
	if why == "" {
		return w.st.Exclusive(ctx, lock, func(ctx context.Context) error {
			return settle(ctx, w.st, w.order.Doc, p.Id, b)
		})
	}
	if b.Style == w.style {
		t.Before = wordsOf(was)
	}
	return w.write(ctx, t, p, want, why, was.GetWriter() == byModel && b.Asked == want)
}

// write has a section written and saves it. When the model fails or the budget is used up, the old text stands if it
// still fits what is asked. A failure that passes is tried again as long as there is budget for it.
func (w *work) write(ctx context.Context, t Task, p *pb.SectionDefinition, want, why string, stands bool) error {
	t.Budget -= w.spent
	if stands && t.UseModel && t.Budget <= 0 {
		w.keep("the budget of this refresh is used up")
		return nil
	}
	t.UseModel = t.UseModel && t.Budget > 0
	got, err := w.s.Writer.Write(ctx, t)
	if err != nil {
		return err
	}
	w.spent += got.SpendUSD
	if got.Failed != "" && got.Passing && !w.last && got.SpendUSD < t.Budget {
		return errors.New(got.Failed)
	}
	if got.Failed != "" && stands {
		w.keep(got.Failed)
		return nil
	}
	return w.save(ctx, p, got, want, why)
}

// keep leaves a section as it is, and notes why.
func (w *work) keep(why string) {
	telemetry.Count("argus.livedocs.sections", 1, map[string]string{"writer": byModel, "outcome": "kept"})
	w.notes = append(w.notes, why)
}

// why says why a section is to be written, and is empty when it is not. One that an earlier try of this refresh wrote
// is not written again only because it was asked for.
func (w *work) why(ctx context.Context, t Task, was *pb.Section, b basis, want string) (string, error) {
	switch {
	case was == nil || b.Asked == "":
		return "first written", nil
	case b.Asked != want:
		return "described differently", nil
	case was.Writer == byModel && b.Style != w.style:
		return "the guidance changed", nil
	case w.order.Force && b.Turn != w.order.Turn:
		return "refreshed by hand", nil
	}
	found, err := w.s.differences(ctx, t, b)
	if err != nil || len(found) == 0 {
		return "", err
	}
	return becauseOf(found), nil
}

// becauseOf words what started a refresh.
func becauseOf(ds []difference) string {
	n := map[string]int{}
	for _, d := range ds {
		n[d.change]++
	}
	var out []string
	for _, k := range []string{isNew, isChanged, isGone} {
		if n[k] > 0 {
			out = append(out, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	return "its sources changed: " + strings.Join(out, ", ")
}

// wordsOf is a section as plain text, for the model that writes it again.
func wordsOf(x *pb.Section) string {
	var out []string
	for _, s := range x.GetStatements() {
		out = append(out, s.Text)
	}
	return strings.Join(out, "\n")
}

// save keeps a written section, unless a person changed the section or its description meanwhile, and then the
// document is looked at again.
func (w *work) save(ctx context.Context, p *pb.SectionDefinition, got *Draft, want, why string) error {
	x := finished(got, p)
	b := basis{Asked: want, Style: w.style, Read: map[string]string{}, Cited: citedIn(x, got.Read),
		Turn: w.order.Turn}
	for _, m := range got.Read {
		b.Read[m.key()] = m.Sum
	}
	saved := false
	err := w.st.Exclusive(acting(ctx, w.st, argus, why), lock, func(ctx context.Context) error {
		state, err := w.st.Rows(ctx, states, store.Query{Where: w.mine})
		if err != nil || len(state) == 0 {
			return err
		}
		if stale, err := w.passed(ctx, p.Id, want); err != nil || stale {
			return err
		}
		gone, err := w.st.Rows(ctx, removed, store.Query{Where: expr.In("id", docsOf(x)...)})
		if err != nil {
			return err
		}
		if len(gone) > 0 {
			ids := map[string]bool{}
			for _, g := range gone {
				ids[store.Str(g, "id")] = true
			}
			strip(x, ids)
			for i := range b.Cited {
				b.Cited[i].forget(ids)
			}
		}
		saved = true
		if _, err := w.st.Update(ctx, states, w.mine, "", store.Row{"spend_usd": w.spent}); err != nil {
			return err
		}
		return replace(ctx, w.st, w.order.Doc, x, b, spent{w.order.Turn, w.spent})
	})
	if err != nil {
		return err
	}
	if saved {
		w.wrote++
		telemetry.Count("argus.livedocs.sections", 1, map[string]string{"writer": x.Writer, "outcome": "written"})
	}
	return nil
}

// passed tells whether a section is a person's by now, or asks for something else than what was written.
func (w *work) passed(ctx context.Context, id, want string) (bool, error) {
	r, err := w.st.Get(ctx, documents, w.order.Doc)
	if err != nil || r == nil {
		return true, err
	}
	d, err := definitionOf(r)
	if err != nil {
		return true, err
	}
	p := part(d, id)
	if p == nil {
		return true, nil
	}
	now, err := asked(d, p)
	if err != nil || now != want {
		return true, err
	}
	row, err := w.st.Get(ctx, texts, w.order.Doc)
	if err != nil {
		return true, err
	}
	t, err := textOf(row)
	return section(t, id).GetOwnWords() != "", err
}

// citedIn are the marks of the sources a section cites.
func citedIn(x *pb.Section, read []Mark) []Mark {
	cited := map[string]bool{}
	for _, s := range x.Sources {
		cited[s.Kind+":"+s.Id] = true
	}
	var out []Mark
	for _, m := range read {
		if cited[m.key()] {
			out = append(out, m)
			delete(cited, m.key())
		}
	}
	return out
}

// end gives the turn back and says how it went. A document that changed meanwhile is filed again. A try that failed
// before it knew what the ones before it had spent leaves that as it is.
func (w *work) end(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	to := store.Row{"status": ready, "note": nil, "since": store.Now()}
	if w.spent > 0 {
		to["spend_usd"] = w.spent
	}
	if w.wrote > 0 {
		to["written_at"] = store.Now()
	}
	switch {
	case w.err != nil && !w.last:
		to["status"], to["note"] = waiting, "The last try did not work and is repeated soon."
	case w.err != nil:
		slog.ErrorContext(ctx, "a live document could not be written", "document", w.order.Doc, "error", w.err)
		to["status"], to["note"] = failed, "The document could not be written, because something failed on our side."
	case len(w.notes) > 0:
		to["status"], to["note"] = failed, "The old text stands, because the model gave no new one: "+w.notes[0]
	}
	state, err := w.st.Get(ctx, states, w.order.Doc)
	if err != nil {
		return errors.Join(w.err, err)
	}
	if _, err := w.st.Update(ctx, states, w.mine, "", to); err != nil {
		return errors.Join(w.err, err)
	}
	if store.Bool(state, "again") && store.Str(state, "turn") == w.order.Turn && (w.err == nil || w.last) {
		return w.s.file(ctx, w.st, order{Doc: w.order.Doc}, time.Time{})
	}
	if w.last {
		return nil
	}
	return w.err
}
