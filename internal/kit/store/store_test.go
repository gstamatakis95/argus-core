// Store is the bitemporal row store every domain builds on.
//
// The version log is the system of record: one row per version of every row of every versioned table, with a
// valid interval (true in the world) and a transaction interval (believed by us). A write never destroys anything:
// it closes the open version and appends a new one, in the same transaction as the change to the table, which is
// the current-belief projection. Reads under a view (WithView) answer as of any point of the two-axis plane from
// the log, and writes under a view are refused.
//
// It keeps rows through kit/db, so it runs on any database with an adapter. A Store is bound to one scope, and so is
// every transaction it opens.

package store_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Tests of the transaction clock: no version appears behind a bookmark taken inside Settled, whichever way it is
// written and whichever process writes it.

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
		if err := d.Migrate(ctx, testMigrations...); err != nil {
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

// Tests of cloning a scope: a clone of now and of an earlier moment, that the two sides stay apart afterwards, and that
// a clone can be repeated.

// in is a namespace of the default tenant.
func in(ns string) scope.Scope {
	return scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
}

// moment returns the current instant, later than every write before it and earlier than every write after it.
func moment() string {
	time.Sleep(3 * time.Millisecond)
	at := bitemporal.Today()
	time.Sleep(3 * time.Millisecond)
	return at
}

// clone clones the store's scope into a namespace at a moment.
func clone(ctx context.Context, t *testing.T, s *store.Store, ns, at string) *store.Store {
	t.Helper()
	to := must(s.For(ctx, in(ns)))
	if _, err := to.CloneFrom(ctx, s.Scope(), store.CloneOptions{AsOf: at}); err != nil {
		t.Fatal(err)
	}
	bad := must(to.Invariants(ctx, things))
	for k, v := range bad {
		if len(v) > 0 {
			t.Errorf("%s: %s broken: %v", ns, k, v)
		}
	}
	return to
}

// TestCloneAtTwoMoments clones a scope as it is and as it was, and compares each with what the source says of then.
func TestCloneAtTwoMoments(t *testing.T) {
	s, ctx := open(t)
	id := must(s.Insert(ctx, things, store.Row{"id": "a", "name": "Acme", "n": 1, "body": "first text",
		"meta": map[string]any{"k": []any{"a"}}, "valid_from": "2020-01-01"}))
	must(s.Insert(ctx, things, store.Row{"id": "gone", "name": "Short lived", "valid_from": "2020-01-01"}))
	must(s.Insert(ctx, log, store.Row{"what": "early"}))
	then := moment()
	must(s.Update(ctx, things, expr.Eq("id", id), "2024-06-01", store.Row{"name": "Acme Corp", "body": "second text"}))
	must(s.Delete(ctx, things, expr.Eq("id", "gone")))
	must(s.Insert(ctx, things, store.Row{"id": "new", "name": "Later", "body": "secret of later"}))
	must(s.Insert(ctx, log, store.Row{"what": "late"}))
	now := moment()

	past, present := clone(ctx, t, s, "past", then), clone(ctx, t, s, "present", now)
	a := must(past.Get(ctx, things, id))
	if a["name"] != "Acme" || a["body"] != "first text" || a["n"] != int64(1) {
		t.Errorf("the past clone has %v", a)
	}
	if n := must(past.Count(ctx, things, nil)); n != 2 {
		t.Errorf("the past clone has %d things, want the 2 of then", n)
	}
	if n := must(past.Count(ctx, log, nil)); n != 1 {
		t.Errorf("the past clone has %d log rows, want 1", n)
	}
	for _, b := range must(past.RawRows(ctx, store.Blobs, store.Query{})) {
		if b["text"] != "first text" {
			t.Errorf("text learned later is in the past clone: %v", b["text"])
		}
	}
	if b := must(present.Get(ctx, things, id)); b["name"] != "Acme Corp" || b["body"] != "second text" {
		t.Errorf("the present clone has %v", b)
	}
	back := store.WithView(ctx, bitemporal.Point{TxAt: then})
	if b := must(present.Get(back, things, id)); b["name"] != "Acme" {
		t.Errorf("the present clone does not know its past: %v", b)
	}
	if x, y := len(must(s.VersionsOf(ctx, "things", id))), len(must(present.VersionsOf(ctx, "things", id))); x != y {
		t.Errorf("the source has %d versions and its clone %d", x, y)
	}
}

// TestCloneIsApart writes on both sides of a clone and clones again over what is there.
func TestCloneIsApart(t *testing.T) {
	s, ctx := open(t)
	for i := range 450 {
		must(s.Insert(ctx, things, store.Row{"id": fmt.Sprintf("t%03d", i), "name": "x", "body": fmt.Sprint(i % 7)}))
	}
	to := clone(ctx, t, s, "copy", moment())
	if n := must(to.Count(ctx, things, nil)); n != 450 {
		t.Fatalf("%d of 450 rows over several pages", n)
	}
	must(to.Update(ctx, things, expr.Eq("id", "t001"), "", store.Row{"name": "edited in the clone"}))
	must(s.Update(ctx, things, expr.Eq("id", "t002"), "", store.Row{"name": "edited in the source"}))
	if r := must(s.Get(ctx, things, "t001")); r["name"] != "x" {
		t.Error("a write to the clone reached the source")
	}
	if r := must(to.Get(ctx, things, "t002")); r["name"] != "x" {
		t.Error("a write to the source reached the clone")
	}
	again := clone(ctx, t, s, "copy", moment())
	if r := must(again.Get(ctx, things, "t001")); r["name"] != "x" {
		t.Error("cloning again kept an edit of the first clone")
	}
}

// Tests of narrow reads of the past: they give what filtering the whole snapshot gives.

// TestNarrowReadsAgree renames and ends things, then asks for some by key and by name at many points, once with a
// filter that leads to an index and once with the same filter hidden behind a double negation, which reads the whole
// snapshot.
func TestNarrowReadsAgree(t *testing.T) {
	s, ctx := open(t)
	var ids, times []string
	for i, name := range []string{"a", "b", "a", "c"} {
		id := must(s.Insert(ctx, things, store.Row{"name": name, "n": i, "body": "text of " + name,
			"valid_from": "2020-01-01"}))
		ids, times = append(ids, id), append(times, store.Now())
	}
	must(s.Update(ctx, things, expr.Eq("id", ids[0]), "2021-01-01", store.Row{"name": "b"}))
	times = append(times, store.Now())
	must(s.Update(ctx, things, expr.Eq("id", ids[1]), "", store.Row{"name": "c"}))
	times = append(times, store.Now())
	must(s.Delete(ctx, things, expr.Eq("id", ids[2])))
	times = append(times, store.Now(), "")
	filters := map[string]expr.Expr{
		"one key":      expr.Eq("id", ids[0]),
		"two keys":     expr.In("id", ids[0], ids[2]),
		"no key":       expr.In[string]("id"),
		"a name":       expr.Eq("name", "b"),
		"either":       expr.Or(expr.Eq("name", "a"), expr.Eq("id", ids[3])),
		"both":         expr.And(expr.In("name", "a", "b"), expr.Gt("n", 0)),
		"half narrow":  expr.Or(expr.Eq("name", "a"), expr.Gt("n", 2)),
		"no such name": expr.Eq("name", "z"),
	}
	for _, valid := range []string{"", "2019-01-01", "2020-06-01", "2022-01-01"} {
		for _, tx := range times {
			view := store.WithView(ctx, bitemporal.Point{ValidAt: valid, TxAt: tx})
			for name, f := range filters {
				order := []expr.Order{expr.Asc("id")}
				got := must(s.Rows(view, things, store.Query{Where: f, Order: order}))
				want := must(s.Rows(view, things, store.Query{Where: expr.Not(expr.Not(f)), Order: order}))
				if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
					t.Errorf("%s at %q as known at %q: %v, want %v", name, valid, tx, got, want)
				}
			}
		}
	}
}

