// Package bitemporal holds the two time axes. Every stored thing has a valid interval (when it was true in the
// world) and a transaction interval (when it was believed). Both are half open, [from, to); an empty bound is
// unbounded. Times are ISO-8601 UTC strings, so they compare as text and a date sorts before every instant of it.
package bitemporal

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	openLo = ""
	openHi = "\uffff"
)

var (
	dateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	monthRe = regexp.MustCompile(`^\d{4}-\d{2}$`)
	yearRe  = regexp.MustCompile(`^\d{4}$`)
)

// Micros formats an instant the way every transaction time is written: UTC with microseconds and +00:00.
func Micros(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// Today is the current instant in Micros form.
func Today() string {
	return Micros(time.Now())
}

// NormTime normalises a caller-supplied time: a date stays a date, a month or year becomes its first day, anything
// else becomes a UTC instant. Empty, "now", "null" and "none" mean no time.
func NormTime(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch strings.ToLower(v) {
	case "", "now", "null", "none":
		return "", nil
	}
	switch {
	case dateRe.MatchString(v):
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return "", fmt.Errorf("not a date: %q", v)
		}
		return v, nil
	case monthRe.MatchString(v):
		return v + "-01", nil
	case yearRe.MatchString(v):
		return v + "-01-01", nil
	}
	t, err := parseInstant(v)
	if err != nil {
		return "", err
	}
	return Micros(t), nil
}

// midnight ends the Micros form of an instant that begins a day.
const midnight = "T00:00:00.000000+00:00"

// microsRe is the form Micros writes.
var microsRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}\+00:00$`)

// Canon writes any time in the Micros form. A date is its midnight.
func Canon(v string) (string, error) {
	if microsRe.MatchString(v) {
		return v, nil
	}
	n, err := NormTime(v)
	if err != nil {
		return "", err
	}
	if dateRe.MatchString(n) {
		return n + midnight, nil
	}
	if n == "" {
		return "", fmt.Errorf("not a time: %q", v)
	}
	return n, nil
}

// Day shortens a midnight in the Micros form to its date and leaves every other instant as it is.
func Day(v string) string {
	if d, ok := strings.CutSuffix(v, midnight); ok {
		return d
	}
	return v
}

// parseInstant reads an ISO-8601 instant, with or without a zone (UTC when missing) and with T or a space.
func parseInstant(v string) (time.Time, error) {
	v = strings.Replace(strings.Replace(v, "Z", "+00:00", 1), " ", "T", 1)
	layouts := []string{"2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04-07:00", "2006-01-02T15:04"}
	for _, l := range layouts {
		if t, err := time.Parse(l, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("not an ISO-8601 time: %q", v)
}

// Lo is the lower bound of an interval, empty meaning unbounded.
func Lo(v string) string {
	if v == "" {
		return openLo
	}
	return v
}

// Hi is the upper bound of an interval, empty meaning unbounded.
func Hi(v string) string {
	if v == "" {
		return openHi
	}
	return v
}

// Contains tells whether at is inside [from, to).
func Contains(from, to, at string) bool {
	return Lo(from) <= at && at < Hi(to)
}

// Overlaps tells whether [aFrom, aTo) and [bFrom, bTo) share a moment.
func Overlaps(aFrom, aTo, bFrom, bTo string) bool {
	return Lo(aFrom) < Hi(bTo) && Lo(bFrom) < Hi(aTo)
}

// Allen names the relation of interval a to interval b, one of Allen's thirteen.
func Allen(aFrom, aTo, bFrom, bTo string) string {
	a1, a2, b1, b2 := Lo(aFrom), Hi(aTo), Lo(bFrom), Hi(bTo)
	switch {
	case a2 < b1:
		return "before"
	case a2 == b1:
		return "meets"
	case b2 < a1:
		return "after"
	case b2 == a1:
		return "met_by"
	case a1 == b1 && a2 == b2:
		return "equals"
	}
	return allenInner(a1, a2, b1, b2)
}

// allenInner names the relations of two intervals that share more than a boundary.
func allenInner(a1, a2, b1, b2 string) string {
	switch {
	case a1 == b1 && a2 < b2:
		return "starts"
	case a1 == b1:
		return "started_by"
	case a2 == b2 && a1 > b1:
		return "finishes"
	case a2 == b2:
		return "finished_by"
	case a1 > b1 && a2 < b2:
		return "during"
	case a1 < b1 && a2 > b2:
		return "contains"
	case a1 < b1:
		return "overlaps"
	}
	return "overlapped_by"
}

// Point is a point of the two-axis plane. An empty axis means now (valid) or the latest belief (transaction).
type Point struct {
	ValidAt string `json:"valid_at,omitempty"`
	TxAt    string `json:"tx_at,omitempty"`
}

// PointOf normalises both axes of a point.
func PointOf(validAt, txAt string) (Point, error) {
	v, err := NormTime(validAt)
	if err != nil {
		return Point{}, err
	}
	t, err := NormTime(txAt)
	if err != nil {
		return Point{}, err
	}
	return Point{ValidAt: v, TxAt: t}, nil
}

// IsNow tells whether the point is "now, latest belief" on both axes.
func (p Point) IsNow() bool {
	return p.ValidAt == "" && p.TxAt == ""
}

// Interval is a half-open stretch of one axis.
type Interval struct {
	From string
	To   string
}

// Coalesce merges overlapping or touching intervals.
func Coalesce(in []Interval) []Interval {
	xs := make([]Interval, len(in))
	for i, iv := range in {
		xs[i] = Interval{From: Lo(iv.From), To: Hi(iv.To)}
	}
	sort.Slice(xs, func(i, j int) bool {
		if xs[i].From != xs[j].From {
			return xs[i].From < xs[j].From
		}
		return xs[i].To < xs[j].To
	})
	var out []Interval
	for _, iv := range xs {
		if n := len(out); n > 0 && iv.From <= out[n-1].To {
			if iv.To > out[n-1].To {
				out[n-1].To = iv.To
			}
			continue
		}
		out = append(out, iv)
	}
	for i := range out {
		if out[i].To == openHi {
			out[i].To = ""
		}
	}
	return out
}

// Change is how one field moved between two states.
type Change struct {
	From any `json:"from"`
	To   any `json:"to"`
}
