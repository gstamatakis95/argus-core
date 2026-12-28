// Reading the time a question is about. A question can name a time on either axis: "which plan was Acme on in March" is
// about the world (valid time), "what did we believe in March" about our own knowledge (transaction time), and both can
// appear in one question. The expressions are found, turned into dates relative to today and given an axis by rules
// only, the same answer every time.

package ask

import (
	"cmp"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

var monthNames = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
	"october", "november", "december"}

// months maps month names and abbreviations to their number.
var months = func() map[string]int {
	m := map[string]int{}
	for i, n := range monthNames {
		m[n] = i + 1
		m[n[:3]] = i + 1
	}
	m["sept"] = 9
	return m
}()

// monthAlt is the alternation of month words, longest first.
var monthAlt = func() string {
	ks := make([]string, 0, len(months))
	for k := range months {
		ks = append(ks, k)
	}
	sort.SliceStable(ks, func(i, j int) bool {
		if len(ks[i]) != len(ks[j]) {
			return len(ks[i]) > len(ks[j])
		}
		return ks[i] < ks[j]
	})
	return strings.Join(ks, "|")
}()

var numWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12}

var ordWords = map[string]int{"first": 1, "1st": 1, "second": 2, "2nd": 2, "third": 3, "3rd": 3, "fourth": 4,
	"4th": 4}

