// Times in rows. A row holds a time as ISO-8601 text in UTC, which compares and prints as it is. A database holds a
// real timestamp. These helpers give both adapters one written form, so a value reads back the same from either.

package db

import (
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
)

// Timed tells whether a kind of column holds a time that rows carry as text.
func Timed(kind ColType) bool {
	return kind == Stamp || kind == Moment
}

// TimeText is a database's timestamp as a row of the kind holds it.
func TimeText(kind ColType, t time.Time) string {
	s := bitemporal.Micros(t)
	if kind == Moment {
		return bitemporal.Day(s)
	}
	return s
}

// Canon writes a value of a timed column in the one form it reads back in. Empty text is no time. A text
// is cleaned, and values of other columns pass through.
func Canon(kind ColType, v any) (any, error) {
	s, ok := v.(string)
	if ok && kind == Text {
		return CleanText(s), nil
	}
	if !ok || !Timed(kind) {
		return v, nil
	}
	if s == "" {
		return nil, nil
	}
	c, err := bitemporal.Canon(s)
	if err != nil {
		return nil, err
	}
	if kind == Moment {
		return bitemporal.Day(c), nil
	}
	return c, nil
}

// CanonExpr is a filter with the times it compares with in the form the rows have. Empty text comes before every
// time, so later than nothing means having a time at all.
func CanonExpr(t *Table, e expr.Expr) (expr.Expr, error) {
	switch x := e.(type) {
	case expr.Cmp:
		if x.Val == "" && Timed(t.TypeOf(x.Col)) && (x.Op == ">" || x.Op == ">=") {
			return expr.NotNull(x.Col), nil
		}
		v, err := Canon(t.TypeOf(x.Col), x.Val)
		x.Val = v
		return x, err
	case expr.OneOf:
		return canonOneOf(t, x)
	case expr.Listed:
		x.Name, x.Vals = CleanText(x.Name), slices.Clone(x.Vals)
		for i, v := range x.Vals {
			x.Vals[i] = CleanText(v)
		}
		return x, nil
	case expr.Junction:
		items := make([]expr.Expr, len(x.Items))
		for i, it := range x.Items {
			c, err := CanonExpr(t, it)
			if err != nil {
				return nil, err
			}
			items[i] = c
		}
		x.Items = items
		return x, nil
	case expr.Negation:
		of, err := CanonExpr(t, x.Of)
		x.Of = of
		return x, err
	}
	return e, nil
}

// canonOneOf is a membership test with its times and texts in the form the rows have. No row is at no time, so empty
// text drops out there. A field of a JSON column is compared as text.
func canonOneOf(t *Table, x expr.OneOf) (expr.Expr, error) {
	kind := t.TypeOf(x.Col)
	if x.Field != "" {
		kind = Text
	}
	if kind != Text && !Timed(kind) {
		return x, nil
	}
	vals := make([]any, 0, len(x.Vals))
	for _, v := range x.Vals {
		c, err := Canon(kind, v)
		if err != nil {
			return nil, err
		}
		if c != nil {
			vals = append(vals, c)
		}
	}
	x.Vals = vals
	return x, nil
}
