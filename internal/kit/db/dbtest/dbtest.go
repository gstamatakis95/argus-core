// Package dbtest gives tests a database. Schema and URL answer from memory, so a plain `go test ./...` needs no
// server. With ARGUS_TEST_DATABASE_URL set (CI runs the suite both ways) the same tests run on that server, each in
// a schema or database of its own. Run is the contract every adapter of kit/db must meet.
package dbtest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Server returns the Postgres test server's URL, skipping the test when none is configured. It is for tests of what
// only Postgres does.
func Server(t testing.TB) string {
	t.Helper()
	u := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("ARGUS_TEST_DATABASE_URL is not set")
	}
	return u
}

// URL returns the test server's URL, or an empty database in memory when none is configured.
func URL(testing.TB) string {
	if u := os.Getenv("ARGUS_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return fresh("memory://u")
}

// Schema opens a new schema with the migrations applied and drops it when the test ends.
func Schema(t testing.TB, migrations ...fs.FS) db.DB {
	t.Helper()
	u := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if u == "" {
		return mem.Open(fresh("memory://t"), "test")
	}
	return on(t, u, migrations)
}

// Postgres opens a new schema on the test server, skipping the test when there is none.
func Postgres(t testing.TB, migrations ...fs.FS) *pg.DB {
	t.Helper()
	return on(t, Server(t), migrations).(*pg.DB)
}

// on opens a new schema on a server.
func on(t testing.TB, u string, migrations []fs.FS) db.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, u, fresh("t"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Drop(ctx)
		d.Close()
	})
	if err := d.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	return d
}

// fresh is a name nobody else uses.
func fresh(prefix string) string {
	return fmt.Sprintf("%s_%x", prefix, rand.Uint64())
}

// Database makes an empty database, drops it when the test ends and returns its URL, for tests that open several
// schemas.
func Database(t testing.TB) string {
	t.Helper()
	base := os.Getenv("ARGUS_TEST_DATABASE_URL")
	if base == "" {
		return fresh("memory://db")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pg.Open(ctx, base, "public")
	if err != nil {
		t.Fatal(err)
	}
	name := fresh("db")
	if _, err := conn.Pool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Pool.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close()
	})
	u.Path = "/" + name
	return u.String()
}

// The contract of a database adapter, as a test every adapter runs.

// things is the table the contract works on.
var things = &db.Table{Name: "things", Key: "id", Index: []string{"name"}, Unique: [][]string{{"name", "n"}},
	Columns: []db.Column{{Name: "id"}, {Name: "name"}, {Name: "n", Type: db.Integer}, {Name: "x", Type: db.Real},
		{Name: "ok", Type: db.Boolean}, {Name: "meta", Type: db.JSON}, {Name: "at", Type: db.Time},
		{Name: "seen", Type: db.Stamp}, {Name: "since", Type: db.Moment}}}

// counted is a table the database numbers.
var counted = &db.Table{Name: "counted", Key: "seq", Serial: true, Columns: []db.Column{
	{Name: "seq", Type: db.Integer}, {Name: "what"}}}

// shared is a table read across scopes.
var shared = &db.Table{Name: "shared", Global: true, Columns: []db.Column{{Name: "seen"}}}

// Migrations create the contract's tables, for adapters that need them.
var Migrations = fstest.MapFS{"00001_contract.sql": {Data: []byte(`
CREATE TABLE things (tenant text NOT NULL, namespace text NOT NULL, id text NOT NULL, name text, n bigint,
  x double precision, ok boolean, meta jsonb, at timestamptz, seen timestamptz,
  since timestamptz, PRIMARY KEY (tenant, namespace, id),
  UNIQUE (tenant, namespace, name, n));
CREATE TABLE counted (tenant text NOT NULL, namespace text NOT NULL, seq bigserial, what text,
  PRIMARY KEY (tenant, namespace, seq));
CREATE TABLE shared (tenant text NOT NULL, namespace text NOT NULL, seen text, PRIMARY KEY (tenant, namespace));
`)}}

var (
	here  = scope.Scope{Tenant: "a", Namespace: "one"}
	there = scope.Scope{Tenant: "b", Namespace: "one"}
	when  = time.Date(2026, 12, 22, 8, 30, 0, 123456000, time.UTC)
)

