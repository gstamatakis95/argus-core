// The days that words such as "last week" or "two days ago" stand for in a text, counted from the day it speaks from.

package knowledge

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// Spoken is a time as a text says it, and the days it stands for: a date, a month 2023-05, a year 2022, or
// "2023-05-15 to 2023-05-21".
type Spoken struct {
	Phrase string
	Days   string
}

// spokenRe finds times that are counted from the day of the text and mean the same to everybody. "This Friday", "next
// Friday" and "a few weeks ago" are not among them.
var spokenRe = regexp.MustCompile(`(?i)\b(?:(?:last|past) (?:monday|tuesday|wednesday|thursday|friday|saturday|` +
	`sunday|weekend)|(?:last|next) (?:week|month|year)|the (?:week|month) before last|yesterday|tomorrow|` +
	`(?:\d+|an?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) (?:day|week|month|year)s? ago)\b`)

// agoRe is a time ago with its unit.
var agoRe = regexp.MustCompile(`^(.+) (day|week|month|year)s? ago$`)

// cueRe is a word before a time that does not move its first day.
var cueRe = regexp.MustCompile(`^(?:since|on|in|during|over|at) `)

// SpokenDays lists the times said in a text that are counted from its day (YYYY-MM-DD), each once, in their order.
// People who say "two weeks ago" mean about that week, so it stands for the week, and months and years likewise.
func SpokenDays(text, refDate string) []Spoken {
	ref, err := time.Parse("2006-01-02", refDate[:min(10, len(refDate))])
	if err != nil {
		return nil
	}
	var out []Spoken
	for _, phrase := range spokenRe.FindAllString(text, -1) {
		low := strings.ToLower(phrase)
		days := DateValue(low, refDate)
		if m := agoRe.FindStringSubmatch(low); m != nil && m[2] != "day" {
			days = around(shift(ref, -count(m[1]), m[2]), m[2])
		}
		again := slices.ContainsFunc(out, func(x Spoken) bool { return strings.EqualFold(x.Phrase, phrase) })
		if days != low && !again {
			out = append(out, Spoken{Phrase: phrase, Days: days})
		}
	}
	return out
}

// around is the week, month or year that a day is in.
func around(d day, unit string) string {
	switch unit {
	case "week":
		d = d.AddDate(0, 0, -weekday(d))
		return daysText(d, d.AddDate(0, 0, 7))
	case "month":
		return d.Format("2006-01")
	}
	return d.Format("2006")
}

// SpokenStart is the first day of a phrase that is nothing but a time counted from the day of its text, such as "last
// week" or "since last Friday". It is empty for any other phrase. Two weeks ago is that very day, as Resolve has it.
func SpokenStart(phrase, refDate string) string {
	low := strings.ToLower(strings.Join(strings.Fields(strings.Trim(phrase, " .,!?")), " "))
	low = cueRe.ReplaceAllString(low, "")
	if spokenRe.FindString(low) != low || low == "" {
		return ""
	}
	first, _, _ := strings.Cut(DateValue(low, refDate), " to ")
	for len(first) < len("2006-01-02") {
		first += "-01"
	}
	if _, err := time.Parse("2006-01-02", first); err != nil {
		return ""
	}
	return first
}
