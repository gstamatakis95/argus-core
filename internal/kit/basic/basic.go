// Package basic holds the small generic helpers that the standard library lacks.
package basic

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Deref reads an optional value, its zero when there is none.
func Deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// Round rounds to n decimals: to the nearest decimal of the exact binary value, ties to even.
func Round(x float64, n int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return v
}

// SetOf is the set of the values of a list.
func SetOf[T comparable](xs []T) map[T]bool {
	out := make(map[T]bool, len(xs))
	for _, x := range xs {
		out[x] = true
	}
	return out
}

// SortedKeys lists the keys of a map in order. It is never nil, so that JSON writes an empty list.
func SortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	out := slices.AppendSeq(make([]K, 0, len(m)), maps.Keys(m))
	slices.Sort(out)
	return out
}

// OrEmpty is a list that is never nil, so that JSON writes an empty one.
func OrEmpty[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// Anys is a list as JSON holds it.
func Anys[T any](xs []T) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// Overlap tells whether two sets share a value.
func Overlap[T comparable](a, b map[T]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// WordSet is the set of the words of a text, which spaces part.
func WordSet(words string) map[string]bool { return SetOf(strings.Fields(words)) }

// Spread picks n values of a list, evenly from its start to its end. All when there are no more.
func Spread[T any](xs []T, n int) []T {
	if len(xs) <= n {
		return xs
	}
	out := make([]T, n)
	for i := range out {
		out[i] = xs[i*len(xs)/n]
	}
	return out
}

// Bit is 1 for true and 0 for false.
func Bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// BitF is Bit for sums of fractions.
func BitF(b bool) float64 { return float64(Bit(b)) }

// Abs is a number without its sign.
func Abs(n int) int { return max(n, -n) }

// Int32 is a count as a message holds it, cut to what fits.
func Int32(n int) int32 { return int32(min(n, math.MaxInt32)) } //nolint:gosec // it is cut to fit

// LimitOr is a limit, or the standard one when it is not above zero.
func LimitOr(limit, standard int) int {
	if limit > 0 {
		return limit
	}
	return standard
}

// Later is the later one of two moments.
func Later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Sleep waits, or ends with the error of the context when that ends first.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Dot is the dot product of two lists of one length.
func Dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// Sigmoid maps a number to a probability.
func Sigmoid(z float64) float64 {
	return 1 / (1 + math.Exp(-math.Max(-30, math.Min(30, z))))
}
