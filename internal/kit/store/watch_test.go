// Tests of watching writes: one call for a transaction with the first and the last state of each thing, no call for
// one that was undone, and the call after the commit.

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
