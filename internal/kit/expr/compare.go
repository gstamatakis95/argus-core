// Comparing values of the types a row holds: numbers compare as numbers whatever their Go type, strings as text
// and booleans false before true. Values of different kinds do not compare.

package expr

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Compare orders two values; ok is false when they are of kinds that do not compare.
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
		return boolInt(x) - boolInt(y), true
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

// boolInt is 0 for false and 1 for true.
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Format writes a value as text the way Python's str() writes the same JSON value.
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
