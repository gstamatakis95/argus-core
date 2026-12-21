// The store's own tables and the helpers that read typed values out of rows.

package store

import (
	"encoding/json"
	"strconv"
)

// Versions is the version log: one row per version of every row of every versioned table.
var Versions = &Table{Name: "versions", Key: "vid", Unversioned: true, Columns: Cols(
	"vid", Text, "kind", Text, "id", Text, "valid_from", Text, "valid_to", Text, "tx_from", Text, "tx_to", Text,
	"data", JSON, "author_kind", Text, "author", Text, "reason", Text, "prev_vid", Text)}

// Blobs is content-addressed text: large immutable columns are versioned by hash and kept here once.
var Blobs = &Table{Name: "blobs", Key: "sha", Unversioned: true, Columns: Cols("sha", Text, "text", Text)}

// KV is a small key-value table, versioned like any other.
var KV = &Table{Name: "kv", Key: "key", Columns: Cols("key", Text, "value", JSON)}

// Str reads a text value, empty when missing or not text.
func Str(r Row, k string) string {
	s, _ := r[k].(string)
	return s
}

// Int reads a whole number, whatever numeric type holds it.
func Int(r Row, k string) int64 {
	switch v := r[k].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case int32:
		return int64(v)
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

// Float reads a number as float64.
func Float(r Row, k string) float64 {
	switch v := r[k].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return 0
}

// Bool reads a boolean, false when missing.
func Bool(r Row, k string) bool {
	b, _ := r[k].(bool)
	return b
}

// Map reads a JSON object value.
func Map(r Row, k string) map[string]any {
	m, _ := r[k].(map[string]any)
	return m
}

// List reads a JSON array value.
func List(r Row, k string) []any {
	l, _ := r[k].([]any)
	return l
}

// Strings reads a JSON array of strings.
func Strings(r Row, k string) []string {
	var out []string
	for _, v := range List(r, k) {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Normalize rounds a value through JSON, so live rows and rows read back from versions compare equal.
func Normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

// Copy returns a shallow copy of a row.
func Copy(r Row) Row {
	out := make(Row, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}