// Run checks an adapter. open returns an empty schema with Migrations applied.
func Run(t *testing.T, open func(t *testing.T) db.DB) {
	for name, fn := range map[string]func(*testing.T, db.DB){"values": values, "filters": filters,
		"aggregates": aggregates, "changes": changes, "unique": unique, "scopes": scopes, "rollback": rollback,
		"nested": nested, "locks": locks, "times": times, "carried": carried, "broken": broken, "looks": looks,
		"exact":        exact,
		"locks within": locksWithin, "listed": lists, "within": within,
		"global": global, "unclean": unclean} {
		t.Run(name, func(t *testing.T) { fn(t, open(t)) })
	}
}

// in runs fn in a transaction of the first scope and fails the test on an error.
func in(t *testing.T, d db.DB, fn func(ctx context.Context, tx db.Tx) error) {
	t.Helper()
	if err := d.InTx(context.Background(), here, fn); err != nil {
		t.Fatal(err)
	}
}

// seed writes three things.
func seed(t *testing.T, d db.DB) {
	t.Helper()
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, things.Names(), []db.Row{
			{"id": "1", "name": "ant", "n": 3, "x": 1.5, "ok": true,
				"meta": map[string]any{"k": []any{"v"}}, "at": when},
			{"id": "2", "name": "bee", "n": 1, "x": 2, "ok": false, "meta": "text"},
			{"id": "3", "name": "ant", "n": 2}})
		return err
	})
}

// ids reads the ids a query finds.
func ids(t *testing.T, d db.DB, q db.Query) []string {
	t.Helper()
	var out []string
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, things, q)
		for _, r := range rows {
			out = append(out, r["id"].(string))
		}
		return err
	})
	return out
}

// values checks that each kind of column reads back as it should, and that a caller cannot change what is stored.
func values(t *testing.T, d db.DB) {
	seed(t, d)
	want := db.Row{"id": "1", "name": "ant", "n": int64(3), "x": 1.5, "ok": true,
		"meta": map[string]any{"k": []any{"v"}}, "at": when, "seen": nil, "since": nil}
	for range 2 {
		in(t, d, func(ctx context.Context, tx db.Tx) error {
			rows, err := tx.Select(ctx, things, db.Query{Where: expr.Eq("id", "1")})
			if err != nil {
				return err
			}
			if len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
				t.Fatalf("read %#v, want %#v", rows, want)
			}
			rows[0]["meta"].(map[string]any)["k"] = "changed"
			return nil
		})
	}
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, things, db.Query{Where: expr.Eq("id", "2"), Cols: []string{"meta", "x", "at"}})
		if err == nil && !reflect.DeepEqual(rows[0], db.Row{"meta": "text", "x": 2.0, "at": nil}) {
			t.Fatalf("read %#v", rows[0])
		}
		return err
	})
}

