// The bound on the work of an expression. It counts how many times the input can be repeated in the result: once for
// each mention of the input, multiplied along a pipe. It also counts the lists that are gone through for each item of
// another one. A rule is matched while a fact is being saved, so an expression that could grow without end is refused,
// and one that would do too much with the data at hand is not run.

package jq

import (
	"errors"

	"github.com/itchyny/gojq"
)

const (
	// maxSize is the largest value an expression may give, about 1 MB as JSON.
	maxSize = 1 << 20
	// maxWork is how much an expression may write in all, its input times its growth.
	maxWork = 64 << 20
	// maxGrowth is the largest growth accepted.
	maxGrowth = 5000
	// maxLoops is how many lists may be gone through for each item of another one.
	maxLoops = 3
)

// errTooMuch is what an expression that repeats its input too often is refused with.
var errTooMuch = errors.New("this expression repeats its input too many times, split it into smaller steps")

// bounded refuses an expression that could do too much work.
func bounded(q *gojq.Query) (cost, error) {
	c := costOf(q)
	if c.size > maxGrowth || c.loops > maxLoops {
		return c, errTooMuch
	}
	return c, nil
}

// ErrTooBig is returned when a value or the work on it is too big.
var ErrTooBig = errors.New("this gives more data than a rule can work with, about 1 MB")

// Fits refuses a value that is too big. A value can hold the same part many times over, so it stops counting early.
func Fits(v any) error {
	if weigh(v, maxSize) < 0 {
		return ErrTooBig
	}
	return nil
}

// affordable refuses to run an expression on more than it can handle.
func (e *Expr) affordable(in any, vals []any) error {
	left, items := maxWork/max(1, e.cost.size), 1
	all := left
	left -= len(e.src)
	for _, v := range append([]any{in}, vals...) {
		if left = weigh(v, left); left < 0 {
			return ErrTooBig
		}
		items = max(items, longest(v))
	}
	if e.cost.splits {
		items = max(items, all-left)
	}
	left = all / max(1, all-left)
	for range e.cost.loops {
		left /= items
	}
	if left == 0 {
		return ErrTooBig
	}
	return nil
}

// longest is the length of the longest list in a value.
func longest(v any) int {
	n := 0
	switch x := v.(type) {
	case []any:
		n = len(x)
		for _, y := range x {
			n = max(n, longest(y))
		}
	case map[string]any:
		for _, y := range x {
			n = max(n, longest(y))
		}
	}
	return n
}

// weigh takes the size of a value off what is left, and gives up below zero.
func weigh(v any, left int) int {
	left -= 8
	switch x := v.(type) {
	case string:
		left -= len(x)
	case []any:
		for _, y := range x {
			if left = weigh(y, left); left < 0 {
				break
			}
		}
	case map[string]any:
		for k, y := range x {
			if left = weigh(y, left-len(k)); left < 0 {
				break
			}
		}
	}
	return left
}
