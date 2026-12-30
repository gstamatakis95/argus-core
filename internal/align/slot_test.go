// Tests of what a slot holds: a replaced hand-picked term goes away, decisions made at once leave one accepted term, an
// export reads the ontology it is given.

package align

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestAReplacedHandPickIsNoSuggestion replaces a term picked by hand, by another or by no_match, and takes that back.
func TestAReplacedHandPickIsNoSuggestion(t *testing.T) {
	for _, second := range []*alignv1.DecideRequest{{Action: "accept", Term: "schema:Hospital"}, {Action: "no_match"}} {
		f := newFixture(t)
		f.refresh()
		id := f.element(f.view(nil), "class", "bug").GetId()
		for _, d := range []*alignv1.DecideRequest{{Action: "accept", Term: "schema:Patient"}, second,
			{Action: "reset"}} {
			d.Id, d.Vocab = id, "schema"
			if _, code := f.decide(d); code != 0 {
				t.Fatalf("%v: %v", d, code)
			}
		}
		if s := f.element(f.view(nil), "class", "bug").GetSlots()["schema"]; s.GetState() != "none" {
			t.Errorf("after %s and reset: %v", second.GetAction(), s)
		}
		b, err := f.svc.BulkAccept(f.ctx, connect.NewRequest(&alignv1.BulkAcceptRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.Msg.GetItems() {
			if it.GetTerm() == "schema:Patient" {
				t.Errorf("the bulk accept took the replaced term")
			}
		}
	}
}

// meeting is a database whose readers of alignments wait for each other for a moment, so that two changes that read
// before they lock both see the state before either.
type meeting struct {
	db.DB
	mu   sync.Mutex
	here int
	both chan struct{}
}

// meetingTx is a transaction of a meeting.
type meetingTx struct {
	db.Tx
	m *meeting
}

// InTx runs fn in a transaction whose reads meet.
func (m *meeting) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return m.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, meetingTx{tx, m}) })
}

// Select reads, then waits for the other reader or a moment.
func (x meetingTx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	rows, err := x.Tx.Select(ctx, t, q)
	if t.Name != alignments.Name {
		return rows, err
	}
	x.m.mu.Lock()
	x.m.here++
	if x.m.here == 2 {
		close(x.m.both)
	}
	x.m.mu.Unlock()
	select {
	case <-x.m.both:
	case <-time.After(150 * time.Millisecond):
	}
	return rows, err
}

// atOnce runs two changes of the bug class on a fresh domain so that they meet, and returns the rows of its schema.org
// slot and the errors.
func atOnce(t *testing.T, changes ...func(a *Aligner, id string) error) ([]store.Row, []error) {
	t.Helper()
	ctx := context.Background()
	d := &meeting{DB: dbtest.Schema(t, Migrations()...), both: make(chan struct{})}
	st, err := store.Open(ctx, d, scope.Default, Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	o := demo(t, "saas_support")
	a, id := &Aligner{St: st, Onto: staticOntology{O: o}}, ""
	for _, c := range o.ActiveClasses() {
		if c.Label == "person" {
			id = c.ID
		}
	}
	errs := make([]error, len(changes))
	var wg sync.WaitGroup
	for i, change := range changes {
		wg.Go(func() { errs[i] = change(a, id) })
	}
	wg.Wait()
	rows, err := st.Rows(ctx, alignments, store.Query{Where: expr.And(expr.Eq("element_id", id),
		expr.Eq("vocab", "schema"))})
	if err != nil {
		t.Fatal(err)
	}
	return rows, errs
}

// accept is a change that accepts a term.
func accept(term string) func(*Aligner, string) error {
	return func(a *Aligner, id string) error {
		_, err := a.Decide(context.Background(), Decision{ElementID: id, Vocab: "schema", Action: "accept", Term: term})
		return err
	}
}

// TestDecisionsAtOnce lets two people decide on one slot at the same moment, and a person during a refresh.
func TestDecisionsAtOnce(t *testing.T) {
	refresh := func(a *Aligner, _ string) error {
		_, err := a.Refresh(context.Background(), "agent")
		return err
	}
	for name, second := range map[string]func(*Aligner, string) error{"another term": accept("schema:Hospital"),
		"the same term": accept("schema:Person"), "a refresh": refresh} {
		rows, errs := atOnce(t, accept("schema:Person"), second)
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if n := len(withStatus(rows, "accepted")); n != 1 {
			t.Errorf("%s: %d accepted terms", name, n)
		}
		seen := map[string]bool{}
		for _, r := range rows {
			if term := store.Str(r, "term"); seen[term] {
				t.Errorf("%s: %s has two rows", name, term)
			} else {
				seen[term] = true
			}
		}
	}
}

// TestBulkAcceptKeepsADecisionMadeMeanwhile leaves a suggestion alone that a person rejected after it was listed.
func TestBulkAcceptKeepsADecisionMadeMeanwhile(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	p := f.element(f.view(nil), "class", "person")
	term := p.GetSlots()["schema"].GetSuggestion().GetTerm()
	f.decide(&alignv1.DecideRequest{Id: p.GetId(), Vocab: "schema", Action: "reject", Term: term})
	got, err := f.al.decideWhen(f.ctx, Decision{ElementID: p.GetId(), Vocab: "schema", Action: "accept", Term: term},
		stillSuggested)
	if got != nil || err != nil {
		t.Fatalf("the rejection was overruled: %v %v", got, err)
	}
}

// TestExportOfAnOlderVersion exports the mappings of the ontology it is given, not of the one the aligner reads.
func TestExportOfAnOlderVersion(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	p := f.element(f.view(nil), "class", "person")
	accept := &alignv1.DecideRequest{Id: p.GetId(), Vocab: "schema", Action: "accept", Term: "schema:Person"}
	if _, code := f.decide(accept); code != 0 {
		t.Fatal(code)
	}
	latest := demo(t, "saas_support")
	latest.Classes[p.GetId()].Status = "rejected"
	f.al.Onto = staticOntology{O: latest}
	if s := f.export("sssom", "accepted"); !strings.Contains(s, "schema:Person\t") {
		t.Errorf("the older version lost its mapping:\n%s", s)
	}
	f.al.Onto, f.o = staticOntology{O: f.o}, latest
	if s := f.export("sssom", "accepted"); strings.Contains(s, "schema:Person\t") {
		t.Errorf("a mapping of an element that this version lacks:\n%s", s)
	}
}
