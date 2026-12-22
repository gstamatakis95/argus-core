// Tests of watching writes: one call for a transaction with the first and the last state of each thing, no call for
// one that was undone, and the call after the commit.

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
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
	if err := s.InTx(ctx, change); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || len(seen[0]) != 1 || seen[0][0].Old != nil || seen[0][0].New["name"] != "b" || after != 1 {
		t.Fatalf("%+v, %d calls after", seen, after)
	}
	if _, err := s.Update(ctx, things, expr.Eq("id", id), "", store.Row{"name": "c"}); err != nil {
		t.Fatal(err)
	}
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