// filters checks every kind of filter, the order and the limit.
func filters(t *testing.T, d db.DB) {
	seed(t, d)
	asc := []expr.Order{expr.Asc("id")}
	for name, c := range map[string]struct {
		q    db.Query
		want []string
	}{
		"all":      {db.Query{Order: asc}, []string{"1", "2", "3"}},
		"equal":    {db.Query{Where: expr.Eq("name", "ant"), Order: asc}, []string{"1", "3"}},
		"unequal":  {db.Query{Where: expr.Ne("x", 2.0), Order: asc}, []string{"1"}},
		"range":    {db.Query{Where: expr.And(expr.Ge("n", 2), expr.Lt("n", 4)), Order: asc}, []string{"1", "3"}},
		"null":     {db.Query{Where: expr.IsNull("x")}, []string{"3"}},
		"not null": {db.Query{Where: expr.NotNull("meta"), Order: asc}, []string{"1", "2"}},
		"in":       {db.Query{Where: expr.In("id", "3", "1", "1"), Order: asc}, []string{"1", "3"}},
		"in none":  {db.Query{Where: expr.In[string]("id")}, nil},
		"or":       {db.Query{Where: expr.Or(expr.Eq("id", "2"), expr.Eq("n", 3)), Order: asc}, []string{"1", "2"}},
		"not":      {db.Query{Where: expr.Not(expr.Eq("name", "ant"))}, []string{"2"}},
		"not in":   {db.Query{Where: expr.Not(expr.In("x", 1.5, 2.0))}, []string{"3"}},
		"at":       {db.Query{Where: expr.Le("at", when)}, []string{"1"}},
		"before":   {db.Query{Where: expr.Lt("at", when)}, nil},
		"nulls":    {db.Query{Order: []expr.Order{expr.Asc("x")}}, []string{"3", "1", "2"}},
		"last":     {db.Query{Order: []expr.Order{expr.Desc("x")}, Limit: 2}, []string{"2", "1"}},
		"two keys": {db.Query{Order: []expr.Order{expr.Asc("name"), expr.Desc("n")}}, []string{"1", "3", "2"}},
	} {
		if got := ids(t, d, c.q); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Update(ctx, things, expr.Eq("id", "3"), db.Row{"meta": map[string]any{"doc": "d1"}})
		return err
	})
	if got := ids(t, d, db.Query{Where: expr.InField("meta", "doc", "d1", "d2")}); !slices.Equal(got, []string{"3"}) {
		t.Errorf("field: got %v", got)
	}
}

// lists checks the filters on a column with lists of texts by name.
func lists(t *testing.T, d db.DB) {
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, things.Names(), []db.Row{
			{"id": "1", "meta": map[string]any{"host.name": []any{"web-1"}, "size": []any{"9"}, "at": []any{
				"2026-12-03T10:00:00Z"}}},
			{"id": "2", "meta": map[string]any{"host.name": []any{"Web-2", "db'1"}, "size": []any{"12.50", "big"}}},
			{"id": "3", "meta": map[string]any{"size": []any{"-1e3"}, "at": []any{"2026-12-04", "soon"}}},
			{"id": "4", "meta": map[string]any{}}, {"id": "5"}})
		return err
	})
	for name, c := range map[string]struct {
		name string
		test expr.Test
		vals []string
		want []string
	}{
		"has":           {"size", expr.Has, nil, []string{"1", "2", "3"}},
		"has something": {"", expr.Has, nil, []string{"1", "2", "3"}},
		"is":            {"host.name", expr.Is, []string{"web-1", "db'1"}, []string{"1", "2"}},
		"is not alike":  {"host.name", expr.Is, []string{"web-2"}, nil},
		"is anywhere":   {"", expr.Is, []string{"big"}, []string{"2"}},
		"is nothing":    {"size", expr.Is, nil, nil},
		"contains":      {"host.name", expr.Contains, []string{"WEB"}, []string{"1", "2"}},
		"in any":        {"", expr.Contains, []string{"2026-12"}, []string{"1", "3"}},
		"from number":   {"size", expr.From, []string{"9.0"}, []string{"1", "2"}},
		"up to number":  {"size", expr.UpTo, []string{"9"}, []string{"1", "3"}},
		"from day":      {"at", expr.From, []string{"2026-12-04"}, []string{"3"}},
		"up to day":     {"at", expr.UpTo, []string{"2026-12-03"}, []string{"1"}},
		"no order":      {"size", expr.From, []string{"small"}, nil},
	} {
		got := ids(t, d, db.Query{Where: expr.Listed{Col: "meta", Name: c.name, Test: c.test, Vals: c.vals},
			Order: []expr.Order{expr.Asc("id")}})
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	not := expr.Not(expr.Listed{Col: "meta", Name: "size", Test: expr.Has})
	if got := ids(t, d, db.Query{Where: not, Order: []expr.Order{expr.Asc("id")}}); !slices.Equal(got,
		[]string{"4", "5"}) {
		t.Errorf("not listed: got %v", got)
	}
}

