// Durations: ISO 8601 texts such as P7D or PT5M, and the object form with days, hours, minutes and seconds.

package flow

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// iso is the form of a duration. Only seconds may have a fraction.
var iso = regexp.MustCompile(`^P(?:(\d+)Y)?(?:(\d+)M)?(?:(\d+)W)?(?:(\d+)D)?` +
	`(T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// span is a duration. Years and months have no fixed length, so they are kept apart.
type span struct {
	years, months, days int
	rest                time.Duration
}

// maxPart is the largest number in one part of a duration.
const maxPart = 1 << 32

// after is the moment a duration after another.
func (d span) after(t time.Time) time.Time {
	return t.AddDate(d.years, d.months, d.days).Add(d.rest)
}

// parseSpan reads a duration.
func parseSpan(s string) (span, error) {
	m := iso.FindStringSubmatch(s)
	if m == nil || s == "P" || s[len(s)-1] == 'T' {
		return span{}, fmt.Errorf("%q is not a duration, write for example PT5M for 5 minutes or P7D for 7 days", s)
	}
	var n [9]float64
	for i, x := range m[1:] {
		if x == "" || i == 4 {
			continue
		}
		v, err := strconv.ParseFloat(x, 64)
		if err != nil || v > maxPart {
			return span{}, fmt.Errorf("%q is too long", s)
		}
		n[i] = v
	}
	return span{years: int(n[0]), months: int(n[1]), days: int(7*n[2] + n[3]),
		rest: time.Duration((n[5]*3600 + n[6]*60 + n[7]) * float64(time.Second))}, nil
}

// spanOf reads a duration in either form.
func spanOf(v any) (span, error) {
	switch x := v.(type) {
	case string:
		return parseSpan(x)
	case map[string]any:
		return spanParts(x)
	}
	return span{}, fmt.Errorf("%v is not a duration", v)
}

// spanParts reads the object form.
func spanParts(m map[string]any) (span, error) {
	units := map[string]time.Duration{"hours": time.Hour, "minutes": time.Minute, "seconds": time.Second,
		"milliseconds": time.Millisecond}
	var d span
	for k, v := range m {
		n, ok := number(v)
		if !ok || n < 0 || n != float64(int64(n)) || n > maxPart {
			return d, fmt.Errorf("%s needs a whole number", k)
		}
		unit, known := units[k]
		switch {
		case k == "days":
			d.days = int(n)
		case known:
			d.rest += time.Duration(n) * unit
		default:
			return d, fmt.Errorf("there is no %s in a duration, use days, hours, minutes, seconds or milliseconds", k)
		}
	}
	return d, nil
}

// number reads a JSON number.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}
