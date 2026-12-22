// Times of projected documents: both axes of a row and the ranges an index stores. The point or period a search asks
// for is When, in ports/search.

package index

import (
	"strings"
	"time"

	port "github.com/gstamatakis95/argus-core/ports/search"
)

// msOf reads a time as the log writes it (a day, or an instant) as epoch milliseconds; false when it is not one.
func msOf(v string) (int64, bool) {
	s := strings.TrimSpace(v)
	switch len(s) {
	case 4:
		s += "-01-01"
	case 7:
		s += "-01"
	}
	s = strings.Replace(strings.Replace(s, "Z", "+00:00", 1), " ", "T", 1)
	for _, l := range []string{"2006-01-02", "2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04-07:00", "2006-01-02T15:04"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// Span is a half-open [from, to) as a range value; a missing bound is open, and an interval that opens and closes
// inside one millisecond is stored as that millisecond.
func Span(from, to any) map[string]any {
	a, b := port.ISO(from), port.ISO(to)
	out := map[string]any{"gte": port.MinT}
	if a != "" {
		out["gte"] = a
	}
	if b != "" && (a == "" || b > a) {
		ma, okA := msOf(a)
		mb, okB := msOf(b)
		if a != "" && okA && okB && mb <= ma {
			out["lte"] = a
		} else {
			out["lt"] = b
		}
	}
	return out
}

// Times are both time axes of a row, as every projected document carries them.
func Times(r Doc) Doc {
	txFrom := r["tx_from"]
	if s, _ := txFrom.(string); s == "" {
		txFrom = r["created_at"]
	}
	if s, _ := txFrom.(string); s == "" {
		txFrom = r["at"]
	}
	txTo := r["tx_to"]
	return Doc{"valid_from": Nullable(port.ISO(r["valid_from"])), "valid_to": Nullable(port.ISO(r["valid_to"])),
		"tx_from": Nullable(port.ISO(txFrom)), "tx_to": Nullable(port.ISO(txTo)),
		"valid": Span(r["valid_from"], r["valid_to"]),
		"tx":    Span(txFrom, txTo), "current": txTo == nil || txTo == ""}
}

// Nullable maps the empty string to nil.
func Nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