// Tests of two writers at once: an atomic action that comes to a thing after somebody else changed it, and a follower
// that waits for a slow write without holding the others up.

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
		if err := d.Migrate(ctx, testMigrations...); err != nil {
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

// Tests of the second wall: row-level security stops a role that is not the owner from crossing scopes even when
// its SQL names no tenant at all.

// appRole creates a login role without superuser or BYPASSRLS rights and opens the schema as that role.
func appRole(t *testing.T, owner *pg.DB) *pg.DB {
	ctx := context.Background()
	stmts := []string{
		`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'argus_rls_test') THEN
		   CREATE ROLE argus_rls_test LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'argus_rls_test'; END IF; END $$`,
		"GRANT USAGE ON SCHEMA " + pgx.Identifier{owner.Schema()}.Sanitize() + " TO argus_rls_test",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + pgx.Identifier{owner.Schema()}.Sanitize() +
			" TO argus_rls_test",
	}
	for _, s := range stmts {
		if _, err := owner.Pool.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(dbtest.Server(t))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("argus_rls_test", "argus_rls_test")
	app, err := pg.Open(ctx, u.String(), owner.Schema())
	if err != nil {
		t.Fatalf("cannot connect as the test role: %v", err)
	}
	t.Cleanup(app.Close)
	return app
}

// TestRowLevelSecurity writes rows for two tenants and reads and writes as a plain role with raw SQL.
func TestRowLevelSecurity(t *testing.T) {
	ctx := context.Background()
	owner := dbtest.Postgres(t, testMigrations...)
	app := appRole(t, owner)
	a, b := scope.Scope{Tenant: "a", Namespace: "default"}, scope.Scope{Tenant: "b", Namespace: "default"}
	for _, s := range []scope.Scope{a, b} {
		err := app.Raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO things (tenant, namespace, id, name) VALUES ($1, $2, $3, $3)",
				s.Tenant, s.Namespace, "x_"+s.Tenant)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err := app.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM things").Scan(&n)
	})
	if err != nil || n != 1 {
		t.Fatalf("tenant a sees %d rows (%v), want 1", n, err)
	}
	err = app.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO things (tenant, namespace, id) VALUES ('b', 'default', 'sneak')")
		return err
	})
	if err == nil {
		t.Fatal("tenant a wrote a row of tenant b")
	}
	err = app.Raw(ctx, b, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE things SET name = 'stolen'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var name string
	err = owner.Raw(ctx, a, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT name FROM things WHERE id = 'x_a'").Scan(&name)
	})
	if err != nil || name != "x_a" {
		t.Fatalf("tenant b changed tenant a's row: %q %v", name, err)
	}
}

