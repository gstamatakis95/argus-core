// Tests of the seam between the layers: the knowledge layer follows a document store it knows only by its interface.
// Every test runs on a store that can do everything and on one that keeps no feed, revisions or offsets.

package extraction

import (
	"context"
	"slices"
	"strings"
	"testing"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// layers is the knowledge layer above a document store in memory.
type layers struct {
	t   *testing.T
	ctx context.Context
	fx  *fixture
	mem *documents.Memory
	s   *Service
	ids map[string]string // the fixture's document ids to the store's
}

// onStores runs a test over both kinds of store.
func onStores(t *testing.T, fn func(*layers)) {
	for name, mem := range map[string]*documents.Memory{"full": documents.NewMemory(),
		"least": documents.NewMemoryWith(documents.Capabilities{})} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, fx := openService(t)
			s.Docs, s.Read = nil, docs.Reader{Store: mem}
			fn(&layers{t: t, ctx: scope.With(context.Background(), scope.Default), fx: fx, mem: mem, s: s,
				ids: map[string]string{}})
		})
	}
}

// input is a fixture document as a dropped file.
func (l *layers) input(id string) documents.Input {
	for _, d := range l.fx.Docs {
		if d.ID != id {
			continue
		}
		date, _ := d.Meta["date"].(string)
		in := documents.Input{SourceRef: d.SourceRef, SourceType: d.SourceType, Title: d.Title, Date: date,
			Body: d.Body, Meta: map[string]any{"date": date, "upload": map[string]any{"name": d.Title}}}
		for _, c := range d.Chunks {
			for _, s := range c.Segments {
				in.Segments = append(in.Segments, documents.Segment{Start: c.Start + s.Start, End: c.Start + s.End,
					Kind: s.Kind, Speaker: deref(s.Speaker), Role: deref(s.Role), Heading: deref(s.Heading)})
			}
		}
		return in
	}
	l.t.Fatalf("no document %s", id)
	return documents.Input{}
}

// put stores fixture documents.
func (l *layers) put(ids ...string) {
	for _, id := range ids {
		l.ids[id] = l.mem.Put(scope.Default, l.input(id))
	}
}

// follow follows the store and returns what waits.
func (l *layers) follow() []string {
	l.t.Helper()
	waiting, err := l.s.Follow(l.ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	return waiting
}

// learn learns from a stored document and returns how it went.
func (l *layers) learn(id string) Progress {
	l.t.Helper()
	if err := l.s.Learn(l.ctx, id); err != nil {
		l.t.Fatal(err)
	}
	return l.progress(id)
}

// progress is how far the reading of a stored document got.
func (l *layers) progress(id string) Progress {
	l.t.Helper()
	ps, err := l.s.Progress(l.ctx, []string{id})
	if err != nil {
		l.t.Fatal(err)
	}
	return ps[id]
}

// seed gives the namespace an ontology, by discovery over the training documents.
func (l *layers) seed() {
	l.t.Helper()
	l.put(l.fx.Train...)
	r, err := l.s.Run(l.ctx, nil, "discovery", l.stored(l.fx.Train), &RunParams{})
	if err != nil || store.Str(r, "status") != "done" {
		l.t.Fatalf("discovery %v %v", r, err)
	}
}

// stored are the store's ids of fixture documents.
func (l *layers) stored(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = l.ids[id]
	}
	return out
}

// evidence lists what rests on a stored document.
func (l *layers) evidence(id string) []store.Row {
	l.t.Helper()
	rows, err := l.s.K.Store().Rows(l.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// checkQuotes fails unless a document has evidence and every quote stands where the evidence says.
func (l *layers) checkQuotes(id string) {
	l.t.Helper()
	d, err := l.s.Read.Get(l.ctx, id)
	if err != nil {
		l.t.Fatal(err)
	}
	evs := l.evidence(id)
	if len(evs) == 0 {
		l.t.Fatalf("nothing was read from %s", id)
	}
	for _, ev := range evs {
		got := documents.Quote(d.Body, int(store.Int(ev, "start")), int(store.Int(ev, "end")))
		if got != store.Str(ev, "quote") {
			l.t.Fatalf("the evidence points at %q and quotes %q", got, store.Str(ev, "quote"))
		}
	}
}

// TestADroppedDocumentIsFollowedAndLearnedFromOnce follows one new document, reads it and finds nothing to do twice.
func TestADroppedDocumentIsFollowedAndLearnedFromOnce(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		if n := len(l.follow()); n != len(l.fx.Train) {
			t.Fatalf("%d documents wait, want %d", n, len(l.fx.Train))
		}
		id := l.ids[l.fx.Train[0]]
		if p := l.progress(id); !p.Waiting() {
			t.Fatalf("before %+v", p)
		}
		p := l.learn(id)
		if p.State != "done" || p.Facts == 0 || p.Entities == 0 || p.Unread() {
			t.Fatalf("after %+v", p)
		}
		l.checkQuotes(id)
		other := l.progress(l.ids[l.fx.Train[1]])
		if other.State != "done" || other.Facts == 0 {
			t.Fatalf("a run reads everything that waits: %+v", other)
		}
		runs := l.runs()
		l.put(l.fx.Train[0])
		if waiting := l.follow(); len(waiting) != 0 {
			t.Fatalf("the same text waits again: %v", waiting)
		}
		if l.learn(id); l.runs() != runs {
			t.Fatal("the same text was read twice")
		}
	})
}

