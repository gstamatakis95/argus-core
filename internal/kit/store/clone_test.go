// Tests of cloning a scope: a clone of now and of an earlier moment, that the two sides stay apart afterwards, and that
// a clone can be repeated.

package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
