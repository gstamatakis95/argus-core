// Filters on a column that holds lists of texts by name, which is how the fields of a record are stored:
// {"host.name": ["web-1"], "items[].price": ["9", "12.50"]}.

package expr

import (
	"regexp"
	"strconv"
	"strings"
)

// Test is what Listed asks of the texts under a name. It holds when one of them passes.
type Test int

// The tests.
const (
	Has      Test = iota // there is any text
	Is                   // the text is one of the values, letter for letter
	Contains             // the value is in the text, letter case ignored
	From                 // the text is the value or more, as a number or a date
	UpTo                 // the text is the value or less, as a number or a date
)

// Listed tests the texts that a JSON column has under a name. Without a name it tests the texts under every name.
type Listed struct {
	Col  string
	Name string
	Test Test
	Vals []string // one of them has to pass
}

// The shapes that From and UpTo can compare. A value of another shape compares with nothing.
var (
	numeric = regexp.MustCompile(NumberShape)
	dated   = regexp.MustCompile(DateShape)
)

// NumberShape and DateShape are what a number and a date look like, for Go and for a database alike.
const (
	NumberShape = `^[-+]?[0-9]{1,40}([.][0-9]{1,40})?([eE][-+]?[0-9]{1,2})?$`
	DateShape   = `^[0-9]{4}-[0-9]{2}-[0-9]{2}`
)

// IsNumber tells whether a text is a number that From and UpTo compare as one.
func IsNumber(s string) bool { return numeric.MatchString(s) }

// IsDate tells whether a text begins with a day, which From and UpTo compare as far as the value goes: everything on
// 2026-12-03 is up to 2026-12-03.
func IsDate(s string) bool { return dated.MatchString(s) }

// Match evaluates the test against a row.
func (x Listed) Match(r Row) bool {
	m, _ := r[x.Col].(map[string]any)
	if x.Name != "" {
		return x.any(m[x.Name])
	}
	for _, texts := range m {
		if x.any(texts) {
			return true
		}
	}
	return false
}

// any tells whether one of the texts under a name passes.
func (x Listed) any(texts any) bool {
	list, _ := texts.([]any)
	for _, t := range list {
		if s, ok := t.(string); ok && x.passes(s) {
			return true
		}
	}
	return false
}

// passes tells whether a text passes for one of the values.
func (x Listed) passes(s string) bool {
	if x.Test == Has {
		return true
	}
	for _, v := range x.Vals {
		switch x.Test {
		case Is:
			if s == v {
				return true
			}
		case Contains:
			if strings.Contains(strings.ToLower(s), strings.ToLower(v)) {
				return true
			}
		default:
			if d, ok := compared(s, v); ok && (d == 0 || (d > 0) == (x.Test == From)) {
				return true
			}
		}
	}
	return false
}

// compared compares a text with a value as numbers or as dates. ok is false when they are neither.
func compared(s, v string) (int, bool) {
	switch {
	case IsNumber(v):
		if !IsNumber(s) {
			return 0, false
		}
		a, errA := strconv.ParseFloat(s, 64)
		b, errB := strconv.ParseFloat(v, 64)
		switch {
		case errA != nil || errB != nil:
			return 0, false
		case a < b:
			return -1, true
		case a > b:
			return 1, true
		}
		return 0, true
	case IsDate(v) && IsDate(s):
		return strings.Compare(s[:min(len(s), len(v))], v), true
	}
	return 0, false
}
