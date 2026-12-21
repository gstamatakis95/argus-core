// Reads. Without a view they hit the live tables; under a view they are answered from a snapshot of the version
// log at the viewed point, evaluated in memory with the same filters.

package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
)

// Rows returns the rows of a table that match a query.
func (s *Store) Rows(ctx context.Context, t *Table, q Query) ([]Row, error) {
	if p := ViewOf(ctx); p != nil {
		all, err := s.snapshot(ctx, *p, t)
		if err != nil {
			return nil, err
		}
		return applyQuery(all, q), nil
	}
	return s.liveRows(ctx, t, q)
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
	var args []any
	sql := fmt.Sprintf("SELECT count(*) FROM %s WHERE %s", expr.Quote(t.Name), s.scoped(where).SQL(&args))
	var n int64
	err := s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, sql, args...).Scan(&n) })
	return int(n), err
}

// Agg is one aggregate: min, max or count of a column (count with no column counts rows).
type Agg struct {
	Fn  string
	Col string
}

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
		out[i] = aggregate(rows, a)
	}
	return out, nil
}

// liveAggregate computes aggregates in SQL.
func (s *Store) liveAggregate(ctx context.Context, t *Table, where expr.Expr, aggs []Agg) ([]any, error) {
	parts := make([]string, len(aggs))
	for i, a := range aggs {
		col := "*"
		if a.Col != "" {
			col = expr.Quote(a.Col)
		}
		parts[i] = fmt.Sprintf("%s(%s) AS a%d", aggFn(a.Fn), col, i)
	}
	var args []any
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(parts, ", "), expr.Quote(t.Name),
		s.scoped(where).SQL(&args))
	var out []any
	err := s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		got, err := collect(rows)
		if err != nil || len(got) == 0 {
			return err
		}
		for i := range aggs {
			out = append(out, got[0][fmt.Sprintf("a%d", i)])
		}
		return nil
	})
	return out, err
}

// aggFn maps an aggregate name to its SQL function; anything unknown counts.
func aggFn(fn string) string {
	switch fn {
	case "min", "max":
		return fn
	}
	return "count"
}

// aggregate computes one aggregate in memory.
func aggregate(rows []Row, a Agg) any {
	if a.Fn == "count" {
		n := int64(0)
		for _, r := range rows {
			if a.Col == "" || r[a.Col] != nil {
				n++
			}
		}
		return n
	}
	var best any
	for _, r := range rows {
		v := r[a.Col]
		if v == nil {
			continue
		}
		d, ok := expr.Compare(v, best)
		if best == nil || (ok && ((a.Fn == "max" && d > 0) || (a.Fn == "min" && d < 0))) {
			best = v
		}
	}
	return best
}

// Group is one distinct combination of key values and how many rows have it.
type Group struct {
	Keys []any
	N    int64
}

// GroupBy counts the matching rows per distinct combination of key columns, in key order.
func (s *Store) GroupBy(ctx context.Context, t *Table, where expr.Expr, keys ...string) ([]Group, error) {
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
