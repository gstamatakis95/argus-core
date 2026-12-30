// The store's own tables and the helpers that read typed values out of rows.

package store

import (
	"maps"
	"slices"
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
)

// Versions is the version log: one row per version of every row of every versioned table.
var Versions = &Table{Name: "versions", Key: "vid", Unversioned: true, Index: []string{"id"}, Columns: Cols(
	"vid", Text, "kind", Text, "id", Text, "valid_from", Moment, "valid_to", Moment, "tx_from", Stamp, "tx_to", Stamp,
	"data", JSON, "author_kind", Text, "author", Text, "reason", Text, "prev_vid", Text)}

// Blobs is content-addressed text: large immutable columns are versioned by hash and kept here once.
var Blobs = &Table{Name: "blobs", Key: "sha", Unversioned: true, Columns: Cols("sha", Text, "text", Text)}

// KV is a small key-value table. It keeps versions in a store whose tables do.
var KV = &Table{Name: "kv", Key: "key", Columns: Cols("key", Text, "value", JSON)}

// PlainKV is KV where nothing keeps versions.
var PlainKV = &Table{Name: "kv", Key: "key", Unversioned: true, Columns: KV.Columns}

// base lists the store's own tables that some tables of a domain need.
func base(tables []*Table) []*Table {
	out := []*Table{PlainKV}
	if logs(tables) {
		out = []*Table{KV, Versions}
	}
	if hashes(tables) {
		out = append(out, Blobs)
	}
	return out
}

// logs tells whether any of some tables keeps versions, so that its store needs a version log.
func logs(tables []*Table) bool {
	return slices.ContainsFunc(tables, (*Table).Versioned)
}

// hashes tells whether any of some tables keeps text by its hash.
func hashes(tables []*Table) bool {
	return slices.ContainsFunc(tables, func(t *Table) bool { return len(t.Hashed) > 0 })
}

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

// MapCopy reads a JSON object value as a new map, which can be written to.
func MapCopy(r Row, k string) map[string]any {
	out := map[string]any{}
	maps.Copy(out, Map(r, k))
	return out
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
	return db.Normalize(v)
}

// Copy returns a shallow copy of a row.
func Copy(r Row) Row {
	out := make(Row, len(r))
	maps.Copy(out, r)
	return out
}
