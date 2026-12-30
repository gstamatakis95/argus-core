// Tests of the bitemporal store against Postgres: versions on every write, corrections against changes in the
// world, reads of the past, the scope wall and the invariants.

package store_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
