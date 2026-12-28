// Tests of what a slot holds: a replaced hand-picked term goes away, decisions made at once leave one accepted term, an
// export reads the ontology it is given, and the migration cleans up slots that were broken before.

package align

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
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
	d := &meeting{DB: dbtest.Schema(t, store.Migrations(), Migrations()), both: make(chan struct{})}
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

// before is the align migrations up to the one that makes the rows unique.
func before(t *testing.T) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	for _, n := range []string{"00100_align.sql", "00101_timestamps.sql"} {
		b, err := fs.ReadFile(Migrations(), n)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = &fstest.MapFile{Data: b}
	}
	return out
}

// unindexed is the table as it was before its rows were unique.
var unindexed = func() *store.Table {
	t := *alignments
	t.Unique = nil
	return &t
}()

// migrateBehindAReader applies all migrations while a reader holds the versions for a moment, and returns when it let
// go.
func migrateBehindAReader(ctx context.Context, t *testing.T, d db.DB) time.Time {
	t.Helper()
	var until time.Time
	done := make(chan error, 1)
	err := d.InTx(ctx, scope.Default, func(in context.Context, tx db.Tx) error {
		_, err := tx.Select(in, store.Versions.Spec(), db.Query{Limit: 1})
		go func() { done <- d.Migrate(ctx, store.Migrations(), Migrations()) }()
		time.Sleep(300 * time.Millisecond)
		until = time.Now()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return until
}

// TestMigrationCleansUpSlots applies the unique indexes to slots that hold too much.
func TestMigrationCleansUpSlots(t *testing.T) {
	d, ctx := dbtest.Postgres(t, store.Migrations(), before(t)), context.Background()
	st, err := store.Open(ctx, d, scope.Default, unindexed)
	if err != nil {
		t.Fatal(err)
	}
	row := func(id, element, term, status, origin, decided string) store.Row {
		r := store.Row{"id": id, "element_id": element, "vocab": "schema", "term": term, "status": status,
			"origin": origin, "decided_at": nil}
		if decided != "" {
			r["decided_at"] = "2026-01-0" + decided + "T00:00:00.000000+00:00"
		}
		return r
	}
	if err := st.InsertMany(ctx, unindexed, []store.Row{
		row("a1", "a", "schema:A", "accepted", "human", "1"), row("a2", "a", "schema:B", "accepted", "human", "2"),
		row("b1", "b", "schema:A", "accepted", "human", "1"), row("b2", "b", "schema:A", "accepted", "human", "2"),
		row("c1", "c", "schema:A", "rejected", "human", "1"), row("c2", "c", "schema:A", "suggested", "agent", ""),
		row("d1", "d", "schema:A", "suggested", "human", ""), row("d2", "d", "schema:B", "suggested", "agent", ""),
		row("e1", "e", "schema:A", "suggested", "human", "1"), row("e2", "e", "schema:A", "suggested", "agent", ""),
	}); err != nil {
		t.Fatal(err)
	}
	waited := migrateBehindAReader(ctx, t, d)
	want := []string{"a2", "b2", "c1", "d2", "e2"}
	rows, err := st.Rows(ctx, alignments, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		t.Fatal(err)
	}
	var live []string
	for _, r := range rows {
		live = append(live, store.Str(r, "id"))
	}
	if !slices.Equal(live, want) {
		t.Errorf("rows %v, want %v", live, want)
	}
	var open []string
	err = d.InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		vs, err := tx.Select(ctx, store.Versions.Spec(), db.Query{Order: []expr.Order{expr.Asc("id")},
			Where: expr.And(expr.Eq("kind", alignments.Name), expr.IsNull("tx_to"))})
		for _, v := range vs {
			open = append(open, store.Str(v, "id"))
		}
		if err != nil {
			return err
		}
		early, err := tx.Select(ctx, store.Versions.Spec(), db.Query{Where: expr.Lt("tx_to", waited)})
		if len(early) > 0 {
			t.Errorf("%d versions were closed before the migration had its locks", len(early))
		}
		return err
	})
	if err != nil || !slices.Equal(open, want) {
		t.Errorf("open versions %v %v, want %v", open, err, want)
	}
	if _, err := st.Insert(ctx, unindexed, row("a3", "a", "schema:C", "accepted", "human", "3")); err == nil {
		t.Error("a slot took a second accepted term")
	}
}