// Tests of reads of the past that were kept in memory: they answer with what the log holds when asked. And of diffs and
// single things with several valid-time slices.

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
	d, ctx := &counting{DB: dbtest.Schema(t, testMigrations...)}, context.Background()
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

// Tests of the bitemporal store against Postgres: versions on every write, corrections against changes in the
// world, reads of the past, the scope wall and the invariants.

var things = &store.Table{Name: "things", World: true, Hashed: []string{"body"}, Past: []string{"name"},
	Columns: store.Cols("id", store.Text, "name", store.Text, "n", store.Integer, "body", store.Text, "meta",
		store.JSON, "valid_from", store.Moment, "valid_to", store.Moment, "created_at", store.Stamp)}

var log = &store.Table{Name: "log", Key: "seq", Serial: true, Unversioned: true, Columns: store.Cols(
	"seq", store.Integer, "what", store.Text, "created_at", store.Stamp)}

var testMigrations = store.Migrations(fstest.MapFS{"migrations/00100_things.sql": {Data: []byte(`
CREATE TABLE things (tenant text NOT NULL, namespace text NOT NULL, id text NOT NULL, name text, n bigint,
  body text, meta jsonb, valid_from text, valid_to text, created_at text, PRIMARY KEY (tenant, namespace, id));
SELECT scope_wall('things');
CREATE TABLE log (tenant text NOT NULL, namespace text NOT NULL, seq bigserial, what text, created_at text,
  PRIMARY KEY (tenant, namespace, seq));
SELECT scope_wall('log');
`)}}, things, log)