// within checks the filters that one item of a list has to pass as a whole.
func within(t *testing.T, d db.DB) {
	line := func(sku, price string) any { return map[string]any{"sku": []any{sku}, "price": []any{price}} }
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, things.Names(), []db.Row{
			{"id": "1", "meta": map[string]any{"lines[]": []any{line("a", "9"), line("b", "20")}}},
			{"id": "2", "meta": map[string]any{"lines[]": []any{line("a", "20"), map[string]any{"sku": []any{"b"}}}}},
			{"id": "3", "meta": map[string]any{}}, {"id": "4"}})
		return err
	})
	sku := func(v string) expr.Expr {
		return expr.Listed{Col: expr.Item, Name: "sku", Test: expr.Is, Vals: []string{v}}
	}
	from := expr.Listed{Col: expr.Item, Name: "price", Test: expr.From, Vals: []string{"15"}}
	none := expr.Not(expr.Listed{Col: expr.Item, Name: "price", Test: expr.Has})
	for name, c := range map[string]struct {
		where expr.Expr
		want  []string
	}{
		"both in one": {expr.And(sku("a"), from), []string{"2"}},
		"one without": {expr.And(sku("b"), none), []string{"2"}},
		"either":      {expr.Or(sku("a"), from), []string{"1", "2"}},
		"nowhere":     {expr.And(sku("a"), sku("b")), nil},
	} {
		got := ids(t, d, db.Query{Where: expr.Within{Col: "meta", Name: "lines[]", Where: c.where},
			Order: []expr.Order{expr.Asc("id")}})
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

// aggregates checks counts, extremes and sums, with and without groups and rows.
func aggregates(t *testing.T, d db.DB) {
	aggs := []db.Agg{{Fn: "count"}, {Fn: "count", Col: "x"}, {Fn: "max", Col: "n"}, {Fn: "min", Col: "name"},
		{Fn: "sum", Col: "n"}, {Fn: "sum", Col: "x"}}
	check := func(want []db.Group, by ...string) {
		t.Helper()
		in(t, d, func(ctx context.Context, tx db.Tx) error {
			got, err := tx.Aggregate(ctx, things, nil, by, aggs...)
			slices.SortFunc(got, func(a, b db.Group) int { return int(b.Aggs[0].(int64) - a.Aggs[0].(int64)) })
			if err == nil && !reflect.DeepEqual(got, want) {
				t.Errorf("got %#v, want %#v", got, want)
			}
			return err
		})
	}
	ends := func(want ...any) {
		t.Helper()
		in(t, d, func(ctx context.Context, tx db.Tx) error {
			got, err := tx.Aggregate(ctx, things, nil, nil, db.Agg{Fn: "max", Col: "n"}, db.Agg{Fn: "min", Col: "x"},
				db.Agg{Fn: "max", Col: "x"})
			if err == nil && !reflect.DeepEqual(got, []db.Group{{Aggs: want}}) {
				t.Errorf("ends: got %#v, want %#v", got, want)
			}
			return err
		})
	}
	ends(nil, nil, nil)
	check([]db.Group{{Aggs: []any{int64(0), int64(0), nil, nil, int64(0), 0.0}}})
	seed(t, d)
	ends(int64(3), 1.5, 2.0)
	check([]db.Group{{Aggs: []any{int64(3), int64(2), int64(3), "ant", int64(6), 3.5}}})
	check([]db.Group{{Keys: []any{"ant"}, Aggs: []any{int64(2), int64(1), int64(3), "ant", int64(5), 1.5}},
		{Keys: []any{"bee"}, Aggs: []any{int64(1), int64(1), int64(1), "bee", int64(1), 2.0}}}, "name")
}

// changes checks updates, deletes and the numbers a serial table gives.
func changes(t *testing.T, d db.DB) {
	seed(t, d)
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Update(ctx, things, expr.Eq("name", "bee"), db.Row{"name": "cat", "x": nil})
		if err != nil || len(rows) != 1 || rows[0]["name"] != "cat" || rows[0]["x"] != nil || rows[0]["n"] != int64(1) {
			t.Errorf("update gave %v %v", rows, err)
		}
		if n, err := tx.Set(ctx, things, expr.Eq("name", "ant"), db.Row{"ok": true}); err != nil || n != 2 {
			t.Errorf("set changed %d rows, %v", n, err)
		}
		gone, err := tx.Delete(ctx, things, expr.Eq("name", "cat"))
		if err != nil || !slices.Equal(gone, []string{"2"}) {
			t.Errorf("deleted %v, %v", gone, err)
		}
		a, err := tx.Insert(ctx, counted, []string{"what"}, []db.Row{{"what": "x"}, {"what": "y"}})
		if err != nil {
			return err
		}
		if a[0]["seq"].(int64) >= a[1]["seq"].(int64) {
			t.Errorf("serial numbers %v do not rise", a)
		}
		return nil
	})
	if got := ids(t, d, db.Query{Where: expr.Eq("name", "bee")}); len(got) != 0 {
		t.Errorf("the old name still finds %v", got)
	}
}