var (
	beliefRe = regexp.MustCompile(`(?i)\b(?:we|you|the (?:system|graph|knowledge base|record|records|agents?))\s+` +
		`(?:\w+\s+)?(?:believe[ds]?|know|knew|known|think|thought|understand|understood|record(?:ed)?|` +
		`say|said|show(?:ed)?|assumed?)\b|` +
		`\bthe (?:system|graph|knowledge base|record|records|agents?)\s+(?:\w+\s+)?(?:ha[ds]|have|held|hold)\b|` +
		`\b(?:we|you)\s+(?:\w+\s+)?(?:ha[ds]|have|held|hold)\b[^.?!]*?\b(?:down as|` +
		`in (?:the|our) (?:graph|system|knowledge base|records?))\b|` +
		`\b(?:believed|on record|recorded|as (?:we )?(?:knew|known|understood|recorded)|as known)\b|` +
		`\b(?:our|the system'?s?) (?:knowledge|records?|understanding|beliefs?|view)\b`)
	changesRe = regexp.MustCompile(`(?i)\bwhat(?:'s| is| was| has| have)?\s+(?:been\s+)?(?:changed|corrected|` +
		`updated|learned|learnt|added)\b|\bwhat(?:'s| is| was| has been| have been)\s+new\b|` +
		`\bwhat\s+new\s+(?:facts?|knowledge|entit(?:y|ies))\b|` +
		`\bwhat (?:did|have) we (?:learn(?:ed|t)?|correct(?:ed)?|add(?:ed)?|chang(?:e|ed))\b|\bwhat changed\b`)
	historyRe = regexp.MustCompile(`(?i)\b(?:history|over time|timeline|evolv\w+|chang(?:e|ed|es|ing) over|` +
		`how (?:did|has|have) .{1,60} chang(?:e|ed)|every (?:value|plan|change)|all the (?:values|changes)|` +
		`ever (?:been|had|on|use[ds]?))\b`)
	// leadRe takes the words before a time apart: how the question looks at it, and which end of it is meant.
	leadRe = regexp.MustCompile(`(?i)(?:\b(since|after|before|until|till|up to|by|as of|from)\s+)?(?:the\s+)?` +
		`(?:\b(end of|start of|beginning of|early|late)\s+)?(?:the\s+)?$`)
	isoDayRe   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	isoMonthRe = regexp.MustCompile(`\b((?:19|20)\d{2})-(0[1-9]|1[0-2])\b`)
	dayMonRe   = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?(` + monthAlt +
		`)\b\.?(?:\s*,?\s*(\d{4}))?`)
	monDayRe  = regexp.MustCompile(`(?i)\b(` + monthAlt + `)\b\.?\s+(\d{1,2})(?:st|nd|rd|th)?(?:\s*,?\s*(\d{4}))?`)
	monthRe   = regexp.MustCompile(`(?i)\b(?:(last|this|next)\s+)?(` + monthAlt + `)\b\.?(?:\s+(?:of\s+)?(\d{4}))?`)
	quarterRe = regexp.MustCompile(`(?i)\b(?:Q([1-4])|(first|second|third|fourth|1st|2nd|3rd|4th)\s+quarter)` +
		`(?:\s+(?:of\s+)?(\d{4}))?\b`)
	relUnitRe = regexp.MustCompile(`(?i)\b(last|this|previous|past|next)\s+(week|month|quarter|year)\b`)
	relManyRe = regexp.MustCompile(`(?i)\b(last|previous|past|next)\s+(` + countAlt +
		`)\s+(day|week|month|quarter|year)s?\b`)
	agoRe     = regexp.MustCompile(`(?i)\b(` + countAlt + `)\s+(day|week|month|quarter|year)s?\s+ago\b`)
	nextDayRe = regexp.MustCompile(`(?i)\b(yesterday|tomorrow)\b`)
	yearRe    = regexp.MustCompile(`(?i)\b(?:in|during|of|for|since|before|after|by|until|from|between|early|late)\s+` +
		`((?:19|20)\d{2})\b`)
	toYearRe = regexp.MustCompile(`(?i)(?:\b(?:and|to|through|until|till)\s+|[-–]\s*)((?:19|20)\d{2})\b`)
	tailRe   = regexp.MustCompile(`^-\d`)
	nowRe    = regexp.MustCompile(`(?i)\b(?:today|right now|now|currently|at present|presently|` +
		`at the moment|these days)\b`)
	abbrCtxRe  = regexp.MustCompile(`(?i)\b(?:in|of|since|during|until|by|before|after|from|to|between)\s+$`)
	mayDayRe   = regexp.MustCompile(`(?i)\b(?:on|since|until|till|by|before|after|from|to|between|and)\s+(?:the\s+)?$`)
	abbrevWord = map[string]bool{"mar": true, "jan": true, "dec": true, "sep": true, "oct": true, "nov": true,
		"aug": true, "jul": true, "jun": true, "apr": true, "feb": true, "sept": true}
)

// countAlt is the alternation of the numbers that a stretch of time is given in.
const countAlt = `\d{1,3}|a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve`

// day is a calendar day.
type day = time.Time

// date makes a day.
func date(y, m, d int) day {
	return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
}

// validDate makes a day only when it exists.
func validDate(y, m, d int) (day, bool) {
	t := date(y, m, d)
	return t, t.Day() == d && int(t.Month()) == m && t.Year() == y
}

// timeRef is one time expression: the half-open range of days [start, end) it names and where it is.
type timeRef struct {
	Start, End day
	Label      string
	Span       [2]int
	Now        bool
	Lead       string // how the question looks at it, such as since or before
	Edge       string // which part of it is meant, such as end of or early
	First      string // the labels of both ends, for a range of two expressions
	Last       string
	in         naming // the same expression in another year, nil when its words give the year
}

// naming is what an expression without a year names in a year: the range of days and its label.
type naming func(year int) (day, day, string)

// inYear is the expression in another year.
func (r timeRef) inYear(y int) timeRef {
	r.Start, r.End, r.Label = r.in(y)
	return r
}

// cut narrows the expression to its first or last day when only that end is meant, and to its first or last third when
// the question says early or late.
func (r timeRef) cut() timeRef {
	switch r.Edge {
	case "end of":
		r.Start, r.Label = r.End.AddDate(0, 0, -1), "the end of "+r.Label
	case "start of", "beginning of":
		r.End, r.Label = r.Start.AddDate(0, 0, 1), "the start of "+r.Label
	case "early":
		r.End, r.Label = r.third(r.Start, 1), "early "+r.Label
	case "late":
		r.Start, r.Label = r.third(r.End, -1), "late "+r.Label
	}
	return r
}

// third moves a day by a third of the expression, ahead or back: four months for a year, one month for a quarter, ten
// days for a month.
func (r timeRef) third(d day, sign int) day {
	months := (r.End.Year()-r.Start.Year())*12 + int(r.End.Month()) - int(r.Start.Month())
	if months >= 3 {
		return shiftMonths(d, sign*months/3)
	}
	days := int(r.End.Sub(r.Start).Hours()) / 24
	return d.AddDate(0, 0, sign*max(1, days/3))
}

// point tells whether the range is one day.
func (r timeRef) point() bool {
	return r.End.Sub(r.Start) == 24*time.Hour
}

// fmtDay writes a day as 1 Mar 2026.
func fmtDay(d day) string {
	return fmt.Sprintf("%d %s %d", d.Day(), d.Month().String()[:3], d.Year())
}

// monthRange is the month of a day as [first, first of next).
func monthRange(y, m int) (day, day) {
	return date(y, m, 1), date(y, m, 1).AddDate(0, 1, 0)
}

// shiftMonths moves a day by n months, keeping the day within the month.
func shiftMonths(d day, n int) day {
	k := d.Year()*12 + int(d.Month()) - 1 + n
	y, m := k/12, k%12
	if m < 0 {
		y, m = y-1, m+12
	}
	last := date(y, m+1, 1).AddDate(0, 1, -1).Day()
	return date(y, m+1, min(d.Day(), last))
}

// quarterRange is a quarter as [first day, first day of the next).
func quarterRange(y, q int) (day, day) {
	a := date(y, 3*q-2, 1)
	return a, shiftMonths(a, 3)
}

// finder collects the expressions of one text without overlaps.
type finder struct {
	text  string
	today day
	out   []timeRef
	taken [][2]int
}

// free tells whether a span overlaps nothing taken.
func (f *finder) free(a, b int) bool {
	for _, t := range f.taken {
		if b > t[0] && a < t[1] {
			return false
		}
	}
	return true
}

// add records an expression with the lead words in front of it.
func (f *finder) add(a, b int, r timeRef) {
	m := leadRe.FindStringSubmatch(f.text[max(0, a-40):a])
	r.Span, r.Edge = [2]int{a, b}, strings.ToLower(m[2])
	r.Lead = cmp.Or(strings.ToLower(m[1]), r.Lead)
	f.taken = append(f.taken, r.Span)
	f.out = append(f.out, r)
}

// addNamed records an expression that can have a year in its text. Without one it is of the year y.
func (f *finder) addNamed(a, b int, year string, y int, in naming) {
	r := timeRef{in: in}
	if year != "" {
		y, _ = strconv.Atoi(year)
	}
	if r = r.inYear(y); year != "" {
		r.in = nil
	}
	f.add(a, b, r)
}

// addDay records a day.
func (f *finder) addDay(a, b int, d day) {
	f.add(a, b, timeRef{Start: d, End: d.AddDate(0, 0, 1), Label: fmtDay(d)})
}

// yearFor is the year meant by a month without one: the latest that is not in the future ("last": strictly
// before this month, "next": the next one).
func (f *finder) yearFor(month, dd int, word string) int {
	y := f.today.Year()
	tm, td := int(f.today.Month()), f.today.Day()
	switch strings.ToLower(word) {
	case "next":
		if month > tm || (month == tm && dd > td) {
			return y
		}
		return y + 1
	case "last":
		if month < tm {
			return y
		}
		return y - 1
	case "this":
		return y
	}
	if month < tm || (month == tm && dd <= td) {
		return y
	}
	return y - 1
}

// group returns a submatch, empty when it did not take part.
func group(text string, m []int, i int) string {
	if m[2*i] < 0 {
		return ""
	}
	return text[m[2*i]:m[2*i+1]]
}

// findTimes finds every time expression in the text, left to right, without overlaps. Two that are the ends of one
// range are one expression.
func findTimes(text string, today day) []timeRef {
	f := &finder{text: text, today: today}
	f.isoDays()
	f.isoMonths()
	f.dayMonths()
	f.quarters()
	f.monthsOf()
	f.relMany()
	f.relUnits()
	f.agos()
	f.nextDays()
	f.years()
	for _, m := range nowRe.FindAllStringIndex(text, -1) {
		if f.free(m[0], m[1]) {
			f.add(m[0], m[1], timeRef{Start: today, End: today.AddDate(0, 0, 1), Label: "now", Now: true})
		}
	}
	return f.ranges()
}

// isoDays finds 2026-03-01.
func (f *finder) isoDays() {
	for _, m := range isoDayRe.FindAllStringSubmatchIndex(f.text, -1) {
		y, _ := strconv.Atoi(group(f.text, m, 1))
		mo, _ := strconv.Atoi(group(f.text, m, 2))
		dd, _ := strconv.Atoi(group(f.text, m, 3))
		if d, ok := validDate(y, mo, dd); ok {
			f.addDay(m[0], m[1], d)
		}
	}
}

// isoMonths finds 2026-03.
func (f *finder) isoMonths() {
	for _, m := range isoMonthRe.FindAllStringSubmatchIndex(f.text, -1) {
		if f.free(m[0], m[1]) && !tailRe.MatchString(f.text[m[1]:]) && !strings.HasSuffix(f.text[:m[0]], "-") {
			mo, _ := strconv.Atoi(group(f.text, m, 2))
			f.addNamed(m[0], m[1], group(f.text, m, 1), 0, monthIn(mo))
		}
	}
}

// monthIn names a month in a year.
func monthIn(month int) naming {
	return func(y int) (day, day, string) {
		a, b := monthRange(y, month)
		return a, b, fmt.Sprintf("%s %d", time.Month(month), y)
	}
}

// dayMonths finds 1 March 2026 and March 1st, 2026.
func (f *finder) dayMonths() {
	for _, p := range []struct {
		re              *regexp.Regexp
		dayG, monG, yrG int
		guard           bool
	}{{dayMonRe, 1, 2, 3, false}, {monDayRe, 2, 1, 3, true}} {
		for _, m := range p.re.FindAllStringSubmatchIndex(f.text, -1) {
			dayEnd := m[2*p.dayG+1]
			if p.guard && group(f.text, m, p.yrG) == "" && m[1] < len(f.text) && isDigit(f.text[m[1]]) {
				continue
			}
			if p.guard && dayEnd < len(f.text) && isDigit(f.text[dayEnd]) {
				continue
			}
			if !f.free(m[0], m[1]) || f.isVerb(m, p.dayG, p.monG, p.yrG) {
				continue
			}
			mon, yr := months[strings.ToLower(group(f.text, m, p.monG))], group(f.text, m, p.yrG)
			dd, _ := strconv.Atoi(group(f.text, m, p.dayG))
			y := f.yearFor(mon, dd, "")
			if yr != "" {
				y, _ = strconv.Atoi(yr)
			}
			if _, ok := validDate(y, mon, dd); ok {
				f.addNamed(m[0], m[1], yr, y, func(y int) (day, day, string) {
					d := date(y, mon, dd)
					return d, d.AddDate(0, 0, 1), fmtDay(d)
				})
			}
		}
	}
}

// isVerb tells whether the month of a day is the verb: "which of the 2 may have changed" names no day. A small "may"
// is the month after a word such as "on", in an ordinal such as "2nd may", or with a year.
func (f *finder) isVerb(m []int, dayG, monG, yrG int) bool {
	after := f.text[m[2*dayG+1]:m[1]]
	ordinal := after != "" && unicode.IsLetter(rune(after[0]))
	return group(f.text, m, monG) == "may" && group(f.text, m, yrG) == "" && !ordinal &&
		!mayDayRe.MatchString(f.text[:m[0]])
}

// isDigit tells whether a byte is an ASCII digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// monthsOf finds March, last March and March 2026, "may" the verb and lone lower-case abbreviations are skipped.
func (f *finder) monthsOf() {
	for _, m := range monthRe.FindAllStringSubmatchIndex(f.text, -1) {
		raw, mod, yr := group(f.text, m, 2), group(f.text, m, 1), group(f.text, m, 3)
		word := strings.ToLower(raw)
		if !f.free(m[0], m[1]) || (mod == "" && yr == "" && f.doubtful(raw, m[0])) {
			continue
		}
		y := f.yearFor(months[word], 1, mod)
		if mod != "" && yr == "" {
			yr = strconv.Itoa(y)
		}
		f.addNamed(m[0], m[1], yr, y, monthIn(months[word]))
	}
}

// doubtful tells whether a word is more likely no month: "may", and small abbreviations such as "mar", unless the words
// before it lead to a time.
func (f *finder) doubtful(raw string, at int) bool {
	word := strings.ToLower(raw)
	if word != "may" && (!abbrevWord[word] || raw != word) {
		return false
	}
	return !abbrCtxRe.MatchString(f.text[:at]) && (word != "may" || !strings.HasSuffix(f.text[:at], "for ")) &&
		!f.closesRange(at)
}

// quarters finds Q2, the second quarter and Q2 2026.
func (f *finder) quarters() {
	for _, m := range quarterRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		q := ordWords[strings.ToLower(group(f.text, m, 2))]
		if g := group(f.text, m, 1); g != "" {
			q, _ = strconv.Atoi(g)
		}
		y := f.today.Year()
		if a, _ := quarterRange(y, q); a.After(f.today) {
			y--
		}
		f.addNamed(m[0], m[1], group(f.text, m, 3), y, func(y int) (day, day, string) {
			a, b := quarterRange(y, q)
			return a, b, fmt.Sprintf("Q%d %d", q, y)
		})
	}
}

// relUnits finds last week, this month, next quarter and last year.
func (f *finder) relUnits() {
	t := f.today
	for _, m := range relUnitRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		word, n := strings.ToLower(group(f.text, m, 1)), -1
		switch word {
		case "this":
			n = 0
		case "next":
			n = 1
		default:
			word = "last"
		}
		r := timeRef{}
		switch strings.ToLower(group(f.text, m, 2)) {
		case "week":
			r.Start = t.AddDate(0, 0, 7*n-(int(t.Weekday())+6)%7)
			r.End, r.Label = r.Start.AddDate(0, 0, 7), word+" week (from "+fmtDay(r.Start)+")"
		case "month":
			a := shiftMonths(date(t.Year(), int(t.Month()), 1), n)
			r.Start, r.End, r.Label = monthIn(int(a.Month()))(a.Year())
		case "quarter":
			a := shiftMonths(date(t.Year(), int(t.Month()), 1), 3*n)
			q := (int(a.Month())-1)/3 + 1
			r.Start, r.End = quarterRange(a.Year(), q)
			r.Label = fmt.Sprintf("Q%d %d", q, a.Year())
		default:
			r = yearRef(t.Year() + n)
		}
		f.add(m[0], m[1], r)
	}
}

// yearRef is a whole year.
func yearRef(y int) timeRef {
	return timeRef{Start: date(y, 1, 1), End: date(y+1, 1, 1), Label: strconv.Itoa(y)}
}

// count reads a number in digits or as a word.
func count(w string) int {
	if n, err := strconv.Atoi(w); err == nil {
		return n
	}
	return numWords[strings.ToLower(w)]
}

// shift moves a day by n units.
func shift(d day, n int, unit string) day {
	switch strings.ToLower(unit) {
	case "day":
		return d.AddDate(0, 0, n)
	case "week":
		return d.AddDate(0, 0, 7*n)
	case "quarter":
		return shiftMonths(d, 3*n)
	case "year":
		return shiftMonths(d, 12*n)
	}
	return shiftMonths(d, n)
}

// relMany finds the last 3 months, which reach until now, and the next two weeks. "The last 3 months of 2025" are not
// read.
func (f *finder) relMany() {
	for _, m := range relManyRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) || strings.HasPrefix(f.text[m[1]:], " of ") {
			continue
		}
		n, unit := count(group(f.text, m, 2)), group(f.text, m, 3)
		r := timeRef{Start: f.today, End: shift(f.today, n, unit).AddDate(0, 0, 1),
			Label: "the " + strings.ToLower(f.text[m[0]:m[1]])}
		if !strings.EqualFold(group(f.text, m, 1), "next") {
			r.Start, r.End, r.Lead = shift(f.today, -n, unit), f.today.AddDate(0, 0, 1), "since"
			r.Label = fmtDay(r.Start)
		}
		f.add(m[0], m[1], r)
	}
}

// agos finds two weeks ago and three months ago.
func (f *finder) agos() {
	for _, m := range agoRe.FindAllStringSubmatchIndex(f.text, -1) {
		if f.free(m[0], m[1]) {
			f.addDay(m[0], m[1], shift(f.today, -count(group(f.text, m, 1)), group(f.text, m, 2)))
		}
	}
}

// nextDays finds yesterday and tomorrow.
func (f *finder) nextDays() {
	for _, m := range nextDayRe.FindAllStringIndex(f.text, -1) {
		if f.free(m[0], m[1]) {
			n := 1
			if strings.EqualFold(f.text[m[0]:m[1]], "yesterday") {
				n = -1
			}
			f.addDay(m[0], m[1], f.today.AddDate(0, 0, n))
		}
	}
}

// years finds "in 2025" and the like, and the year that ends a range. The year alone is the expression.
func (f *finder) years() {
	for _, re := range []*regexp.Regexp{yearRe, toYearRe} {
		for _, m := range re.FindAllStringSubmatchIndex(f.text, -1) {
			rest := f.text[m[1]:min(len(f.text), m[1]+5)]
			part := tailRe.MatchString(rest) && !toYearRe.MatchString(rest)
			if part || !f.free(m[2], m[3]) || (re == toYearRe && !f.closesRange(m[2])) {
				continue
			}
			y, _ := strconv.Atoi(group(f.text, m, 1))
			f.add(m[2], m[3], yearRef(y))
		}
	}
}

// endInstant is the last microsecond before a day begins, as the store writes instants.
func endInstant(d day) string {
	return d.Add(-time.Microsecond).Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// startInstant is the first instant of a day.
func startInstant(d day) string {
	return d.Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// isoDay writes a day as 2026-03-01.
func isoDay(d day) string {
	return d.Format("2006-01-02")
}

// TimeScope is a day or a period on one time axis. At is the day or instant, From and To are the ends of a period.
type TimeScope struct {
	At     loose.Text `json:"at"`
	From   loose.Text `json:"from"`
	To     loose.Text `json:"to"`
	Label  string     `json:"label"`
	Source string     `json:"source"`
}

// QuestionTime is what a question says about time: when in the world, as known when, what kind of answer it wants, the
// parts of the text that say so and the words that look like a time and could not be read. Valid and Known are nil when
// the question does not say.
type QuestionTime struct {
	Valid  *TimeScope
	Known  *TimeScope
	Intent string
	Spans  [][2]int
	Unread []string
}

// Where a time scope comes from: the words of the question, the person's own choice, the time bar of the screen, the
// day knowledge is read at when the question names no day in the world, or nowhere.
const (
	sourceQuestion = "question"
	sourcePerson   = "you"
	sourceTimeBar  = "time bar"
	sourceSameDay  = "same day as the knowledge"
	sourceDefault  = "default"
)

// ReadTime is the time scope of a question: valid (a day "at", or a period "from"/"to"), known (an instant
// "at", and "from" for a question about changes), the intent (lookup, history or changes) and the spans read.
func ReadTime(question string, today day) QuestionTime {
	refs := findTimes(question, today)
	belief, changes := beliefRe.FindStringIndex(question), changesRe.FindStringIndex(question)
	intent := "lookup"
	if changes != nil {
		intent = "changes"
	} else if historyRe.MatchString(question) {
		intent = "history"
	}
	txIdx := txRef(refs, belief, changes)
	out := QuestionTime{Intent: intent, Unread: unreadTimes(question, refs)}
	for _, r := range refs {
		out.Spans = append(out.Spans, r.Span)
	}
	tomorrow := today.AddDate(0, 0, 1)
	if txIdx >= 0 {
		out.Known = knownOf(refs[txIdx], changes != nil, intent, tomorrow)
	}
	var valid []timeRef
	explicitNow := false
	for i, r := range refs {
		if i == txIdx {
			continue
		}
		if r.Now {
			explicitNow = true
			continue
		}
		valid = append(valid, r)
	}
	switch {
	case len(valid) > 0:
		v, hist := validOf(valid[0])
		out.Valid = v
		if hist && intent == "lookup" {
			out.Intent = "history"
		}
	case explicitNow:
		out.Valid = &TimeScope{Label: "now", Source: sourceQuestion}
	}
	return out
}

// txRef picks the expression about our knowledge: with belief or change words, the dated one nearest them.
func txRef(refs []timeRef, belief, changes []int) int {
	cue := belief
	if cue == nil {
		cue = changes
	}
	if cue == nil {
		return -1
	}
	best, bestD := -1, 0
	for i, r := range refs {
		if r.Now {
			continue
		}
		d := min(abs(r.Span[0]-cue[0]), abs(r.Span[1]-cue[0]))
		if best < 0 || d < bestD || (d == bestD && r.Span[0] < refs[best].Span[0]) {
			best, bestD = i, d
		}
	}
	return best
}

// abs is the absolute value.
func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// knownOf is the moment of knowledge an expression names.
func knownOf(r timeRef, changes bool, intent string, tomorrow day) *TimeScope {
	since := r.Lead == "since" || r.Lead == "after" || r.Lead == "from"
	if (changes || since) && intent == "changes" {
		return changeWindow(r, since, tomorrow)
	}
	r = r.cut()
	switch {
	case changes || since:
		var at string
		if r.End.Before(tomorrow) {
			at = endInstant(r.End)
		}
		return &TimeScope{At: loose.Text(at), Label: "after " + r.Label, Source: sourceQuestion}
	case r.Lead == "before":
		return &TimeScope{At: loose.Text(endInstant(r.Start)), Label: "just before " + r.Label, Source: sourceQuestion}
	case !r.End.Before(tomorrow):
		return &TimeScope{Label: "now", Source: sourceQuestion}
	}
	label := "at the end of " + cmp.Or(r.Last, r.Label)
	switch {
	case r.point() && r.Edge != "":
		label = "at " + r.Label
	case r.point():
		label = "on " + r.Label
	}
	return &TimeScope{At: loose.Text(endInstant(r.End)), Label: label, Source: sourceQuestion}
}

// changeWindow is the window of knowledge a question about changes names.
func changeWindow(r timeRef, since bool, tomorrow day) *TimeScope {
	if r.Lead != "" || r.Edge == "early" || r.Edge == "late" {
		r = r.cut()
	}
	switch r.Lead {
	case "after":
		return &TimeScope{From: loose.Text(startInstant(r.End)), Label: "after " + r.Label, Source: sourceQuestion}
	case "before":
		return &TimeScope{At: loose.Text(endInstant(r.Start)), Label: "before " + r.Label,
			Source: sourceQuestion}
	}
	var at string
	label := "during " + r.Label
	if !r.End.Before(tomorrow) || since {
		label = "since " + cmp.Or(r.First, r.Label)
	}
	if r.End.Before(tomorrow) && !since {
		at = endInstant(r.End)
	}
	return &TimeScope{From: loose.Text(startInstant(r.Start)), At: loose.Text(at), Label: label, Source: sourceQuestion}
}

// validOf is the day or period in the world an expression names, and whether it opens a history ("since").
func validOf(r timeRef) (*TimeScope, bool) {
	r = r.cut()
	switch r.Lead {
	case "since", "after", "from":
		from := r.Start
		if r.Lead == "after" {
			from = r.End
		}
		return &TimeScope{From: loose.Text(isoDay(from)), Label: "since " + r.Label, Source: sourceQuestion}, true
	case "before", "until", "till", "up to", "by":
		d := r.End.AddDate(0, 0, -1)
		if r.Lead == "before" {
			d = r.Start.AddDate(0, 0, -1)
		}
		label := r.Label
		if !r.point() || r.Lead == "before" {
			label = "at the end of " + r.Label
			if r.Lead == "before" {
				label = "just before " + r.Label
			}
		}
		return &TimeScope{At: loose.Text(isoDay(d)), Label: label, Source: sourceQuestion}, false
	}
	if r.point() {
		return &TimeScope{At: loose.Text(isoDay(r.Start)), Label: r.Label, Source: sourceQuestion}, false
	}
	return &TimeScope{From: loose.Text(isoDay(r.Start)), To: loose.Text(isoDay(r.End)), Label: r.Label,
		Source: sourceQuestion}, false
}