// open makes a store over a fresh schema.
func open(t *testing.T) (*store.Store, context.Context) {
	d := dbtest.Schema(t, testMigrations...)
	ctx := context.Background()
	s, err := store.Open(ctx, d, scope.Default, things, log)
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

// must panics on an error, which fails the test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestVersionsAndTimeTravel writes, corrects and changes a thing, then reads it back at earlier points.
func TestVersionsAndTimeTravel(t *testing.T) {
	s, ctx := open(t)
	ctx = s.Acting(ctx, "human", "ana", "test", false)
	id := must(s.Insert(ctx, things, store.Row{"name": "Acme", "n": 1, "body": "long text",
		"meta": map[string]any{"k": []any{"a"}}, "valid_from": "2020-01-01"}))
	before := bitemporal.Today()
	time.Sleep(2 * time.Millisecond)
	must(s.Update(ctx, things, expr.Eq("id", id), "", store.Row{"n": 2}))
	must(s.Update(ctx, things, expr.Eq("id", id), "2024-06-01", store.Row{"name": "Acme Corp"}))
	vs := must(s.VersionsOf(ctx, "things", id))
	if len(vs) != 4 {
		t.Fatalf("want 4 versions (insert, correction, split in two), got %d", len(vs))
	}
	past := must(s.Rows(store.WithView(ctx, bitemporal.Point{TxAt: before}), things, store.Query{}))
	if len(past) != 1 || store.Int(past[0], "n") != 1 || store.Str(past[0], "body") != "long text" {
		t.Fatalf("as believed before the correction: %v", past)
	}
	world := must(s.Rows(store.WithView(ctx, bitemporal.Point{ValidAt: "2023-01-01"}), things, store.Query{}))
	if len(world) != 1 || store.Str(world[0], "name") != "Acme" {
		t.Fatalf("as true in 2023: %v", world)
	}
	viewed := store.WithView(ctx, bitemporal.Point{ValidAt: "2023-01-01"})
	if _, err := s.Insert(viewed, things, store.Row{}); err == nil {
		t.Fatal("writes under a view must be refused")
	}
	bad := must(s.Invariants(ctx, things))
	for k, v := range bad {
		if len(v) > 0 {
			t.Fatalf("%s: %v", k, v)
		}
	}
	h := must(s.History(ctx, "things", id))
	if _, ok := store.Map(h[1], "changed")["n"]; !ok {
		t.Fatalf("history shows the change of n: %v", h[1]["changed"])
	}
}

// TestDeleteAggregateAndScope checks removal, aggregates, serial keys and that another scope sees nothing.
func TestDeleteAggregateAndScope(t *testing.T) {
	s, ctx := open(t)
	for i := range 3 {
		must(s.Insert(ctx, things, store.Row{"name": "x", "n": i}))
	}
	r := store.Row{"what": "a"}
	must(s.Insert(ctx, log, r))
	if store.Int(r, "seq") == 0 {
		t.Fatal("a serial key is filled in")
	}
	agg := must(s.Aggregate(ctx, things, nil, store.Agg{Fn: "max", Col: "n"}, store.Agg{Fn: "count"}))
	if store.Int(store.Row{"v": agg[0]}, "v") != 2 || agg[1].(int64) != 3 {
		t.Fatalf("aggregates %v", agg)
	}
	if n := must(s.Delete(ctx, things, expr.Eq("n", 0))); n != 1 {
		t.Fatalf("deleted %d", n)
	}
	other := must(s.For(ctx, scope.Scope{Tenant: "acme", Namespace: "default"}))
	if n := must(other.Count(ctx, things, nil)); n != 0 {
		t.Fatalf("another scope sees %d rows", n)
	}
	g := must(s.GroupBy(ctx, things, nil, "name"))
	if len(g) != 1 || g[0].N != 2 {
		t.Fatalf("groups %v", g)
	}
	if err := s.KVSet(ctx, "k", map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	v := must(s.KVGet(ctx, "k", nil))
	if v.(map[string]any)["a"].(float64) != 1 {
		t.Fatalf("kv %v", v)
	}
}

// TestJSONColumnHoldsAString checks that a bare string (even one that reads as a number) round-trips in a JSON
// column, live and in the version log.
func TestJSONColumnHoldsAString(t *testing.T) {
	s, ctx := open(t)
	for _, v := range []string{"john.smith@acme.example", "40", "true"} {
		id := must(s.Insert(ctx, things, store.Row{"name": "x", "meta": v}))
		if got := must(s.Get(ctx, things, id))["meta"]; got != v {
			t.Fatalf("live: %#v, want %#v", got, v)
		}
		vs := must(s.VersionsOf(ctx, "things", id))
		if got := store.Map(vs[0], "data")["meta"]; got != v {
			t.Fatalf("version: %#v, want %#v", got, v)
		}
	}
}

// TestSettledWaits checks that Settled runs only after a grouped write that is under way has been committed.
func TestSettledWaits(t *testing.T) {
	s, ctx := open(t)
	inside, wrote := make(chan struct{}), make(chan error, 1)
	go func() {
		wrote <- s.InTx(ctx, func(ctx context.Context) error {
			_, err := s.Insert(ctx, things, store.Row{"id": "a", "name": "first"})
			close(inside)
			time.Sleep(100 * time.Millisecond)
			return err
		})
	}()
	<-inside
	n := 0
	if err := s.Settled(ctx, func(ctx context.Context) error {
		rows, err := s.Rows(ctx, things, store.Query{})
		n = len(rows)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil || n != 1 {
		t.Fatalf("Settled saw %d rows, want 1 (%v)", n, err)
	}
}

// TestAReasonIsCutBetweenCharacters checks that a long reason in another alphabet stays text.
func TestAReasonIsCutBetweenCharacters(t *testing.T) {
	s, ctx := open(t)
	ctx = s.Acting(ctx, "human", "ann", "a"+strings.Repeat("ώ", 150), true)
	if _, err := s.Insert(ctx, things, store.Row{"id": "a", "name": "first"}); err != nil {
		t.Fatal(err)
	}
	vs, err := s.VersionsOf(ctx, "things", "a")
	if err != nil || len(vs) != 1 {
		t.Fatalf("%v %v", vs, err)
	}
	if r := store.Str(vs[0], "reason"); !utf8.ValidString(r) || len(r) < 198 || len(r) > 200 {
		t.Errorf("the reason has %d bytes and ends in %q", len(r), r[len(r)-3:])
	}
}

// TestInvariantsSeeWhatNobodyVersioned changes a live row behind the store's back.
func TestInvariantsSeeWhatNobodyVersioned(t *testing.T) {
	s, ctx := open(t)
	id := must(s.Insert(ctx, things, store.Row{"name": "Acme"}))
	err := s.DB().InTx(ctx, scope.Default, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Set(ctx, things.Spec(), expr.Eq("id", id), db.Row{"n": 5})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := must(s.Invariants(ctx, things))["projection"]; len(got) != 1 || got[0] != "things/"+id {
		t.Errorf("the check found %v", got)
	}
}

// Tests of watching writes: one call for a transaction with the first and the last state of each thing, no call for
// one that was undone, and the call after the commit.

// TestWatch changes things in one transaction, in a nested one and in one that is undone.
func TestWatch(t *testing.T) {
	s, ctx := open(t)
	var seen [][]store.Changed
	after, fails := 0, false
	s.Watch(func(_ context.Context, _ *store.Store, c []store.Changed) (func(context.Context), error) {
		seen = append(seen, c)
		if fails {
			return nil, errors.New("no")
		}
		return func(context.Context) { after++ }, nil
	})
	var id string
	change := func(ctx context.Context) error {
		id = must(s.Insert(ctx, things, store.Row{"name": "a"}))
		return s.InTx(ctx, func(ctx context.Context) error {
			_, err := s.Update(ctx, things, expr.Eq("id", id), "", store.Row{"name": "b"})
			return err
		})
	}
	if err := s.InTx(ctx, change); err != nil || len(seen) != 1 || len(seen[0]) != 1 {
		t.Fatalf("%v, seen %+v", err, seen)
	}
	if first := seen[0][0]; first.Old != nil || first.New["name"] != "b" || after != 1 {
		t.Fatalf("%+v, %d calls after", seen, after)
	}
	must(s.Update(ctx, things, expr.Eq("id", id), "", store.Row{"name": "c"}))
	if last := seen[1][0]; last.Old["name"] != "b" || last.New["name"] != "c" || after != 2 {
		t.Fatalf("%+v, %d calls after", last, after)
	}
	fails = true
	if err := s.InTx(ctx, change); err == nil || after != 2 {
		t.Fatalf("a watcher's error must undo the transaction: %v, %d calls after", err, after)
	}
	if rows := must(s.Rows(ctx, things, store.Query{})); len(rows) != 1 {
		t.Errorf("%d rows after the undo", len(rows))
	}
}

// TestWatcherWrites has a watcher write in the transaction and again after it, under one atomic action, and checks
// that the first write shares the action's time and the second comes after a bookmark taken in between.
func TestWatcherWrites(t *testing.T) {
	s, ctx := open(t)
	mark := ""
	s.Watch(func(ctx context.Context, s *store.Store, c []store.Changed) (func(context.Context), error) {
		if c[0].ID != "a" {
			return nil, nil
		}
		_, err := s.Insert(ctx, things, store.Row{"id": "inside"})
		return func(ctx context.Context) {
			mark = bookmark(ctx, t, s)
			must(s.Insert(ctx, things, store.Row{"id": "after"}))
		}, err
	})
	must(s.Insert(s.Acting(ctx, "human", "ana", "", true), things, store.Row{"id": "a"}))
	at := func(id string) string { return store.Str(must(s.VersionsOf(ctx, "things", id))[0], "tx_from") }
	if at("inside") != at("a") {
		t.Errorf("the watcher wrote at %s, the action at %s", at("inside"), at("a"))
	}
	if mark != at("a") || at("after") <= mark {
		t.Errorf("written after the commit at %s, behind the bookmark %s", at("after"), mark)
	}
}