// runs counts the runs so far.
func (l *layers) runs() int {
	l.t.Helper()
	n, err := l.s.St.Count(l.ctx, Runs, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return n
}

// TestWithNoOntologyADocumentIsHeldUntilThereIsEnough holds the first file, then reads it with the rest.
func TestWithNoOntologyADocumentIsHeldUntilThereIsEnough(t *testing.T) {
	onStores(t, func(l *layers) {
		l.put(l.fx.Train[0])
		first := l.follow()[0]
		p := l.learn(first)
		if p.State != "held" || !strings.Contains(p.Note, "no ontology") || !p.Unread() || p.Waiting() {
			t.Fatalf("held %+v", p)
		}
		l.put(l.fx.Train[1:]...)
		waiting := l.follow()
		if p = l.learn(waiting[0]); p.State != "done" {
			t.Fatalf("the next one %+v", p)
		}
		if p = l.progress(first); p.State != "done" || p.Note != "" || p.Facts == 0 {
			t.Fatalf("read since %+v", p)
		}
	})
}

// TestADocumentThatWasReadBeforeIsNotReadAgain forgets what is known of a document whose facts are there.
func TestADocumentThatWasReadBeforeIsNotReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		had := l.learn(id)
		if _, err := l.s.St.Delete(l.ctx, docReads, expr.Eq("id", id)); err != nil {
			t.Fatal(err)
		}
		if err := l.s.St.KVSet(l.ctx, cursorKey+l.mem.Name(), nil); err != nil {
			t.Fatal(err)
		}
		if waiting := l.follow(); len(waiting) != 0 {
			t.Fatalf("waiting %v", waiting)
		}
		if p := l.progress(id); p.State != "done" || p.Facts != had.Facts || p.Entities != had.Entities {
			t.Fatalf("%+v, was %+v", p, had)
		}
	})
}

// TestOthersHearOfDeletedAndReturnedDocuments covers who keeps the words of documents elsewhere.
func TestOthersHearOfDeletedAndReturnedDocuments(t *testing.T) {
	onStores(t, func(l *layers) {
		var heard []string
		hear := func(what string) func(context.Context, []string) error {
			return func(_ context.Context, ids []string) error {
				heard = append(heard, what+" "+strings.Join(ids, ","))
				return nil
			}
		}
		l.s.Returned = hear("returned")
		l.s.Gone = func(ctx context.Context, ids []string, purged bool) error {
			if purged {
				t.Error("nothing was purged")
			}
			return hear("gone")(ctx, ids)
		}
		first := l.fx.Train[0]
		l.put(first)
		l.follow()
		id := l.ids[first]
		d, err := l.s.Read.Get(l.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.mem.Delete(scope.Default, id, false); err != nil {
			t.Fatal(err)
		}
		l.follow()
		l.mem.Load(scope.Default, []documents.Document{*d}, nil)
		l.follow()
		l.follow()
		if want := []string{"gone " + id, "returned " + id}; !slices.Equal(heard, want) {
			t.Fatalf("heard %v, want %v", heard, want)
		}
	})
}

// TestAFailedRunLeavesItsReason fails population for want of an ontology that discovery is not allowed to make.
func TestAFailedRunLeavesItsReason(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		marks := marks{st: l.s.St}
		if err := marks.put(l.ctx, id, store.Row{"state": stateFailed, "error": "backend unavailable"}); err != nil {
			t.Fatal(err)
		}
		if p := l.progress(id); p.Error != "backend unavailable" || !p.Unread() || p.Waiting() {
			t.Fatalf("failed %+v", p)
		}
		if p := l.learn(id); p.State != "done" || p.Error != "" {
			t.Fatalf("tried again %+v", p)
		}
	})
}

