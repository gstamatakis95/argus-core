// Tests of the transaction clock: no version appears behind a bookmark taken inside Settled, whichever way it is
// written and whichever process writes it.

package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// bookmark is the newest transaction time of the log, read inside Settled.
func bookmark(ctx context.Context, t *testing.T, s *store.Store) string {
	t.Helper()
	var mark string
	err := s.Settled(ctx, func(ctx context.Context) error {
		got, err := s.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"})
		if err == nil {
			mark, _ = got[0].(string)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return mark
}

// upTo lists the versions that began at or before a time.
func upTo(ctx context.Context, t *testing.T, s *store.Store, mark string) map[string]bool {
	t.Helper()
	rows, err := s.RawRows(ctx, store.Versions, store.Query{Where: expr.Le("tx_from", mark)})
	if err != nil {
		t.Error(err)
	}
	out := map[string]bool{}
	for _, r := range rows {
		out[store.Str(r, "vid")] = true
	}
	return out
}

// TestAtomicTimeIsTakenAtTheFirstWrite begins an atomic action, lets another write and a reader pass it, and checks
// that the action's versions come after the reader's bookmark, all at one time.
func TestAtomicTimeIsTakenAtTheFirstWrite(t *testing.T) {
	s, ctx := open(t)
	act := s.Acting(ctx, "human", "ana", "slow", true)
	if at := store.TxOf(act); at != "" {
		t.Errorf("a time is fixed outside a transaction: %s", at)
	}
	must(s.Insert(ctx, things, store.Row{"name": "fast"}))
	mark := bookmark(ctx, t, s)
	told := ""
	err := s.InTx(act, func(ctx context.Context) error {
		told = store.TxOf(ctx)
		if _, err := s.Insert(ctx, things, store.Row{"id": "a", "name": "slow"}); err != nil {
			return err
		}
		_, err := s.Insert(s.Acting(ctx, "", "", "nested", true), things, store.Row{"id": "b", "name": "slow"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		at := store.Str(must(s.VersionsOf(ctx, "things", id))[0], "tx_from")
		if at <= mark || at != told {
			t.Errorf("%s was written at %s, want %s, after the bookmark %s", id, at, told, mark)
		}
	}
}

// TestAtomicActionOverTwoTransactions checks that a reader between two transactions of one action misses nothing.
func TestAtomicActionOverTwoTransactions(t *testing.T) {
	s, ctx := open(t)
	act := s.Acting(ctx, "human", "ana", "in two steps", true)
	must(s.Insert(act, things, store.Row{"id": "a"}))
	mark := bookmark(ctx, t, s)
	must(s.Insert(act, things, store.Row{"id": "b"}))
	if at := store.Str(must(s.VersionsOf(ctx, "things", "b"))[0], "tx_from"); at <= mark {
		t.Errorf("the second step was written at %s, behind the bookmark %s", at, mark)
	}
}

// TestNothingAppearsBehindABookmark writes in every way at once while readers take bookmarks, and checks that what is
// at or before each bookmark in the end was there when it was taken.
func TestNothingAppearsBehindABookmark(t *testing.T) {
	s, ctx := open(t)
	add := func(ctx context.Context) error {
		_, err := s.Insert(ctx, things, store.Row{"name": "x"})
		time.Sleep(time.Millisecond)
		return err
	}
	twice := func(ctx context.Context) error {
		if err := add(ctx); err != nil {
			return err
		}
		return add(ctx)
	}
	ways := []func(ctx context.Context) error{
		add,
		func(ctx context.Context) error { return s.InTx(s.Acting(ctx, "human", "ana", "", true), twice) },
		func(ctx context.Context) error { return s.Atomic(ctx, twice) },
		func(ctx context.Context) error { return s.Exclusive(ctx, "x", twice) },
		func(ctx context.Context) error { return s.KVSet(ctx, "k", bitemporal.Today()) },
		func(ctx context.Context) error {
			_, err := s.Update(ctx, things, expr.Eq("id", "one"), "", store.Row{"name": bitemporal.Today()})
			return err
		},
	}
	must(s.Insert(ctx, things, store.Row{"id": "one"}))
	var writers sync.WaitGroup
	for _, way := range ways {
		writers.Go(func() {
			for range 15 {
				if err := way(ctx); err != nil {
					t.Error(err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()
	seen := map[string]map[string]bool{}
	for open := true; open; {
		select {
		case <-done:
			open = false
		default:
		}
		mark := bookmark(ctx, t, s)
		seen[mark] = upTo(ctx, t, s, mark)
	}
	for mark, then := range seen {
		for vid := range upTo(ctx, t, s, mark) {
			if !then[vid] {
				t.Errorf("version %s appeared behind the bookmark %s", vid, mark)
			}
		}
	}
}

// TestClockFollowsOtherProcesses has another connection, whose clock is an hour ahead, write and end a version, and
// checks that this one goes on after both.
func TestClockFollowsOtherProcesses(t *testing.T) {
	ctx, url := context.Background(), dbtest.Database(t)
	stores := make([]*store.Store, 2)
	for i := range stores {
		d := must(db.Open(ctx, url, "clocks"))
		t.Cleanup(d.Close)
		if err := d.Migrate(ctx, store.Migrations(), testMigrations); err != nil {
			t.Fatal(err)
		}
		stores[i] = must(store.Open(ctx, d, scope.Default, things, log))
	}
	here, there := stores[0], stores[1]
	for i, step := range []func(ctx context.Context) error{
		func(ctx context.Context) error {
			_, err := there.Insert(ctx, things, store.Row{"id": "far"})
			return err
		},
		func(ctx context.Context) error {
			_, err := there.Delete(ctx, things, expr.Eq("id", "far"))
			return err
		},
	} {
		ahead := bitemporal.Micros(time.Now().Add(time.Duration(i+1) * time.Hour))
		if err := step(store.Backdated(ctx, "a fast clock", ahead)); err != nil {
			t.Fatal(err)
		}
		id := must(here.Insert(ctx, things, store.Row{"name": "after"}))
		if at := store.Str(must(here.VersionsOf(ctx, "things", id))[0], "tx_from"); at <= ahead {
			t.Errorf("step %d: written at %s, behind %s", i, at, ahead)
		}
	}
}

// TestBackdatedRowsWereMadeThen writes two rows under a backdated context, also one of a person: they were made at that
// time, in the order they were written.
func TestBackdatedRowsWereMadeThen(t *testing.T) {
	s, ctx := open(t)
	then := "2025-03-01T09:00:00.000000+00:00"
	ctx = store.Backdated(ctx, "replay", then)
	first := must(s.Get(ctx, things, must(s.Insert(ctx, things, store.Row{"name": "first"}))))
	ctx = s.Acting(ctx, "human", "ana", "", true)
	second := must(s.Get(ctx, things, must(s.Insert(ctx, things, store.Row{"name": "second"}))))
	a, b := store.Str(first, "created_at"), store.Str(second, "created_at")
	if a != then || b <= a || b[:19] != then[:19] {
		t.Errorf("made at %s and %s", a, b)
	}
}

// TestPagesByMark reads versions that share one transaction time in small pages, each exactly once.
func TestPagesByMark(t *testing.T) {
	s, ctx := open(t)
	must(s.Insert(ctx, things, store.Row{"id": "before"}))
	err := s.InTx(s.Acting(ctx, "human", "ana", "", true), func(ctx context.Context) error {
		for i := range 10 {
			if _, err := s.Insert(ctx, things, store.Row{"id": fmt.Sprint("t", i)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	must(s.Insert(ctx, things, store.Row{"id": "after"}))
	for name, next := range map[string]func(m store.Mark) ([]store.Row, error){
		"learned": func(m store.Mark) ([]store.Row, error) { return s.LearnedAfter(ctx, m, "things", "", "", 3) },
		"range": func(m store.Mark) ([]store.Row, error) {
			return s.Range(ctx, store.Window{Kind: "things", After: m, Limit: 3})
		},
	} {
		seen, mark := map[string]int{}, store.Mark{}
		for page := must(next(mark)); len(page) > 0; page = must(next(mark)) {
			for _, v := range page {
				seen[store.Str(v, "id")]++
			}
			mark = store.MarkOf(page[len(page)-1])
		}
		if len(seen) != 12 {
			t.Errorf("%s: %d things over all pages, want 12", name, len(seen))
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("%s: %s came %d times", name, id, n)
			}
		}
	}
}

// TestFirstKVSetsAtOnce sets one new key from many places at once.
func TestFirstKVSetsAtOnce(t *testing.T) {
	s, ctx := open(t)
	var all sync.WaitGroup
	for i := range 8 {
		all.Go(func() {
			if err := s.KVSet(ctx, "k", i); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if n := len(must(s.Rows(ctx, store.KV, store.Query{}))); n != 1 {
		t.Errorf("%d rows for one key", n)
	}
}

// TestSameValueAddsNoVersion sets a key to what it holds, then to something else, and checks that only the second adds
// a version and that a correction keeps the start of the first.
func TestSameValueAddsNoVersion(t *testing.T) {
	s, ctx := open(t)
	for _, v := range []string{"v", "v", "w"} {
		if err := s.KVSet(ctx, "k", v); err != nil {
			t.Fatal(err)
		}
	}
	vs := must(s.VersionsOf(ctx, "kv", "k"))
	if len(vs) != 2 {
		t.Fatalf("%d versions, want 2", len(vs))
	}
	if vs[0]["valid_from"] != vs[1]["valid_from"] {
		t.Errorf("the correction moved the start from %v to %v", vs[0]["valid_from"], vs[1]["valid_from"])
	}
}

// TestNoLowerKeyAppearsAfterSettled appends to a serial table outside any group while readers note its highest key, and
// checks that no row with a lower key comes later.
func TestNoLowerKeyAppearsAfterSettled(t *testing.T) {
	s, ctx := open(t)
	var writers sync.WaitGroup
	for range 6 {
		writers.Go(func() {
			for range 40 {
				if _, err := s.Insert(ctx, log, store.Row{"what": "x"}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()
	seen := map[int64]int{}
	for open := true; open; {
		select {
		case <-done:
			open = false
		default:
		}
		err := s.Settled(ctx, func(ctx context.Context) error {
			rows, err := s.Rows(ctx, log, store.Query{Order: []expr.Order{expr.Asc("seq")}})
			if len(rows) > 0 {
				seen[store.Int(rows[len(rows)-1], "seq")] = len(rows)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for key, then := range seen {
		if n := must(s.Count(ctx, log, expr.Le("seq", key))); n != then {
			t.Errorf("%d rows up to key %d, %d when it was read", n, key, then)
		}
	}
}
