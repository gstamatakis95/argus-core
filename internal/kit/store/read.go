// Reads. Without a view they hit the live tables. Under a view they are answered from a snapshot of the version
// log at the viewed point, evaluated in memory with the same filters. A table without versions has no past: a view
// shows its rows as they are, those made by the viewed time.

package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// Rows returns the rows of a table that match a query.
func (s *Store) Rows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	p := ViewOf(ctx)
	if p != nil && !t.Versioned() {
		if p.TxAt != "" && t.Has("created_at") {
			q.Where = expr.And(q.Where, expr.Le("created_at", p.TxAt))
		}
		return s.liveRows(ctx, t, q)
	}
	if p != nil {
		all, err := s.past(ctx, *p, t, q.Where)
		if err != nil {
			return nil, err
		}
		return applyQuery(all, q), nil
	}
	return s.liveRows(ctx, t, q)
}

// past returns the rows of a versioned table at a point, or fewer when the filter leads to those that can match.
func (s *Store) past(ctx context.Context, p bitemporal.Point, t *Table, where expr.Expr) ([]Row, error) {
	if only, keyed, ok := t.narrow(where); ok {
		return s.narrowed(ctx, p, t, only, keyed)
	}
	return s.snapshot(ctx, p, t)
}

// RawRows returns rows of the live table whatever point the context looks at.
func (s *Store) RawRows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	return s.liveRows(ctx, t, q)
}

// applyQuery filters, sorts, limits and projects rows in memory.
func applyQuery(all []Row, q Query) []Row {
	rows := expr.Filter(all, q.Where)
	out := make([]Row, len(rows))
	for i, r := range rows {
		out[i] = Copy(r)
	}
	expr.Sort(out, q.Order)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if len(q.Cols) > 0 {
		for i, r := range out {
			p := make(Row, len(q.Cols))
			for _, c := range q.Cols {
				p[c] = r[c]
			}
			out[i] = p
		}
	}
	return out
}

// Get returns the row with a key, or nil.
func (s *Store) Get(ctx context.Context, t *Table, key string) (Row, error) {
	rows, err := s.Rows(ctx, t, Query{Where: expr.Eq(t.KeyCol(), key), Limit: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Count returns how many rows match a filter.
func (s *Store) Count(ctx context.Context, t *Table, where expr.Expr) (int, error) {
	if ViewOf(ctx) != nil {
		rows, err := s.Rows(ctx, t, Query{Where: where})
		return len(rows), err
	}
	got, err := s.liveAggregate(ctx, t, where, []Agg{{Fn: "count"}})
	if err != nil {
		return 0, err
	}
	return int(got[0].(int64)), nil
}

// Agg is one aggregate: min, max, sum or count of a column (count with no column counts rows).
type Agg = db.Agg

// Aggregate computes aggregates over the matching rows.
func (s *Store) Aggregate(ctx context.Context, t *Table, where expr.Expr, aggs ...Agg) ([]any, error) {
	if ViewOf(ctx) == nil {
		return s.liveAggregate(ctx, t, where, aggs)
	}
	rows, err := s.Rows(ctx, t, Query{Where: where})
	if err != nil {
		return nil, err
	}
	out := make([]any, len(aggs))
	for i, a := range aggs {
		out[i] = db.Aggregate(t.Spec(), rows, a)
	}
	return out, nil
}

// liveAggregate computes aggregates in the database.
func (s *Store) liveAggregate(ctx context.Context, t *Table, where expr.Expr, aggs []Agg) ([]any, error) {
	var out []any
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, t.Spec(), where, nil, aggs...)
		if err == nil {
			out = got[0].Aggs
		}
		return err
	})
	return out, err
}

// Group is one distinct combination of key values and how many rows have it.
type Group struct {
	Keys []any
	N    int64
}

// GroupBy counts the matching rows per distinct combination of key columns, in key order. The database counts, but
// for a view of the past.
func (s *Store) GroupBy(ctx context.Context, t *Table, where expr.Expr, keys ...string) ([]Group, error) {
	if ViewOf(ctx) == nil {
		return s.liveGroups(ctx, t, where, keys)
	}
	rows, err := s.Rows(ctx, t, Query{Where: where, Cols: keys})
	if err != nil {
		return nil, err
	}
	idx := map[string]*Group{}
	var order []string
	for _, r := range rows {
		vals := make([]any, len(keys))
		parts := make([]string, len(keys))
		for i, k := range keys {
			vals[i] = r[k]
			parts[i] = fmt.Sprintf("%T:%v", r[k], r[k])
		}
		id := strings.Join(parts, "\x00")
		if g, ok := idx[id]; ok {
			g.N++
			continue
		}
		idx[id] = &Group{Keys: vals, N: 1}
		order = append(order, id)
	}
	out := make([]Group, len(order))
	for i, id := range order {
		out[i] = *idx[id]
	}
	sort.SliceStable(out, func(i, j int) bool { return lessKeys(out[i].Keys, out[j].Keys) })
	return out, nil
}

// liveGroups is GroupBy in the database.
func (s *Store) liveGroups(ctx context.Context, t *Table, where expr.Expr, keys []string) ([]Group, error) {
	var out []Group
	err := s.tx(ctx, func(ctx context.Context, tx db.Tx) error {
		got, err := tx.Aggregate(ctx, t.Spec(), where, keys, Agg{Fn: "count"})
		out = make([]Group, len(got))
		for i, g := range got {
			n, _ := g.Aggs[0].(int64)
			out[i] = Group{Keys: g.Keys, N: n}
		}
		return err
	})
	sort.SliceStable(out, func(i, j int) bool { return lessKeys(out[i].Keys, out[j].Keys) })
	return out, err
}

// lessKeys orders key tuples, nil first.
func lessKeys(a, b []any) bool {
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		if d, ok := expr.Compare(a[i], b[i]); ok && d != 0 {
			return d < 0
		}
		if a[i] == nil || b[i] == nil {
			return a[i] == nil
		}
	}
	return false
}

// Distinct returns the distinct values of a column among the matching rows.
func (s *Store) Distinct(ctx context.Context, t *Table, where expr.Expr, col string) (map[any]bool, error) {
	groups, err := s.GroupBy(ctx, t, where, col)
	if err != nil {
		return nil, err
	}
	out := map[any]bool{}
	for _, g := range groups {
		out[g.Keys[0]] = true
	}
	return out, nil
}