// TestARevisionMovesTheQuotes stores a longer text for a source that was read.
func TestARevisionMovesTheQuotes(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		before := len(l.evidence(id))
		in := l.input(l.fx.Train[0])
		lead := "Archived copy.\n\n"
		in.Body = lead + in.Body
		for i := range in.Segments {
			in.Segments[i].Start += len(lead)
			in.Segments[i].End += len(lead)
		}
		next := l.mem.Put(scope.Default, in)
		if waiting := l.follow(); len(waiting) != 1 || waiting[0] != next {
			t.Fatalf("waiting %v, want %s", waiting, next)
		}
		if got := len(l.evidence(next)); got != before {
			t.Fatalf("%d of %d quotes moved", got, before)
		}
		l.checkQuotes(next)
	})
}

// TestADeletedDocumentTakesItsFactsWithIt deletes one source of many, and purges another.
func TestADeletedDocumentTakesItsFactsWithIt(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		had := len(l.evidence(id))
		if err := l.mem.Delete(scope.Default, id, true); err != nil {
			t.Fatal(err)
		}
		if waiting := l.follow(); len(waiting) != 0 || len(l.evidence(id)) != 0 {
			t.Fatalf("waiting %v, %d quotes left", waiting, len(l.evidence(id)))
		}
		got, err := l.s.Settled(l.ctx, id)
		if err != nil || got.Evidence != had || got.FactsRetracted+got.FactsKept == 0 {
			t.Fatalf("settled %+v %v, had %d", got, err, had)
		}
		if l.mem.Capabilities().Feed != (got.PurgedVersions > 0) {
			t.Fatalf("a feed says that the words must go: %+v", got)
		}
		l.follow()
		if again, _ := l.s.Settled(l.ctx, id); again != got {
			t.Fatalf("settled twice: %+v", again)
		}
	})
}

// TestWhatCouldNotBeMappedGoesWithItsDocument deletes a document of which a quote was kept.
func TestWhatCouldNotBeMappedGoesWithItsDocument(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		if _, err := l.s.St.Insert(l.ctx, Unmapped, store.Row{"doc_id": id, "kind": "property", "label": "owes",
			"context": "Acme owes us"}); err != nil {
			t.Fatal(err)
		}
		if err := l.mem.Delete(scope.Default, id, true); err != nil {
			t.Fatal(err)
		}
		l.follow()
		if rows, err := l.s.St.Rows(l.ctx, Unmapped, store.Query{Where: expr.Eq("doc_id", id)}); err != nil ||
			len(rows) > 0 {
			t.Fatalf("still there: %v %v", rows, err)
		}
	})
}

// TestADocumentThatIsNotOpenToEveryoneIsNotRead closes a document that was read, and never reads one that is closed.
func TestADocumentThatIsNotOpenToEveryoneIsNotRead(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		in := l.input(l.fx.Test[0])
		in.Readers = []string{"team:legal"}
		closed := l.mem.Put(scope.Default, in)
		if waiting := l.follow(); len(waiting) != 0 || l.learn(closed).Facts != 0 {
			t.Fatalf("a closed document was read: %v", waiting)
		}
	})
}

// TestReadNewDecidesWhatIsReadUnasked follows a plain document under each value of the setting.
func TestReadNewDecidesWhatIsReadUnasked(t *testing.T) {
	onStores(t, func(l *layers) {
		for i, c := range []struct {
			mode   string
			upload bool
			want   int
		}{{"uploads", false, 0}, {"uploads", true, 1}, {"all", false, 1}, {"none", true, 0}} {
			in := l.input(l.fx.Train[i])
			if !c.upload {
				delete(in.Meta, "upload")
			}
			id := l.mem.Put(scope.Default, in)
			l.ctx = kset.WithOverrides(l.ctx, &settingsv1.Settings{
				Extraction: &settingsv1.Extraction{ReadNew: new(c.mode)}})
			if got := slices.Contains(l.follow(), id); got != (c.want == 1) {
				t.Errorf("%s, upload %v: waits %v", c.mode, c.upload, got)
			}
			if c.want == 0 && l.progress(id).State != "done" {
				t.Errorf("%s: a document nobody asked for shows as %+v", c.mode, l.progress(id))
			}
		}
	})
}
