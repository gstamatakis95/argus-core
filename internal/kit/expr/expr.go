// Package expr is the one way to filter rows. An expression is a small tree of exported nodes. A database adapter
// translates the tree to its own query language, and Match evaluates it against a row in memory for reads of the
// past (snapshots from the version log), so both paths answer the same query the same way.
package expr

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// Row is one row: column name to value. Values are nil, string, int64, float64, bool, or decoded JSON.
type Row = map[string]any

// Expr is a filter over rows: one of Cmp, Null, OneOf, Listed, Within, Junction or Negation.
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

// Comparing values of the types a row holds: numbers compare as numbers whatever their Go type, strings as text
// and booleans false before true. Values of different kinds do not compare.

// Compare orders two values, ok is false when they are of kinds that do not compare.
func Compare(a, b any) (int, bool) {
	if na, ok := whole(a); ok {
		if nb, ok := whole(b); ok {
			return cmp.Compare(na, nb), true
		}
	}
	if fa, ok := number(a); ok {
		fb, ok := number(b)
		if !ok {
			return 0, false
		}
		return sign(fa - fb), true
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		if !ok {
			return 0, false
		}
		return strings.Compare(x, y), true
	case bool:
		y, ok := b.(bool)
		if !ok {
			return 0, false
		}
		return basic.Bit(x) - basic.Bit(y), true
	case time.Time:
		y, ok := b.(time.Time)
		if !ok {
			return 0, false
		}
		return x.Compare(y), true
	}
	return 0, false
}

// whole reads an integer. Two of them compare as they are, since a float64 cannot tell large ones apart.
func whole(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	}
	return 0, false
}

// number reads any Go number as a float64.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// sign is -1, 0 or 1.
func sign(d float64) int {
	switch {
	case d < 0:
		return -1
	case d > 0:
		return 1
	}
	return 0
}

// Format writes a value as text. A whole number has no decimals.
func Format(v any) string {
	if n, ok := whole(v); ok {
		return strconv.FormatInt(n, 10)
	}
	if f, ok := number(v); ok {
		if f == float64(int64(f)) {
			return strconv.FormatInt(int64(f), 10)
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// Filters on a column that holds lists of texts by name, which is how the fields of a record are stored:
// {"host.name": ["web-1"], "items[].price": ["9", "12.50"]}.

// Test is what Listed asks of the texts under a name. It holds when one of them passes.
type Test int

// The tests.
const (
	Has      Test = iota // there is any text
	Is                   // the text is one of the values, letter for letter
	Contains             // the value is in the text, letter case ignored
	From                 // the text is the value or more, as a number or a date
	UpTo                 // the text is the value or less, as a number or a date
)

// Listed tests the texts that a JSON column has under a name. Without a name it tests the texts under every name.
type Listed struct {
	Col  string
	Name string
	Test Test
	Vals []string // one of them has to pass
}

// Item is the column that the filter of a Within tests.
const Item = "item"

// Within holds when one item of a list passes a filter as a whole. The JSON column has the items of each list by its
// name, and every item has lists of texts by name: {"lines[]": [{"sku": ["A-1"], "price": ["9"]}]}. The filter is made
// of Listed on the column Item.
type Within struct {
	Col   string
	Name  string
	Where Expr
}

// Match evaluates the filter against each item.
func (x Within) Match(r Row) bool {
	m, _ := r[x.Col].(map[string]any)
	items, _ := m[x.Name].([]any)
	return slices.ContainsFunc(items, func(item any) bool { return x.Where.Match(Row{Item: item}) })
}

// The shapes that From and UpTo can compare. A value of another shape compares with nothing.
var (
	numeric = regexp.MustCompile(NumberShape)
	dated   = regexp.MustCompile(DateShape)
)

// NumberShape and DateShape are what a number and a date look like, for Go and for a database alike.
const (
	NumberShape = `^[-+]?[0-9]{1,40}([.][0-9]{1,40})?([eE][-+]?[0-9]{1,2})?$`
	DateShape   = `^[0-9]{4}-[0-9]{2}-[0-9]{2}`
)

// IsNumber tells whether a text is a number that From and UpTo compare as one.
func IsNumber(s string) bool { return numeric.MatchString(s) }

// IsDate tells whether a text begins with a day, which From and UpTo compare as far as the value goes: everything on
// 2026-12-03 is up to 2026-12-03.
func IsDate(s string) bool { return dated.MatchString(s) }

// Match evaluates the test against a row.
func (x Listed) Match(r Row) bool {
	m, _ := r[x.Col].(map[string]any)
	if x.Name != "" {
		return x.any(m[x.Name])
	}
	for _, texts := range m {
		if x.any(texts) {
			return true
		}
	}
	return false
}

// any tells whether one of the texts under a name passes.
func (x Listed) any(texts any) bool {
	list, _ := texts.([]any)
	for _, t := range list {
		if s, ok := t.(string); ok && x.passes(s) {
			return true
		}
	}
	return false
}

// passes tells whether a text passes for one of the values.
func (x Listed) passes(s string) bool {
	if x.Test == Has {
		return true
	}
	for _, v := range x.Vals {
		switch x.Test {
		case Is:
			if s == v {
				return true
			}
		case Contains:
			if strings.Contains(strings.ToLower(s), strings.ToLower(v)) {
				return true
			}
		default:
			if d, ok := compared(s, v); ok && (d == 0 || (d > 0) == (x.Test == From)) {
				return true
			}
		}
	}
	return false
}

// compared compares a text with a value as numbers or as dates. ok is false when they are neither.
func compared(s, v string) (int, bool) {
	switch {
	case IsNumber(v):
		if !IsNumber(s) {
			return 0, false
		}
		a, errA := strconv.ParseFloat(s, 64)
		b, errB := strconv.ParseFloat(v, 64)
		switch {
		case errA != nil || errB != nil:
			return 0, false
		case a < b:
			return -1, true
		case a > b:
			return 1, true
		}
		return 0, true
	case IsDate(v) && IsDate(s):
		return strings.Compare(s[:min(len(s), len(v))], v), true
	}
	return 0, false
}
