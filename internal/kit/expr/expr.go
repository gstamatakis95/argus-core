// Package expr is the one way to filter rows. An expression is a small tree of exported nodes. A database adapter
// translates the tree to its own query language, and Match evaluates it against a row in memory for reads of the
// past (snapshots from the version log), so both paths answer the same query the same way.
package expr

import "sort"

// Row is one row: column name to value. Values are nil, string, int64, float64, bool, or decoded JSON.
type Row = map[string]any

// Expr is a filter over rows: one of Cmp, Null, OneOf, Listed, Junction or Negation.
type Expr interface {
	Match(r Row) bool
}

// Cmp compares a column with a value. Op is =, <>, <, <=, > or >=.
type Cmp struct {
	Col string
	Op  string
	Val any
}

// Eq is col = v. With a nil value it is col IS NULL.
func Eq(col string, v any) Expr {
	if v == nil {
		return IsNull(col)
	}
	return Cmp{Col: col, Op: "=", Val: v}
}

// Ne is col <> v (rows where col is NULL do not match, as in SQL).
func Ne(col string, v any) Expr { return Cmp{Col: col, Op: "<>", Val: v} }

// Lt is col < v.
func Lt(col string, v any) Expr { return Cmp{Col: col, Op: "<", Val: v} }

// Le is col <= v.
func Le(col string, v any) Expr { return Cmp{Col: col, Op: "<=", Val: v} }

// Gt is col > v.
func Gt(col string, v any) Expr { return Cmp{Col: col, Op: ">", Val: v} }

// Ge is col >= v.
func Ge(col string, v any) Expr { return Cmp{Col: col, Op: ">=", Val: v} }

// Match evaluates the comparison against a row.
func (c Cmp) Match(r Row) bool {
	v, ok := r[c.Col]
	if !ok || v == nil {
		return false
	}
	d, ok := Compare(v, c.Val)
	if !ok {
		return false
	}
	switch c.Op {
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

// Null tests whether a column has no value, or with Not whether it has one.
type Null struct {
	Col string
	Not bool
}

// IsNull is col IS NULL.
func IsNull(col string) Expr { return Null{Col: col} }

// NotNull is col IS NOT NULL.
func NotNull(col string) Expr { return Null{Col: col, Not: true} }

// Match evaluates the null test against a row.
func (n Null) Match(r Row) bool {
	return (r[n.Col] == nil) != n.Not
}

// OneOf tests whether a column holds one of some values. With Field, it tests the text of that field of the JSON
// object the column holds.
type OneOf struct {
	Col   string
	Field string
	Vals  []any
}

// In is col IN (vals). An empty list matches nothing.
func In[T any](col string, vals ...T) Expr {
	xs := make([]any, len(vals))
	for i, v := range vals {
		xs[i] = v
	}
	return OneOf{Col: col, Vals: xs}
}

// InField is a text field of a JSON column being one of vals.
func InField(col, field string, vals ...string) Expr {
	x := In(col, vals...).(OneOf)
	x.Field = field
	return x
}

// Match evaluates the membership test against a row.
func (x OneOf) Match(r Row) bool {
	v := r[x.Col]
	if x.Field != "" {
		m, _ := v.(map[string]any)
		v = m[x.Field]
	}
	if v == nil {
		return false
	}
	for _, w := range x.Vals {
		if d, ok := Compare(v, w); ok && d == 0 {
			return true
		}
	}
	return false
}

// textSet is a OneOf whose values are looked up and not compared one by one.
type textSet struct {
	OneOf
	texts map[string]bool
}

// Match evaluates the membership test against a row.
func (x textSet) Match(r Row) bool {
	if s, ok := r[x.Col].(string); ok && x.Field == "" {
		return x.texts[s]
	}
	return x.OneOf.Match(r)
}

// fewValues is up to how many values comparing with each of them is quick.
const fewValues = 8

// Fast is the same expression, made to be matched against many rows. It is for matching only: a store that translates
// an expression wants the one it was made from.
func Fast(e Expr) Expr {
	switch x := e.(type) {
	case OneOf:
		if len(x.Vals) <= fewValues {
			return x
		}
		texts := make(map[string]bool, len(x.Vals))
		for _, v := range x.Vals {
			s, ok := v.(string)
			if !ok {
				return x
			}
			texts[s] = true
		}
		return textSet{x, texts}
	case Junction:
		out := Junction{Any: x.Any, Items: make([]Expr, len(x.Items))}
		for i, part := range x.Items {
			out.Items[i] = Fast(part)
		}
		return out
	case Negation:
		return Negation{Of: Fast(x.Of)}
	}
	return e
}

// Junction joins expressions with AND, or with OR when Any is set.
type Junction struct {
	Any   bool
	Items []Expr
}

// And holds when every part holds, nil parts are skipped and no parts means true.
func And(items ...Expr) Expr { return Junction{Items: compact(items)} }

// Or holds when one part holds. No parts means false.
func Or(items ...Expr) Expr { return Junction{Any: true, Items: compact(items)} }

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

// Match evaluates the junction against a row.
func (j Junction) Match(r Row) bool {
	for _, e := range j.Items {
		if e.Match(r) == j.Any {
			return j.Any
		}
	}
	return !j.Any
}

// Negation holds when its expression does not.
type Negation struct{ Of Expr }

// Not negates an expression. A row without the value it tests does not match the expression, so it matches Not.
func Not(e Expr) Expr { return Negation{Of: e} }

// Match evaluates the negation against a row.
func (n Negation) Match(r Row) bool { return !n.Of.Match(r) }

// Order is one sort key.
type Order struct {
	Col  string
	Desc bool
}

// Asc sorts by a column, smallest first, nulls first.
func Asc(col string) Order { return Order{Col: col} }

// Desc sorts by a column, largest first, nulls last.
func Desc(col string) Order { return Order{Col: col, Desc: true} }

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

// Filter keeps the rows an expression matches. A nil expression keeps all.
func Filter(rows []Row, e Expr) []Row {
	if e == nil {
		return rows
	}
	out := rows[:0:0]
	e = Fast(e)
	for _, r := range rows {
		if e.Match(r) {
			out = append(out, r)
		}
	}
	return out
}
