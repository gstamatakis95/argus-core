// Tests of narrow reads of the past: they give what filtering the whole snapshot gives.

package store_test

import (
	"reflect"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
