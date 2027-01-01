// Package basic holds the small generic helpers that the standard library lacks.
package basic

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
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

// Spell says a duration in words: 2 minutes, 10 seconds or 500 milliseconds.
func Spell(d time.Duration) string {
	for _, u := range []struct {
		one  time.Duration
		name string
	}{{time.Minute, "minute"}, {time.Second, "second"}} {
		if n := d / u.one; n == 1 && d == u.one {
			return "1 " + u.name
		} else if n > 0 && d%u.one == 0 {
			return fmt.Sprintf("%d %ss", n, u.name)
		}
	}
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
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

// Loose reads and writes loosely typed values: the fields of rows, JSON payloads and answers of models, whose
// type is known only when the program runs.

// String is a value that is a text, empty for any other type.
func String(v any) string {
	s, _ := v.(string)
	return s
}

// Text is a text that may be missing. JSON writes a missing one as null.
type Text string

// MarshalJSON writes the text, null when it is empty.
func (t Text) MarshalJSON() ([]byte, error) {
	if t == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(t))
}

// By orders objects by a text field, for the slices package.
func By(field string) func(a, b map[string]any) int {
	return func(a, b map[string]any) int { return strings.Compare(String(a[field]), String(b[field])) }
}

// Present tells whether a value says something: it is not nil, false, zero, or an empty text, list or object.
func Present(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// OrNil is a value that says something, else nil, which JSON writes as null.
func OrNil(v any) any {
	if Present(v) {
		return v
	}
	return nil
}

// Show writes a value for a person to read. A whole number has no decimals, and no value reads None.
func Show(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// Literal is Show with quotes around a text.
func Literal(v any) string {
	if s, ok := v.(string); ok {
		return Quote(s)
	}
	return Show(v)
}

// Quote puts single quotes around a text, or double ones when it holds a single quote and no double one.
func Quote(s string) string {
	q := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		q = '"'
	}
	var b strings.Builder
	b.WriteRune(q)
	for _, r := range s {
		switch {
		case r == '\\' || r == q:
			b.WriteRune('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteRune(q)
	return b.String()
}

// QuoteList writes texts as a list, each in quotes.
func QuoteList(xs []string) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = Quote(x)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// NilIfBlank is a text as a column that may be empty holds it.
func NilIfBlank(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Strings are the texts of a list, without its other values.
func Strings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Number is a field that is a number or a yes or no, def when it is neither.
func Number(m map[string]any, k string, def float64) float64 {
	switch x := m[k].(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	}
	return def
}

// Object is a value as the JSON object it is written as, empty when it is none.
func Object(v any) map[string]any {
	out := map[string]any{}
	if raw, err := json.Marshal(v); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// Marshal writes JSON for people and models to read: < > and & stay as they are.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
