// Ranges of time in a question ("between March and May", "from 2023 to 2025"): two expressions that are read as one.
// Also the words that look like a time and could not be read, which the answer mentions.

package ask

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// edgeAlt are the words between a preposition and a time that name one of its ends.
const edgeAlt = `(?:the\s+)?(?:(?:end|start|beginning)\s+of\s+|early\s+|late\s+)?(?:the\s+)?$`

var (
	betweenRe = regexp.MustCompile(`(?i)\bbetween\s+` + edgeAlt)
	linkRe    = regexp.MustCompile(`(?i)^(?:\s*,?\s+(and|to|through|until|till|up to)\s+|\s*[-–]\s*)` + edgeAlt)
	// fromDayRe is the first day of "from 3 to 5 March", which shares the month of the last.
	fromDayRe = regexp.MustCompile(`(?i)\b(?:between|from)\s+(?:the\s+)?(\d{1,2})(?:st|nd|rd|th)?` +
		`(?:\s+(?:and|to|until|till)\s+|\s*[-–]\s*)(?:the\s+)?$`)
	unreadRe = regexp.MustCompile(`(?i)(?:\bon\s+)?\b\d{1,2}(?:/\d{1,2}/(?:\d{4}|\d{2})|\.\d{1,2}\.(?:19|20)\d{2})\b|` +
		`\b(?:on|since|until|before|after|by|last|this|next)\s+(?:mon|tues|wednes|thurs|fri|satur|sun)day\b|` +
		`\b(?:in|during|since|last|this|next)\s+(?:the\s+)?(?:spring|summer|autumn|winter|weekend|decade)\b|` +
		`\b(?:last|past|previous|next)\s+(?:few|couple of|several|` + countAlt + `)\s+` +
		`(?:day|week|month|quarter|year|decade)s?\b|` +
		`\bin\s+(?:` + countAlt + `)\s+(?:day|week|month|quarter|year)s\b|` +
		`\b(?:few|couple of|several)\s+(?:day|week|month|quarter|year)s\s+ago\b|\b(?:last night|tonight)\b`)
)

// links tells whether the words between an expression and a place in the text make a range of both: "March to May",
// and "March and May" behind "between".
func (f *finder) links(a timeRef, at int) bool {
	if at < a.Span[1] || a.First != "" || !slices.Contains([]string{"", "from", "since", "after"}, a.Lead) {
		return false
	}
	m := linkRe.FindStringSubmatch(f.text[a.Span[1]:at])
	return m != nil && (!strings.EqualFold(m[1], "and") || betweenRe.MatchString(f.text[:a.Span[0]]))
}

// closesRange tells whether what stands at a place in the text would be the second end of a range.
func (f *finder) closesRange(at int) bool {
	return slices.ContainsFunc(f.out, func(a timeRef) bool { return f.links(a, at) })
}

// ranges puts the expressions in the order of the text and joins those that are the two ends of one range.
func (f *finder) ranges() []timeRef {
	slices.SortStableFunc(f.out, func(a, b timeRef) int { return cmp.Compare(a.Span[0], b.Span[0]) })
	var out []timeRef
	for _, b := range f.out {
		n := len(out) - 1
		if n >= 0 && f.links(out[n], b.Span[0]) {
			out[n] = join(out[n], b)
		} else if a, ok := f.sameMonth(b); ok {
			out = append(out, join(a, b))
		} else {
			out = append(out, b)
		}
	}
	return out
}

// sameMonth is the first day of a range whose month is only said with the last one.
func (f *finder) sameMonth(b timeRef) (timeRef, bool) {
	m := fromDayRe.FindStringSubmatchIndex(f.text[:b.Span[0]])
	if m == nil || !b.point() || b.Now {
		return timeRef{}, false
	}
	n, _ := strconv.Atoi(group(f.text, m, 1))
	if n < 1 || n >= b.Start.Day() {
		return timeRef{}, false
	}
	d := date(b.Start.Year(), int(b.Start.Month()), n)
	return timeRef{Start: d, End: d.AddDate(0, 0, 1), Label: fmtDay(d), Span: [2]int{m[2], m[3]}}, true
}

// join is the range from the start of one expression to the end of another. One that ends now is open.
func join(a, b timeRef) timeRef {
	span := [2]int{a.Span[0], b.Span[1]}
	if b.Now {
		a.Span, a.Lead = span, cmp.Or(a.Lead, "since")
		return a
	}
	a, b = sameYears(a, b)
	a, b = a.cut(), b.cut()
	if b.Start.Before(a.Start) {
		a, b = b, a
	}
	if a.Lead == "after" && a.End.Before(b.End) {
		a.Start, a.Label = a.End, "after "+a.Label
	}
	return timeRef{Start: a.Start, End: b.End, Label: a.Label + " to " + b.Label, First: a.Label, Last: b.Label,
		Span: span}
}

// sameYears gives an end of a range without a year the year of the other end, so that the range does not run backwards.
func sameYears(a, b timeRef) (timeRef, timeRef) {
	if a.in == nil && b.in != nil {
		if b = b.inYear(a.Start.Year()); b.Start.Before(a.Start) {
			b = b.inYear(a.Start.Year() + 1)
		}
		return a, b
	}
	if a.in == nil {
		return a, b
	}
	if b.in == nil {
		a = a.inYear(b.End.AddDate(0, 0, -1).Year())
	}
	if a.Start.After(b.Start) {
		a = a.inYear(a.Start.Year() - 1)
	}
	return a, b
}

// unreadTimes are the words of a question that look like a time and are none of the expressions read.
func unreadTimes(question string, read []timeRef) []string {
	var out []string
	for _, m := range unreadRe.FindAllStringIndex(question, -1) {
		if !slices.ContainsFunc(read, func(r timeRef) bool { return m[0] < r.Span[1] && r.Span[0] < m[1] }) {
			out = append(out, question[m[0]:m[1]])
		}
	}
	return out
}