// unique checks that a key and a unique set hold, that a row without a value never clashes and that InsertNew skips.
func unique(t *testing.T, d db.DB) {
	seed(t, d)
	add := func(r db.Row) error {
		return d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Insert(ctx, things, []string{"id", "name", "n"}, []db.Row{r})
			return err
		})
	}
	if err := add(db.Row{"id": "1"}); !errors.Is(err, db.ErrDuplicate) {
		t.Errorf("a taken key gave %v", err)
	}
	if err := add(db.Row{"id": "4", "name": "bee", "n": 1}); !errors.Is(err, db.ErrDuplicate) {
		t.Errorf("a taken pair gave %v", err)
	}
	for _, id := range []string{"5", "6"} {
		if err := add(db.Row{"id": id, "name": "bee"}); err != nil {
			t.Errorf("a pair without a number clashed: %v", err)
		}
	}
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		n, err := tx.InsertNew(ctx, things, []string{"id"}, []db.Row{{"id": "1"}, {"id": "7"}, {"id": "7"}})
		if n != 1 {
			t.Errorf("InsertNew wrote %d rows, want 1", n)
		}
		return err
	})
}

// scopes checks that a scope sees its own rows only, except in a global table.
func scopes(t *testing.T, d db.DB) {
	seed(t, d)
	err := d.InTx(context.Background(), there, func(ctx context.Context, tx db.Tx) error {
		if rows, err := tx.Select(ctx, things, db.Query{}); err != nil || len(rows) != 0 {
			t.Errorf("the other scope sees %v, %v", rows, err)
		}
		if n, err := tx.Set(ctx, things, nil, db.Row{"name": "stolen"}); err != nil || n != 0 {
			t.Errorf("the other scope changed %d rows, %v", n, err)
		}
		_, err := tx.InsertNew(ctx, shared, []string{"seen"}, []db.Row{{"seen": "b"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		for range 2 {
			if _, err := tx.InsertNew(ctx, shared, []string{"seen"}, []db.Row{{"seen": "a"}}); err != nil {
				return err
			}
		}
		rows, err := tx.Select(ctx, shared, db.Query{Order: []expr.Order{expr.Asc("tenant")}})
		if err == nil && (len(rows) != 2 || rows[0]["tenant"] != "a" || rows[1]["seen"] != "b") {
			t.Errorf("global rows %v", rows)
		}
		return err
	})
}

// global checks that a row of a table read across scopes can be deleted, and is named by its namespace.
func global(t *testing.T, d db.DB) {
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		if _, err := tx.InsertNew(ctx, shared, []string{"seen"}, []db.Row{{"seen": "a"}}); err != nil {
			return err
		}
		gone, err := tx.Delete(ctx, shared, expr.Eq("tenant", here.Tenant))
		if err == nil && (len(gone) != 1 || gone[0] != here.Namespace) {
			t.Errorf("deleted %v of the global rows", gone)
		}
		return err
	})
}

// carried checks that rows copied from another scope with their numbers keep them, and that new ones come after.
func carried(t *testing.T, d db.DB) {
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, counted, []string{"what"}, []db.Row{{"what": "a"}, {"what": "b"}, {"what": "c"}})
		return err
	})
	var rows []db.Row
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, counted, db.Query{Order: []expr.Order{expr.Asc("seq")}})
		return err
	})
	err := d.InTx(context.Background(), there, func(ctx context.Context, tx db.Tx) error {
		if n, err := tx.InsertNew(ctx, counted, counted.Names(), rows); err != nil || n != len(rows) {
			t.Errorf("copied %d of %d rows, %v", n, len(rows), err)
		}
		got, err := tx.Insert(ctx, counted, []string{"what"}, []db.Row{{"what": "d"}})
		if err == nil && got[0]["seq"].(int64) <= rows[len(rows)-1]["seq"].(int64) {
			t.Errorf("a new row is numbered %v, before the copied %v", got[0]["seq"], rows[len(rows)-1]["seq"])
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// rollback checks that a transaction that fails leaves nothing behind.
func rollback(t *testing.T, d db.DB) {
	seed(t, d)
	boom := errors.New("boom")
	err := d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
		if _, err := tx.Delete(ctx, things, expr.Eq("id", "1")); err != nil {
			return err
		}
		if _, err := tx.Set(ctx, things, expr.Eq("id", "2"), db.Row{"name": "x"}); err != nil {
			return err
		}
		if _, err := tx.Insert(ctx, things, []string{"id"}, []db.Row{{"id": "9"}}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if got := ids(t, d, db.Query{Order: []expr.Order{expr.Asc("id")}}); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Errorf("after a rollback there are %v", got)
	}
	if got := ids(t, d, db.Query{Where: expr.Eq("name", "bee")}); !slices.Equal(got, []string{"2"}) {
		t.Errorf("the undone name finds %v", got)
	}
}

// nested checks that a transaction inside another joins it, and sees and undoes its writes with it.
func nested(t *testing.T, d db.DB) {
	boom := errors.New("boom")
	err := d.InTx(context.Background(), here, func(ctx context.Context, _ db.Tx) error {
		inner := d.InTx(ctx, here, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Insert(ctx, things, []string{"id"}, []db.Row{{"id": "1"}})
			return err
		})
		if inner != nil {
			return inner
		}
		return d.InTx(ctx, here, func(ctx context.Context, tx db.Tx) error {
			if rows, err := tx.Select(ctx, things, db.Query{}); err != nil || len(rows) != 1 {
				t.Errorf("a joined transaction sees %v, %v", rows, err)
			}
			return boom
		})
	})
	if !errors.Is(err, boom) || len(ids(t, d, db.Query{})) != 0 {
		t.Errorf("the outer transaction did not undo the inner one (%v)", err)
	}
}

// broken checks that a transaction is over once a write broke a key, even when its caller goes on, and that it cannot
// turn to another scope.
func broken(t *testing.T, d db.DB) {
	seed(t, d)
	err := d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
		if _, err := tx.Insert(ctx, things, []string{"id"}, []db.Row{{"id": "8"}, {"id": "1"}}); err == nil {
			t.Error("a taken key was written")
		}
		if _, err := tx.Select(ctx, things, db.Query{}); err == nil {
			t.Error("a broken transaction still reads")
		}
		return nil
	})
	if err == nil || len(ids(t, d, db.Query{Where: expr.Eq("id", "8")})) != 0 {
		t.Errorf("a broken transaction was committed (%v)", err)
	}
	err = d.InTx(context.Background(), here, func(ctx context.Context, _ db.Tx) error {
		return d.InTx(ctx, there, func(context.Context, db.Tx) error { return nil })
	})
	if !errors.Is(err, db.ErrOtherScope) {
		t.Errorf("a transaction inside one of another scope gave %v", err)
	}
}

