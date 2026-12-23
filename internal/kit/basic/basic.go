// Package basic holds the small generic helpers that the standard library lacks.
package basic

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strconv"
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
