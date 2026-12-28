// Tests of two writers at once: an atomic action that comes to a thing after somebody else changed it, and a follower
// that waits for a slow write without holding the others up.

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// twoServers opens one Postgres schema twice, as two processes do. In memory writers take turns, so there is nothing to
// test there.
func twoServers(t *testing.T) (here, there *store.Store) {
	t.Helper()
	dbtest.Server(t)
	ctx, url := context.Background(), dbtest.Database(t)
	stores := make([]*store.Store, 2)
	for i := range stores {
		d := must(db.Open(ctx, url, "two"))
		t.Cleanup(d.Close)
		if err := d.Migrate(ctx, store.Migrations(), testMigrations); err != nil {
			t.Fatal(err)
		}
		stores[i] = must(store.Open(ctx, d, scope.Default, things, log))
	}
	return stores[0], stores[1]
}

// sound fails the test when the log breaks an invariant.
func sound(ctx context.Context, t *testing.T, s *store.Store) {
	t.Helper()
	bad, err := s.Invariants(ctx, things)
	if err != nil {
		t.Fatal(err)
	}
	for name, found := range bad {
		if len(found) != 0 {
			t.Errorf("%s is broken: %v", name, found)
		}
	}
}

// TestAnActionNeverEndsAVersionBackwards has an atomic action take its time, another connection change, end and add
// things, and the action then come to each of them in every way there is to write.
func TestAnActionNeverEndsAVersionBackwards(t *testing.T) {
	here, there := twoServers(t)
	ctx := context.Background()
	for _, id := range []string{"changed", "dropped", "split", "deleted"} {
		must(here.Insert(ctx, things, store.Row{"id": id, "name": "old", "valid_from": "2020-01-01"}))
	}
	item := func(name string) []store.Item {
		return []store.Item{{ID: "bare", Data: map[string]any{"name": name}}}
	}
	if err := here.Emit(ctx, "bare", item("old"), "", ""); err != nil {
		t.Fatal(err)
	}
	set := func(ctx context.Context, s *store.Store, id, day, name string) {
		must(s.Update(ctx, things, expr.Eq("id", id), day, store.Row{"name": name}))
	}
	err := here.InTx(here.Acting(ctx, "human", "ana", "", true), func(ctx context.Context) error {
		must(here.Insert(ctx, things, store.Row{"id": "first"}))
		took := store.TxOf(ctx)
		for _, id := range []string{"changed", "dropped", "split"} {
			set(context.Background(), there, id, "", "theirs")
		}
		must(there.Delete(context.Background(), things, expr.Eq("id", "deleted")))
		if err := there.Emit(context.Background(), "bare", item("theirs"), "", ""); err != nil {
			return err
		}
		must(here.Insert(ctx, things, store.Row{"id": "untouched"}))
		if at := store.TxOf(ctx); at != took {
			t.Errorf("the action left its time %s for %s without a need", took, at)
		}
		set(ctx, here, "changed", "", "ours")
		must(here.Delete(ctx, things, expr.Eq("id", "dropped")))
		set(ctx, here, "split", "2024-01-01", "ours")
		must(here.Insert(ctx, things, store.Row{"id": "deleted", "name": "ours"}))
		set(ctx, here, "first", "", "ours")
		return here.Emit(ctx, "bare", item("ours"), took, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	sound(ctx, t, here)
	vs := must(here.VersionsOf(ctx, "things", "changed"))
	if last := vs[len(vs)-1]; len(vs) != 3 || store.Str(store.Map(last, "data"), "name") != "ours" {
		t.Errorf("the versions are %v", vs)
	}
}

// TestAnActionBesideAPlainWrite changes one thing in one transaction inside an atomic action, outside it and inside it
// again.
func TestAnActionBesideAPlainWrite(t *testing.T) {
	s, ctx := open(t)
	must(s.Insert(ctx, things, store.Row{"id": "one"}))
	err := s.InTx(ctx, func(ctx context.Context) error {
		inside := s.Acting(ctx, "human", "ana", "", true)
		for i, ctx := range []context.Context{inside, ctx, inside} {
			must(s.Update(ctx, things, expr.Eq("id", "one"), "", store.Row{"n": i}))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sound(ctx, t, s)
}

// TestAFollowerDoesNotHoldWritersUp keeps a write open. A follower gives up after a moment, leaves the scope alone, and
// a writer that came after it goes on. Once its patience is longer than the write takes, it gets through.
func TestAFollowerDoesNotHoldWritersUp(t *testing.T) {
	here, there := twoServers(t)
	ctx := context.Background()
	var log store.Patience
	ran := 0
	look := func() bool {
		t.Helper()
		return must(log.Settled(ctx, there, func(context.Context) error { ran++; return nil }))
	}
	wrote, finish, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- here.InTx(ctx, func(ctx context.Context) error {
			_, err := here.Insert(ctx, things, store.Row{"name": "slow"})
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	began, passed := time.Now(), make(chan time.Duration, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		must(here.Insert(ctx, things, store.Row{"name": "beside"}))
		passed <- time.Since(began)
	}()
	if look() {
		t.Error("a write under way was not waited for")
	}
	if took := <-passed; took > time.Second {
		t.Errorf("a writer was held up for %v", took)
	}
	again := time.Now()
	if look() || time.Since(again) > 100*time.Millisecond {
		t.Errorf("the scope is not left alone after a wait, %v", time.Since(again))
	}
	time.AfterFunc(900*time.Millisecond, func() { close(finish) })
	if err := log.Wait(ctx, there, func(context.Context) error { ran++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if !look() || ran != 2 {
		t.Errorf("it ran %d times, want 2", ran)
	}
}

// TestPatienceGrows follows a scope where every write takes longer than the first wait, one after another without a
// gap, and checks that the follower gets through all the same.
func TestPatienceGrows(t *testing.T) {
	here, there := twoServers(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan struct{})
	started := make(chan struct{}, 100)
	slow := func(after time.Duration) {
		time.Sleep(after)
		for ctx.Err() == nil {
			_ = here.InTx(context.Background(), func(ctx context.Context) error {
				_, err := here.Insert(ctx, things, store.Row{"name": "slow"})
				started <- struct{}{}
				time.Sleep(600 * time.Millisecond)
				return err
			})
		}
		ended <- struct{}{}
	}
	go slow(0)
	go slow(300 * time.Millisecond)
	<-started
	<-started
	var log store.Patience
	through := false
	for end := time.Now().Add(20 * time.Second); !through && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		through = must(log.Settled(context.Background(), there, func(context.Context) error { return nil }))
	}
	stop()
	<-ended
	<-ended
	if !through {
		t.Error("the follower never got through")
	}
}