// looks checks that a transaction can read another scope when its context says so, cannot write there, and goes on in
// its own scope with all that it wrote.
func looks(t *testing.T, d db.DB) {
	seed(t, d)
	put := func(ctx context.Context, tx db.Tx, id string) error {
		_, err := tx.Insert(ctx, things, []string{"id", "name"}, []db.Row{{"id": id, "name": id}})
		return err
	}
	if err := d.InTx(context.Background(), there, func(ctx context.Context, tx db.Tx) error {
		return put(ctx, tx, "far")
	}); err != nil {
		t.Fatal(err)
	}
	far := db.Query{Where: expr.Eq("id", "far")}
	err := d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
		if err := put(ctx, tx, "before"); err != nil {
			return err
		}
		if err := d.InTx(db.Looking(ctx), there, func(ctx context.Context, tx db.Tx) error {
			rows, err := tx.Select(ctx, things, db.Query{})
			if err == nil && (len(rows) != 1 || rows[0]["id"] != "far") {
				t.Errorf("the other scope shows %v", rows)
			}
			return err
		}); err != nil {
			return err
		}
		if err := d.InTx(db.Looking(ctx), there, func(ctx context.Context, tx db.Tx) error {
			return put(ctx, tx, "never")
		}); err == nil {
			t.Error("a look wrote to the other scope")
		}
		if rows, err := tx.Select(ctx, things, far); err != nil || len(rows) != 0 {
			t.Errorf("after the look the transaction reads %v %v", rows, err)
		}
		return put(ctx, tx, "after")
	})
	if got := ids(t, d, db.Query{Where: expr.In("id", "before", "after", "never")}); err != nil || len(got) != 2 {
		t.Errorf("the transaction kept %v (%v)", got, err)
	}
}

