// Narrow reads of the past. A read that asks for a few rows by their key, or by a column that the version log is
// indexed on, reads the versions of those rows only. Rebuilding a whole table would take seconds for each new point
// once a namespace holds a hundred thousand documents.

package store

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// narrow turns a filter of a table into one on its versions that keeps at least the same rows. ok is false when nothing
// in the filter leads to an index. keyed tells that it goes by the key alone.
func (t *Table) narrow(where expr.Expr) (out expr.Expr, keyed, ok bool) {
	switch x := where.(type) {
	case expr.Cmp:
		if x.Op == "=" {
			return t.narrowTo(x.Col, []any{x.Val})
		}
	case expr.OneOf:
		if x.Field == "" {
			return t.narrowTo(x.Col, x.Vals)
		}
	case expr.Junction:
		if x.Any {
			return t.narrowAny(x.Items)
		}
		for _, e := range x.Items {
			if got, k, found := t.narrow(e); found && (!ok || k && !keyed) {
				out, keyed, ok = got, k, true
			}
		}
	}
	return out, keyed, ok
}

// narrowAny is narrow for parts of which one has to hold: every part has to lead to an index.
func (t *Table) narrowAny(parts []expr.Expr) (expr.Expr, bool, bool) {
	keyed, all := true, make([]expr.Expr, len(parts))
	for i, e := range parts {
		got, k, ok := t.narrow(e)
		if !ok {
			return nil, false, false
		}
		all[i], keyed = got, keyed && k
	}
	return expr.Or(all...), keyed, len(all) > 0
}

// narrowTo is narrow for a column that has one of some values.
func (t *Table) narrowTo(col string, vals []any) (expr.Expr, bool, bool) {
	texts := make([]string, len(vals))
	for i, v := range vals {
		s, ok := v.(string)
		if !ok {
			return nil, false, false
		}
		texts[i] = s
	}
	switch {
	case col == t.KeyCol():
		return expr.In("id", texts...), true, true
	case slices.Contains(t.Past, col):
		return expr.InField("data", col, texts...), false, true
	}
	return nil, false, false
}

// narrowed reads the rows of a table at a point that a filter on versions selects. A thing without a time of its own
// may have several slices, of which one is shown, so all slices of the things that match are read before one is picked.
func (s *Store) narrowed(ctx context.Context, p bitemporal.Point, t *Table, only expr.Expr, keyed bool) ([]Row,
	error) {
	if !keyed && (!t.World || p.ValidAt == "") {
		vs, err := s.liveRows(ctx, Versions, Query{Cols: []string{"id"},
			Where: expr.And(expr.Eq("kind", t.Name), txClause(p.TxAt), only)})
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(vs))
		for i, v := range vs {
			ids[i] = Str(v, "id")
		}
		slices.Sort(ids)
		only = expr.In("id", slices.Compact(ids)...)
	}
	return s.loadSnapshot(ctx, p, t, only)
}
