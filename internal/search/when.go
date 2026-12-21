// The time a search is about: a point or a period on each axis (the port of search.core.When and the ISO helpers
// of search.project). Valid time is when a fact holds in the world, transaction time when the system believed it.

package search

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var isoRe = regexp.MustCompile(`^\d{4}(-\d{2}(-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?)?)?$`)

// MinT is the open lower bound of a range.
const MinT = "0001-01-01T00:00:00Z"

// ISO returns a value that is an ISO date or instant with T between date and time, else the empty string.
func ISO(v any) string {
	s, ok := v.(string)
	if !ok || !isoRe.MatchString(strings.TrimSpace(s)) {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSpace(s), " ", "T")
}

// When is a point or a period on each time axis.
type When struct {
	ValidAt   string
	TxAt      string
	ValidFrom string
	ValidTo   string
	TxFrom    string
	TxTo      string
}

// Check refuses a bound that is not an ISO-8601 date or time.
func (w When) Check() error {
	for _, f := range [][2]string{{"valid_at", w.ValidAt}, {"tx_at", w.TxAt}, {"valid_from", w.ValidFrom},
		{"valid_to", w.ValidTo}, {"tx_from", w.TxFrom}, {"tx_to", w.TxTo}} {
		if f[1] != "" && ISO(f[1]) == "" {
			return fmt.Errorf("%s is not an ISO-8601 date or time: '%s'", f[0], f[1])
		}
	}
	return nil
}

// Any tells whether any bound is set.
func (w When) Any() bool {
	return w != When{}
}

// Travels tells whether the question is about an earlier state of belief.
func (w When) Travels() bool {
	return w.TxAt != "" || w.TxFrom != "" || w.TxTo != ""
}

// Valid is the same time on the valid axis only.
func (w When) Valid() When {
	return When{ValidAt: w.ValidAt, ValidFrom: w.ValidFrom, ValidTo: w.ValidTo}
}

// Holds tests a projected document's intervals: a point must fall inside, a period must overlap.
func (w When) Holds(d Doc) bool {
	axes := []struct{ axis, at, from, to string }{{"valid", w.ValidAt, w.ValidFrom, w.ValidTo},
		{"tx", w.TxAt, w.TxFrom, w.TxTo}}
	for _, a := range axes {
		lo, hi := d.Str(a.axis+"_from"), d.Str(a.axis+"_to")
		if hi == "" {
			hi = "9999"
		}
		if a.at != "" && (a.at < lo || a.at >= hi) {
			return false
		}
		if a.from != "" || a.to != "" {
			to := a.to
			if to == "" {
				to = "9999"
			}
			if lo >= to || a.from >= hi {
				return false
			}
		}
	}
	return true
}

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
	a, b := ISO(from), ISO(to)
	out := map[string]any{"gte": MinT}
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
	return Doc{"valid_from": nullable(ISO(r["valid_from"])), "valid_to": nullable(ISO(r["valid_to"])),
		"tx_from": nullable(ISO(txFrom)), "tx_to": nullable(ISO(txTo)), "valid": Span(r["valid_from"], r["valid_to"]),
		"tx": Span(txFrom, txTo), "current": txTo == nil || txTo == ""}
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
