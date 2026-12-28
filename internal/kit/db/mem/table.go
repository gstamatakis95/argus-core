// The rows of one table in one scope: a list in the order they were written, with hash indexes on the key and on
// the columns the table is looked up by. A stored row is never changed in place, only replaced, so undoing a write
// puts the earlier row back.

package mem

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// table is the rows of one table in one scope.
type table struct {
	rows   []db.Row
	index  map[string]map[any][]int
	unique [][]string
	taken  []map[string]int
	serial int64
}

// newTable makes an empty table with the indexes its description asks for.
func newTable(t *db.Table) *table {
	out := &table{index: map[string]map[any][]int{}}
	for _, c := range append([]string{t.Key}, t.Index...) {
		if c != "" {
			out.index[c] = map[any][]int{}
		}
	}
	if t.Key != "" {
		out.unique = append(out.unique, []string{t.Key})
	}
	if t.Global {
		out.unique = append(out.unique, []string{"tenant", "namespace"})
	}
	out.unique = append(out.unique, t.Unique...)
	for range out.unique {
		out.taken = append(out.taken, map[string]int{})
	}
	return out
}

// uniqueKey is a row's value of a unique set, empty when one of its columns has none (as in SQL, such rows never
// clash).
func uniqueKey(cols []string, r db.Row) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if r[c] == nil {
			return ""
		}
		parts[i] = fmt.Sprintf("%T:%v", r[c], r[c])
	}
	return strings.Join(parts, "\x00")
}

// clash returns the unique set a row would break at a position, or nil.
func (t *table) clash(r db.Row, at int) []string {
	for i, cols := range t.unique {
		if k := uniqueKey(cols, r); k != "" {
			if pos, ok := t.taken[i][k]; ok && pos != at {
				return cols
			}
		}
	}
	return nil
}

// put stores a row at a position (nil removes the one there) and keeps the indexes. Entries of an index that no
// longer match are left behind, since every read checks the filter again.
func (t *table) put(at int, r db.Row) {
	old := t.rows[at]
	for i, cols := range t.unique {
		if old != nil {
			if k := uniqueKey(cols, old); k != "" && t.taken[i][k] == at {
				delete(t.taken[i], k)
			}
		}
		if r != nil {
			if k := uniqueKey(cols, r); k != "" {
				t.taken[i][k] = at
			}
		}
	}
	t.rows[at] = r
	if r == nil {
		return
	}
	for c, ix := range t.index {
		if k, ok := hashable(r[c]); ok && (old == nil || old[c] != r[c]) {
			ix[k] = append(ix[k], at)
		}
	}
}

// hashable is a value as an index key. Whole numbers share one form, so a filter finds them whatever their type.
func hashable(v any) (any, bool) {
	switch x := v.(type) {
	case string, bool:
		return x, true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	}
	return nil, false
}

// match returns the positions of the rows a filter keeps, in the order they were written.
func (t *table) match(where expr.Expr) []int {
	var out []int
	at, found := t.lookup(where)
	where = expr.Fast(where)
	if found {
		slices.Sort(at)
		for _, i := range slices.Compact(at) {
			if r := t.rows[i]; r != nil && where.Match(r) {
				out = append(out, i)
			}
		}
		return out
	}
	for i, r := range t.rows {
		if r != nil && (where == nil || where.Match(r)) {
			out = append(out, i)
		}
	}
	return out
}

// lookup finds candidate positions through an index, from a part of the filter that every kept row must meet. It
// picks the part with the fewest candidates.
func (t *table) lookup(where expr.Expr) ([]int, bool) {
	switch x := where.(type) {
	case expr.Cmp:
		if x.Op == "=" {
			return t.posting(x.Col, []any{x.Val})
		}
	case expr.OneOf:
		if x.Field == "" {
			return t.posting(x.Col, x.Vals)
		}
	case expr.Junction:
		if x.Any {
			return nil, false
		}
		var best []int
		found := false
		for _, e := range x.Items {
			if at, ok := t.lookup(e); ok && (!found || len(at) < len(best)) {
				best, found = at, true
			}
		}
		return best, found
	}
	return nil, false
}

// posting joins the index entries of some values of a column, in a slice of its own.
func (t *table) posting(col string, vals []any) ([]int, bool) {
	ix := t.index[col]
	if ix == nil {
		return nil, false
	}
	out := []int{}
	for _, v := range vals {
		k, ok := hashable(v)
		if !ok {
			return nil, false
		}
		out = append(out, ix[k]...)
	}
	return out, true
}

// stored converts a value to the form a column of the kind reads back.
func stored(kind db.ColType, v any) (any, error) {
	switch kind {
	case db.JSON:
		if v == nil {
			return nil, nil
		}
		return db.Normalize(v), nil
	case db.Integer:
		if n, ok := whole(v); ok {
			return n, nil
		}
	case db.Real:
		if n, ok := whole(v); ok {
			return float64(n), nil
		}
		if f, ok := v.(float32); ok {
			return float64(f), nil
		}
	case db.Time:
		return instant(v), nil
	}
	return db.Canon(kind, v)
}

// whole reads any whole Go number, and a float that is one.
func whole(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		return int64(x), x == float64(int64(x))
	}
	return 0, false
}

// instant cuts a time to the microsecond in UTC, as the Postgres driver sends it.
func instant(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Truncate(time.Microsecond)
	case *time.Time:
		if x == nil {
			return nil
		}
		return x.UTC().Truncate(time.Microsecond)
	}
	return v
}

// clone copies a row for a caller, JSON values included, so that nothing outside can change what is stored.
func clone(r db.Row) db.Row {
	return cloneValue(r).(map[string]any)
}

// cloneValue copies a JSON value deeply.
func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = cloneValue(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = cloneValue(e)
		}
		return out
	}
	return v
}
