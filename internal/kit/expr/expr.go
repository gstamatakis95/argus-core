// Package expr is the one way to filter rows. An expression renders to SQL with positional parameters for the
// live database, and evaluates against a row in memory for reads of the past (snapshots from the version log), so
// both paths answer the same query the same way.
package expr

import (
	"fmt"
	"sort"
	"strings"
)

// Row is one row: column name to value. Values are nil, string, int64, float64, bool, or decoded JSON.
type Row = map[string]any

// Expr is a filter over rows.
type Expr interface {
	SQL(args *[]any) string
	Match(r Row) bool
}

type cmp struct {
	col string
	op  string
	val any
}

// Eq is col = v; with a nil value it is col IS NULL.
func Eq(col string, v any) Expr {
	if v == nil {
		return IsNull(col)
	}
	return cmp{col: col, op: "=", val: v}
}

// Ne is col <> v (rows where col is NULL do not match, as in SQL).
func Ne(col string, v any) Expr { return cmp{col: col, op: "<>", val: v} }

// Lt is col < v.
func Lt(col string, v any) Expr { return cmp{col: col, op: "<", val: v} }

// Le is col <= v.
func Le(col string, v any) Expr { return cmp{col: col, op: "<=", val: v} }

// Gt is col > v.
func Gt(col string, v any) Expr { return cmp{col: col, op: ">", val: v} }

// Ge is col >= v.
func Ge(col string, v any) Expr { return cmp{col: col, op: ">=", val: v} }

// SQL renders the comparison.
func (c cmp) SQL(args *[]any) string {
	*args = append(*args, c.val)
	return fmt.Sprintf("%s %s $%d", Quote(c.col), c.op, len(*args))
}

// Match evaluates the comparison against a row.
func (c cmp) Match(r Row) bool {
	v, ok := r[c.col]
	if !ok || v == nil {
		return false
	}
	d, ok := Compare(v, c.val)
	if !ok {
		return false
	}
	switch c.op {
	case "=":
		return d == 0
	case "<>":
		return d != 0
	case "<":
		return d < 0
	case "<=":
		return d <= 0
	case ">":
		return d > 0
	}
	return d >= 0
}

type null struct {
	col string
	not bool
}

// IsNull is col IS NULL.
func IsNull(col string) Expr { return null{col: col} }

// NotNull is col IS NOT NULL.
func NotNull(col string) Expr { return null{col: col, not: true} }

// SQL renders the null test.
func (n null) SQL(*[]any) string {
	if n.not {
		return Quote(n.col) + " IS NOT NULL"
	}
	return Quote(n.col) + " IS NULL"
}

// Match evaluates the null test against a row.
func (n null) Match(r Row) bool {
	return (r[n.col] == nil) != n.not
}

type in struct {
	col  string
	vals []any
}

// In is col IN (vals); an empty list matches nothing.
func In[T any](col string, vals ...T) Expr {
	xs := make([]any, len(vals))
	for i, v := range vals {
		xs[i] = v
	}
	return in{col: col, vals: xs}
}

// SQL renders the membership test as = ANY of an array parameter.
func (x in) SQL(args *[]any) string {
	if len(x.vals) == 0 {
		return "FALSE"
	}
	*args = append(*args, x.vals)
	return fmt.Sprintf("%s = ANY($%d)", Quote(x.col), len(*args))
}

// Match evaluates the membership test against a row.
func (x in) Match(r Row) bool {
	v := r[x.col]
	if v == nil {
		return false
	}
	for _, w := range x.vals {
		if d, ok := Compare(v, w); ok && d == 0 {
			return true
		}
	}
	return false
}

type junction struct {
	op    string
	items []Expr
}

// And holds when every part holds; nil parts are skipped and no parts means true.
func And(items ...Expr) Expr { return junction{op: "AND", items: compact(items)} }

// Or holds when one part holds; no parts means false.
func Or(items ...Expr) Expr { return junction{op: "OR", items: compact(items)} }

// compact drops nil expressions.
func compact(items []Expr) []Expr {
	out := items[:0:0]
	for _, e := range items {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// SQL renders the junction.
func (j junction) SQL(args *[]any) string {
	if len(j.items) == 0 {
		if j.op == "AND" {
			return "TRUE"
		}
		return "FALSE"
	}
	parts := make([]string, len(j.items))
	for i, e := range j.items {
		parts[i] = "(" + e.SQL(args) + ")"
	}
	return strings.Join(parts, " "+j.op+" ")
}

// Match evaluates the junction against a row.
func (j junction) Match(r Row) bool {
	for _, e := range j.items {
		if e.Match(r) != (j.op == "AND") {
			return j.op != "AND"
		}
	}
	return j.op == "AND"
}

type not struct{ e Expr }

// Not negates an expression.
func Not(e Expr) Expr { return not{e: e} }

// SQL renders the negation.
func (n not) SQL(args *[]any) string { return "NOT (" + n.e.SQL(args) + ")" }

// Match evaluates the negation against a row.
func (n not) Match(r Row) bool { return !n.e.Match(r) }

// Order is one sort key.
type Order struct {
	Col  string
	Desc bool
}

// Asc sorts by a column, smallest first, nulls first.
func Asc(col string) Order { return Order{Col: col} }

// Desc sorts by a column, largest first, nulls last.
func Desc(col string) Order { return Order{Col: col, Desc: true} }

// OrderSQL renders sort keys, matching the in-memory order (nulls first ascending).
func OrderSQL(orders []Order) string {
	if len(orders) == 0 {
		return ""
	}
	parts := make([]string, len(orders))
	for i, o := range orders {
		if o.Desc {
			parts[i] = Quote(o.Col) + " DESC NULLS LAST"
		} else {
			parts[i] = Quote(o.Col) + " ASC NULLS FIRST"
		}
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

// Sort orders rows in memory by the sort keys.
func Sort(rows []Row, orders []Order) {
	if len(orders) == 0 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		for _, o := range orders {
			d := compareNullable(rows[i][o.Col], rows[j][o.Col])
			if d == 0 {
				continue
			}
			if o.Desc {
				return d > 0
			}
			return d < 0
		}
		return false
	})
}

// compareNullable orders values with nil before everything else.
func compareNullable(a, b any) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	d, _ := Compare(a, b)
	return d
}

// Filter keeps the rows an expression matches; a nil expression keeps all.
func Filter(rows []Row, e Expr) []Row {
	if e == nil {
		return rows
	}
	out := rows[:0:0]
	for _, r := range rows {
		if e.Match(r) {
			out = append(out, r)
		}
	}
	return out
}

// Quote quotes a column name for SQL.
func Quote(col string) string {
	return `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
}
