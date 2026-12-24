// The value of a date attribute that is said in words, "last Friday" or "two weeks ago", read against the day of its
// source.

package knowledge

import (
	"regexp"
	"strings"
	"time"
)

var (
	// weekdayRe is a day of the week or a weekend, counted from the day of the source.
	weekdayRe = regexp.MustCompile(`^(?:on )?(?:(last|this past|past|this|next) )?` +
		`(monday|tuesday|wednesday|thursday|friday|saturday|sunday|weekend)$`)
	// leadRe are the words before a time that do not move it.
	leadRe = regexp.MustCompile(`^(?:(?:on|in|during|over|at) )?(?:the )?`)
	// movesRe is a word that gives a time another meaning on every day it is read.
	movesRe = regexp.MustCompile(`(?i)\b(?:last|next|this|past|ago|yesterday|today|tonight|tomorrow)\b`)
)

// TextValue is DateValue for an attribute that holds any text: only a time counted from the day of the source is turned
// into a date, so "Friday" as the day of a weekly meeting stays.
func TextValue(value, refDate string) string {
	if !movesRe.MatchString(value) {
		return value
	}
	return DateValue(value, refDate)
}

// DateValue is the date that a value says in words, relative to the day of its source (YYYY-MM-DD). A day becomes a
// date, a month 2023-05, a year 2022, and any other stretch the days it begins and ends. A value that is no time, or
// says more than a time, stays as it is.
func DateValue(value, refDate string) string {
	ref, err := time.Parse("2006-01-02", refDate[:min(10, len(refDate))])
	text := strings.ToLower(strings.Join(strings.Fields(strings.Trim(value, " .,!?")), " "))
	if err != nil || text == "" {
		return value
	}
	if _, ok := normDate(strings.TrimSpace(value)); ok {
		return value
	}
	if m := weekdayRe.FindStringSubmatch(text); m != nil {
		return daysText(weekdayOf(m[1], m[2], ref))
	}
	for _, t := range allMatches(tExpr, text) {
		if t.end() != len([]rune(text)) || leadRe.ReplaceAllString(string([]rune(text)[:t.start()]), "") != "" {
			continue
		}
		if a, b, ok := period(t, ref, false); ok {
			return daysText(a, b)
		}
	}
	return value
}

// weekdayOf is the day, or the two days of a weekend, that a word such as "last" picks. Without a word it is the one
// that just was, as in a story told afterwards.
func weekdayOf(which, name string, ref day) (day, day) {
	days := 1
	at := map[string]int{"monday": 0, "tuesday": 1, "wednesday": 2, "thursday": 3, "friday": 4, "saturday": 5,
		"sunday": 6, "weekend": 5}[name]
	if name == "weekend" {
		days = 2
	}
	back := (weekday(ref) - at + 7) % 7
	switch {
	case which == "next":
		back -= 7
	case which == "this" && back > 0:
		back -= 7
	case which != "this" && back < days && (which != "" || name == "weekend"):
		back += 7
	}
	a := ref.AddDate(0, 0, -back)
	return a, a.AddDate(0, 0, days)
}

// daysText writes the days from a up to and without b in the shortest exact form.
func daysText(a, b day) string {
	switch {
	case b.Equal(a.AddDate(0, 0, 1)):
		return iso(a)
	case a.Day() == 1 && b.Equal(shiftMonths(a, 1)):
		return a.Format("2006-01")
	case a.YearDay() == 1 && b.Equal(shiftMonths(a, 12)):
		return a.Format("2006")
	}
	return iso(a) + " to " + iso(b.AddDate(0, 0, -1))
}
