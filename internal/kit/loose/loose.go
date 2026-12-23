// Package loose reads and writes loosely typed values: the fields of rows, JSON payloads and answers of models, whose
// type is known only when the program runs.
package loose

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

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
