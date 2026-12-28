// Tests of reads of the past that were kept in memory: they answer with what the log holds when asked. And of diffs and
// single things with several valid-time slices.

package store_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// counted is how many rows of a table a context sees.
func counted(ctx context.Context, t *testing.T, s *store.Store, table *store.Table) int {
	t.Helper()
	rows, err := s.Rows(ctx, table, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// views are the points whose answer moves with every write.
func views(ctx context.Context) map[string]context.Context {
	return map[string]context.Context{
		"a future belief": store.WithView(ctx, bitemporal.Point{TxAt: "2099-01-01"}),
		"a valid day":     store.WithView(ctx, bitemporal.Point{ValidAt: "2024-01-01"}),
	}
}

// TestViewsFollowWrites reads each view before and after a write.
func TestViewsFollowWrites(t *testing.T) {
	s, ctx := open(t)
	for want := 1; want <= 3; want++ {
		must(s.Insert(ctx, things, store.Row{"name": "a", "valid_from": "2020-01-01"}))
		for name, view := range views(ctx) {
			if n := counted(view, t, s, things); n != want {
				t.Errorf("%s sees %d things, want %d", name, n, want)
			}
		}
	}
	must(s.Delete(ctx, things, nil))
	for name, view := range views(ctx) {
		if n := counted(view, t, s, things); n != 0 {
			t.Errorf("%s sees %d things after they were deleted", name, n)
		}
	}
}

// TestViewsDuringAnAtomicAction reads each view inside a transaction between its writes, changes a row of that same
// moment, and checks the views afterwards, once for an action that is kept and once for one that fails.
func TestViewsDuringAnAtomicAction(t *testing.T) {
	s, ctx := open(t)
	stop := errors.New("stop")
	for _, end := range []error{stop, nil} {
		err := s.InTx(s.Acting(ctx, "human", "ana", "", true), func(ctx context.Context) error {
			for i, name := range []string{"first", "second"} {
				if _, err := s.Insert(ctx, things, store.Row{"id": name, "valid_from": "2020-01-01"}); err != nil {
					return err
				}
				for view, vctx := range views(ctx) {
					if n := counted(vctx, t, s, things); n != i+1 {
						t.Errorf("inside, %s sees %d things, want %d", view, n, i+1)
					}
				}
			}
			_, err := s.Update(ctx, things, expr.Eq("id", "first"), "", store.Row{"name": "named"})
			return errors.Join(err, end)
		})
		if !errors.Is(err, end) {
			t.Fatal(err)
		}
		for view, vctx := range views(ctx) {
			rows := must(s.Rows(vctx, things, store.Query{Where: expr.Eq("name", "named")}))
			if want := map[bool]int{true: 1}[end == nil]; len(rows) != want {
				t.Errorf("after %v, %s sees %d named things, want %d", end, view, len(rows), want)
			}
		}
	}
}

// TestViewsOfUnversionedTables checks that a table without versions is read as it is under every view, limits and
// filters included.
func TestViewsOfUnversionedTables(t *testing.T) {
	s, ctx := open(t)
	must(s.Insert(ctx, log, store.Row{"what": "early"}))
	past := store.WithView(ctx, bitemporal.Point{TxAt: moment()})
	all := views(ctx)
	for _, view := range all {
		counted(view, t, s, log)
	}
	counted(past, t, s, log)
	must(s.Insert(ctx, log, store.Row{"what": "late"}))
	for name, view := range all {
		if n := counted(view, t, s, log); n != 2 {
			t.Errorf("%s sees %d rows, want 2", name, n)
		}
		if n := must(s.Count(view, log, expr.Eq("what", "late"))); n != 1 {
			t.Errorf("%s counts %d late rows, want 1", name, n)
		}
	}
	if n := counted(past, t, s, log); n != 1 {
		t.Errorf("the past sees %d rows, want 1", n)
	}
	must(s.Update(ctx, log, expr.Eq("what", "early"), "", store.Row{"what": "changed"}))
	if r := must(s.Rows(past, log, store.Query{})); store.Str(r[0], "what") != "changed" {
		t.Errorf("the past keeps an old row: %v", r)
	}
}

// TestSettledPastIsKeptUntilItIsRewritten seeds an old version, reads it, and checks that a second old one and an
// erased text both show in a view that was read before.
func TestSettledPastIsKeptUntilItIsRewritten(t *testing.T) {
	s, ctx := open(t)
	view := store.WithView(ctx, bitemporal.Point{TxAt: "2022-01-01"})
	for i, day := range []string{"2021-01-01", "2021-02-01"} {
		at := must(bitemporal.Canon(day))
		must(s.Insert(store.Backdated(ctx, "seed", at), things, store.Row{"name": "secret"}))
		if n := counted(view, t, s, things); n != i+1 {
			t.Errorf("%d things in the past, want %d", n, i+1)
		}
	}
	must(s.Redact(ctx, expr.Eq("kind", "things"), func(_ string, d map[string]any) (map[string]any, []string) {
		d["name"] = "[purged]"
		return d, nil
	}))
	for _, r := range must(s.Rows(view, things, store.Query{})) {
		if store.Str(r, "name") != "[purged]" {
			t.Errorf("the erased text is still read: %v", r)
		}
	}
}

// TestDiffOfThingsWithSlices compares points around a thing that has two open slices.
func TestDiffOfThingsWithSlices(t *testing.T) {
	s, ctx := open(t)
	id := must(s.Insert(ctx, things, store.Row{"name": "Acme", "valid_from": "2020-01-01"}))
	one := moment()
	must(s.Update(ctx, things, expr.Eq("id", id), "2024-06-01", store.Row{"name": "Acme Corp"}))
	two := moment()
	three := moment()
	diff := func(a, b string) store.Diff {
		return must(s.DiffPoints(ctx, "things", bitemporal.Point{TxAt: a}, bitemporal.Point{TxAt: b}, true))
	}
	if d := diff(two, three); len(d.Added)+len(d.Removed)+len(d.Changed) != 0 {
		t.Errorf("nothing happened, yet the diff says %v", d)
	}
	d := diff(one, two)
	if len(d.Changed) != 1 || len(d.Added)+len(d.Removed) != 0 {
		t.Fatalf("one thing changed, the diff says %v", d)
	}
	if ch := store.Map(d.Changed[0], "fields")["name"]; ch != (bitemporal.Change{From: "Acme", To: "Acme Corp"}) {
		t.Errorf("the name changed as %v", ch)
	}
	d = diff("2019-01-01", two)
	if len(d.Added) != 1 || store.Str(store.Map(d.Added[0], "data"), "name") != "Acme Corp" {
		t.Errorf("one thing is new, the diff says %v", d)
	}
}

// TestSlicesComeInOrder checks the order of versions written at one time, and which of them a thing is.
func TestSlicesComeInOrder(t *testing.T) {
	s, ctx := open(t)
	for range 20 {
		id := must(s.Insert(ctx, things, store.Row{"name": "old", "valid_from": "2020-01-01"}))
		must(s.Update(ctx, things, expr.Eq("id", id), "2024-06-01", store.Row{"name": "new"}))
		h := must(s.History(ctx, "things", id))
		if len(h) != 3 || store.Str(h[1], "valid_to") != "2024-06-01" || store.Str(h[2], "valid_from") != "2024-06-01" {
			t.Fatalf("history out of order: %v", h)
		}
		if v := must(s.VersionAt(ctx, "things", id, "")); store.Str(store.Map(v, "data"), "name") != "new" {
			t.Fatalf("the thing is %v", v)
		}
	}
}

// TestLateCommitReachesAView has a slow writer commit after a faster one with a later time, reads the view in between,
// and checks that the view then shows both. In memory writers take turns, so there the order cannot arise.
func TestLateCommitReachesAView(t *testing.T) {
	s, ctx := open(t)
	if s.DB().Engine() == "memory" {
		t.Skip("writers take turns in memory")
	}
	wrote, finish, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- s.InTx(ctx, func(ctx context.Context) error {
			_, err := s.Insert(ctx, things, store.Row{"id": "slow", "valid_from": "2020-01-01"})
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	time.Sleep(time.Millisecond)
	must(s.Insert(ctx, things, store.Row{"id": "fast", "valid_from": "2020-01-01"}))
	for name, view := range views(ctx) {
		if n := counted(view, t, s, things); n != 1 {
			t.Errorf("%s sees %d things before the slow commit", name, n)
		}
	}
	close(finish)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	for name, view := range views(ctx) {
		if n := counted(view, t, s, things); n != 2 {
			t.Errorf("%s sees %d things after the slow commit, want 2", name, n)
		}
	}
}

// counting is a database that counts the reads of the log's state.
type counting struct {
	db.DB
	n atomic.Int64
}

// countingTx counts the aggregates of a transaction.
type countingTx struct {
	db.Tx
	n *atomic.Int64
}

// InTx hands out transactions that count.
func (c *counting) InTx(ctx context.Context, s scope.Scope, fn func(ctx context.Context, tx db.Tx) error) error {
	return c.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, countingTx{tx, &c.n}) })
}

// Aggregate counts.
func (c countingTx) Aggregate(ctx context.Context, t *db.Table, where expr.Expr, by []string, aggs ...db.Agg) (
	[]db.Group, error) {
	c.n.Add(1)
	return c.Tx.Aggregate(ctx, t, where, by, aggs...)
}

// TestTheLogIsLookedAtOncePerView reads many times under one view, writes, and reads again.
func TestTheLogIsLookedAtOncePerView(t *testing.T) {
	d, ctx := &counting{DB: dbtest.Schema(t, store.Migrations(), testMigrations)}, context.Background()
	s := must(store.Open(ctx, d, scope.Default, things, log))
	view := store.WithView(ctx, bitemporal.Point{ValidAt: "2024-01-01"})
	for want := 1; want <= 2; want++ {
		must(s.Insert(ctx, things, store.Row{"valid_from": "2020-01-01"}))
		counted(view, t, s, things)
		before := d.n.Load()
		for range 5 {
			if n := counted(view, t, s, things); n != want {
				t.Errorf("the view sees %d things, want %d", n, want)
			}
		}
		if n := d.n.Load() - before; n != 0 {
			t.Errorf("%d more looks at the log", n)
		}
	}
}

// TestErasedWordsLeaveEveryProcess erases words through one connection and reads the past through another that read it
// before.
func TestErasedWordsLeaveEveryProcess(t *testing.T) {
	here, there := twoServers(t)
	ctx := context.Background()
	must(here.Insert(store.Backdated(ctx, "seed", must(bitemporal.Canon("2021-01-01"))), things,
		store.Row{"name": "secret"}))
	name := func() string {
		view := store.WithView(ctx, bitemporal.Point{TxAt: "2022-01-01"})
		return store.Str(must(there.Rows(view, things, store.Query{}))[0], "name")
	}
	if at := must(there.Redacted(ctx)); name() != "secret" || at != "" {
		t.Fatalf("the past is wrong before, erased %q", at)
	}
	must(here.Redact(ctx, expr.Eq("kind", "things"), func(_ string, d map[string]any) (map[string]any, []string) {
		d["name"] = "[purged]"
		return d, nil
	}))
	if at := must(there.Redacted(ctx)); name() != "[purged]" || at == "" {
		t.Errorf("the other process still reads %s, erased %q", name(), at)
	}
}
