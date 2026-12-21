// Doc is one projected document: the denormalised record of one entity, fact, passage, schema element or source
// that the index ranks, keyed by field name as the Python projection writes it.

package search

import (
	"fmt"
	"strconv"
)

// Doc is one projected document.
type Doc map[string]any

// Str reads a field as a string; nil and missing are empty.
func (d Doc) Str(k string) string {
	switch v := d[k].(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int, int64, bool:
		return fmt.Sprint(v)
	}
	return fmt.Sprint(d[k])
}

// Strings reads a list field of strings.
func (d Doc) Strings(k string) []string {
	switch v := d[k].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Bool reads a boolean field.
func (d Doc) Bool(k string) bool {
	b, _ := d[k].(bool)
	return b
}

// Vector reads the document's vector.
func (d Doc) Vector() []float32 {
	v, _ := d["vector"].([]float32)
	return v
}

// itoa formats an int.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// PyStr writes a value the way Python's str() does for the JSON values a row holds; nil is empty.
func PyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// pyStr is PyStr.
func pyStr(v any) string {
	return PyStr(v)
}
