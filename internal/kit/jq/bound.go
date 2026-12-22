// The bound on the work of an expression. It counts how many times the input can be repeated in the result: once for
// each mention of the input, multiplied along a pipe. A rule is matched while a fact is being saved, so an expression
// that could grow without end is refused.

package jq

import (
	"errors"

	"github.com/itchyny/gojq"
)

const (
	// maxGrowth is the largest growth accepted.
	maxGrowth = 5000
	// perList is what going through a list counts for.
	perList = 4
)

// errTooMuch is what an expression that repeats its input too often is refused with.
var errTooMuch = errors.New("this expression repeats its input too many times, split it into smaller steps")

// bounded refuses an expression that could do too much work.
func bounded(q *gojq.Query) error {
	if growth(q) > maxGrowth {
		return errTooMuch
	}
	return nil
}

// capped keeps a count from overflowing.
func capped(n int) int {
	return min(n, maxGrowth+1)
}

// growth is how many times a query can repeat its input.
func growth(q *gojq.Query) int {
	switch {
	case q == nil:
		return 0
	case q.Term != nil:
		return termGrowth(q.Term)
	case q.Op == gojq.OpPipe:
		return capped(max(1, growth(q.Left)) * max(1, growth(q.Right)))
	}
	return capped(growth(q.Left) + growth(q.Right))
}

// termGrowth is how many times a term can repeat its input.
func termGrowth(t *gojq.Term) int {
	n := 1
	switch t.Type {
	case gojq.TermTypeFunc:
		for _, a := range t.Func.Args {
			n += growth(a)
		}
		if len(t.Func.Args) > 0 {
			n *= perList
		}
	case gojq.TermTypeObject:
		for _, kv := range t.Object.KeyVals {
			n += growth(kv.Val)
		}
	case gojq.TermTypeArray:
		n = max(1, growth(t.Array.Query))
	case gojq.TermTypeQuery:
		n = growth(t.Query)
	case gojq.TermTypeUnary:
		n = termGrowth(t.Unary.Term)
	case gojq.TermTypeString:
		for _, q := range t.Str.Queries {
			n += growth(q)
		}
	case gojq.TermTypeIf:
		n = ifGrowth(t.If)
	}
	for _, s := range t.SuffixList {
		if s.Iter {
			n *= perList
		}
	}
	return capped(n)
}

// ifGrowth is how many times a choice can repeat its input.
func ifGrowth(i *gojq.If) int {
	n := growth(i.Cond) + growth(i.Then) + growth(i.Else)
	for _, e := range i.Elif {
		n += growth(e.Cond) + growth(e.Then)
	}
	return capped(n)
}