// exact checks numbers a float cannot tell apart, and times finer than a microsecond.
func exact(t *testing.T, d db.DB) {
	const big = int64(1) << 53
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, []string{"id", "n", "at"}, []db.Row{{"id": "1", "n": big, "at": when},
			{"id": "2", "n": big + 1, "at": when.Add(700 * time.Nanosecond)}})
		return err
	})
	if got := ids(t, d, db.Query{Where: expr.Eq("n", big+1)}); !slices.Equal(got, []string{"2"}) {
		t.Errorf("a large number finds %v", got)
	}
	if got := ids(t, d, db.Query{Where: expr.Eq("at", when)}); len(got) != 2 {
		t.Errorf("the microsecond finds %v", got)
	}
}

// unclean checks that a text that no database can hold is stored without what is wrong with it, in columns and in JSON.
func unclean(t *testing.T, d db.DB) {
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Insert(ctx, things, []string{"id", "name", "meta"}, []db.Row{{"id": "1", "name": "a\x00b\xff",
			"meta": map[string]any{"k\x00": []any{"c\x00d", `\u0000`}}}})
		if err != nil {
			return err
		}
		want := map[string]any{"k": []any{"cd", `\u0000`}}
		if rows[0]["name"] != "ab\uFFFD" || !reflect.DeepEqual(rows[0]["meta"], want) {
			t.Errorf("stored %q and %q", rows[0]["name"], rows[0]["meta"])
		}
		got, err := tx.Update(ctx, things, expr.Eq("name", "a\x00b\xff"), db.Row{"name": "\x00c"})
		if err == nil && (len(got) != 1 || got[0]["name"] != "c") {
			t.Errorf("updated %v", got)
		}
		return err
	})
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		row := db.Row{"id": "2", "meta": map[string]any{"k": "v"}}
		_, err := tx.Insert(ctx, things, []string{"id", "meta"}, []db.Row{row})
		return err
	})
	for want, where := range map[string]expr.Expr{"1": expr.In("name", "x", "\x00c"),
		"2": expr.InField("meta", "k", "v\x00")} {
		if got := ids(t, d, db.Query{Where: where}); !slices.Equal(got, []string{want}) {
			t.Errorf("a list with a NUL found %v, want %s", got, want)
		}
	}
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Select(ctx, things, db.Query{Where: expr.In("name", "c\xff")})
		return err
	})
}

// locks checks that an exclusive lock keeps read-then-write steps apart.
func locks(t *testing.T, d db.DB) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
				if err := tx.Lock(ctx, "count", false); err != nil {
					return err
				}
				got, err := tx.Aggregate(ctx, things, nil, nil, db.Agg{Fn: "count"})
				if err != nil {
					return err
				}
				id := expr.Format(got[0].Aggs[0])
				_, err = tx.Insert(ctx, things, []string{"id"}, []db.Row{{"id": id}})
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := ids(t, d, db.Query{}); len(got) != 8 {
		t.Errorf("%d rows, want 8", len(got))
	}
}

// locksWithin checks that a lock somebody holds is given up after the wait, that the transaction then goes on, and that
// the lock is there once it is free.
func locksWithin(t *testing.T, d db.DB) {
	held, free, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
			err := tx.Lock(ctx, "busy", true)
			close(held)
			<-free
			return err
		})
	}()
	<-held
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		if ok, err := tx.LockWithin(ctx, "busy", 20*time.Millisecond); ok || err != nil {
			t.Errorf("a held lock was taken: %v, %v", ok, err)
		}
		close(free)
		if err := <-ended; err != nil {
			return err
		}
		for range 2 {
			if ok, err := tx.LockWithin(ctx, "busy", time.Minute); !ok || err != nil {
				t.Errorf("a free lock was not taken: %v, %v", ok, err)
			}
		}
		_, err := tx.Insert(ctx, things, []string{"id"}, []db.Row{{"id": "after"}})
		return err
	})
	if got := ids(t, d, db.Query{}); !slices.Equal(got, []string{"after"}) {
		t.Errorf("the transaction that waited left %v", got)
	}
}

// times checks that times travel as text in one form, to the microsecond, and compare as times.
func times(t *testing.T, d db.DB) {
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, []string{"id", "seen", "since"}, []db.Row{
			{"id": "1", "seen": "2026-05-01T10:00:00.000001+00:00", "since": "2026-05-01"},
			{"id": "2", "seen": "2026-05-01T12:00:00.000002+02:00", "since": "2026-05-01T00:00:00Z"},
			{"id": "3", "seen": "2026-05-01", "since": "2026-05-01T08:00:00.5Z"},
			{"id": "4", "seen": ""}})
		return err
	})
	in(t, d, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, things, db.Query{Order: []expr.Order{expr.Asc("id")}})
		if err != nil {
			return err
		}
		for i, want := range [][2]any{{"2026-05-01T10:00:00.000001+00:00", "2026-05-01"},
			{"2026-05-01T10:00:00.000002+00:00", "2026-05-01"},
			{"2026-05-01T00:00:00.000000+00:00", "2026-05-01T08:00:00.500000+00:00"}, {nil, nil}} {
			if rows[i]["seen"] != want[0] || rows[i]["since"] != want[1] {
				t.Errorf("row %d holds %v and %v, want %v", i, rows[i]["seen"], rows[i]["since"], want)
			}
		}
		got, err := tx.Aggregate(ctx, things, nil, nil, db.Agg{Fn: "max", Col: "seen"}, db.Agg{Fn: "max", Col: "since"})
		if err == nil && (got[0].Aggs[0] != "2026-05-01T10:00:00.000002+00:00" ||
			got[0].Aggs[1] != "2026-05-01T08:00:00.500000+00:00") {
			t.Errorf("latest %v", got[0].Aggs)
		}
		return err
	})
	for name, c := range map[string]struct {
		where expr.Expr
		want  []string
	}{
		"up to a date":     {expr.Le("since", "2026-05-01"), []string{"1", "2"}},
		"after a midnight": {expr.Gt("since", "2026-05-01T00:00:00+00:00"), []string{"3"}},
		"from a date":      {expr.Ge("seen", "2026-05-01"), []string{"1", "2", "3"}},
		"after nothing":    {expr.Gt("seen", ""), []string{"1", "2", "3"}},
		"one of":           {expr.In("seen", "2026-05-01T13:00:00.000002+03:00", ""), []string{"2"}},
		"another zone":     {expr.Eq("seen", "2026-05-01T13:00:00.000002+03:00"), []string{"2"}},
	} {
		if got := ids(t, d, db.Query{Where: c.where, Order: []expr.Order{expr.Asc("id")}}); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	err := d.InTx(context.Background(), here, func(ctx context.Context, tx db.Tx) error {
		_, err := tx.Insert(ctx, things, []string{"id", "seen"}, []db.Row{{"id": "5", "seen": "soon"}})
		return err
	})
	if err == nil {
		t.Error("a time that is none was stored")
	}
}

// Jobstest gives tests a work queue: in memory by default, and in a Postgres schema of its own when
// ARGUS_TEST_DATABASE_URL is set.

// Jobs opens an empty queue.
func Jobs(t testing.TB) jobs.Store {
	t.Helper()
	if os.Getenv("ARGUS_TEST_DATABASE_URL") == "" {
		return jobs.NewMemory()
	}
	return jobs.OfPostgres(Postgres(t, jobs.Migrations()))
}
