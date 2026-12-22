// Reading the time a question is about (the port of Python's asktime.py). A question can name a time on either
// axis: "which plan was Acme on in March" is about the world (valid time), "what did we believe in March" about
// our own knowledge (transaction time), and both can appear in one question. The expressions are found, turned
// into dates relative to today and given an axis by rules only, the same answer every time.

package ask

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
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
		`(?:\w+\s+)?(?:believe[ds]?|know|knew|think|thought|ha[ds]|have|held|hold|understand|understood|` +
		`record(?:ed)?|say|said|show(?:ed)?|assumed?)\b|\b(?:believed|on record|recorded|as (?:we )?` +
		`(?:knew|known|understood|recorded)|as known)\b|\b(?:our|the system'?s?) (?:knowledge|records?|` +
		`understanding|beliefs?|view)\b`)
	changesRe = regexp.MustCompile(`(?i)\bwhat(?:'s| is| was| has| have)?\s+(?:been\s+)?(?:changed|new|corrected|` +
		`updated|learned|learnt|added)\b|\bwhat (?:did|have) we (?:learn(?:ed|t)?|correct(?:ed)?|add(?:ed)?|` +
		`chang(?:e|ed))\b|\bwhat changed\b`)
	historyRe = regexp.MustCompile(`(?i)\b(?:history|over time|timeline|evolv\w+|chang(?:e|ed|es|ing) over|` +
		`how (?:did|has|have) .{1,60} chang(?:e|ed)|every (?:value|plan|change)|all the (?:values|changes)|` +
		`ever (?:been|had|on|use[ds]?))\b`)
	leadRe = regexp.MustCompile(`(?i)(end of|start of|beginning of|early|late|since|after|before|until|till|up to|` +
		`by|as of|from)\s+(?:the\s+)?$`)
	isoDayRe = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	dayMonRe = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?(` + monthAlt +
		`)\b\.?(?:\s*,?\s*(\d{4}))?`)
	monDayRe  = regexp.MustCompile(`(?i)\b(` + monthAlt + `)\b\.?\s+(\d{1,2})(?:st|nd|rd|th)?(?:\s*,?\s*(\d{4}))?`)
	monthRe   = regexp.MustCompile(`(?i)\b(?:(last|this|next)\s+)?(` + monthAlt + `)\b\.?(?:\s+(?:of\s+)?(\d{4}))?`)
	quarterRe = regexp.MustCompile(`(?i)\b(?:Q([1-4])|(first|second|third|fourth|1st|2nd|3rd|4th)\s+quarter)` +
		`(?:\s+(?:of\s+)?(\d{4}))?\b`)
	relUnitRe = regexp.MustCompile(`(?i)\b(last|this|previous|past)\s+(week|month|quarter|year)\b`)
	agoRe     = regexp.MustCompile(`(?i)\b(\d+|a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)` +
		`\s+(day|week|month|year)s?\s+ago\b`)
	yesterRe = regexp.MustCompile(`(?i)\byesterday\b`)
	yearRe   = regexp.MustCompile(`(?i)\b(?:in|during|of|for|since|before|after|by|until|from)\s+((?:19|20)\d{2})\b`)
	nowRe    = regexp.MustCompile(`(?i)\b(?:today|right now|now|currently|at present|presently|` +
		`at the moment|these days)\b`)
	mayCtxRe   = regexp.MustCompile(`(?i)\b(?:in|of|since|during|until|by|before|after|from|to|for)\s+$`)
	abbrCtxRe  = regexp.MustCompile(`(?i)\b(?:in|of|since|during|until|by|before|after|from|to)\s+$`)
	betweenRe  = regexp.MustCompile(`(?i)\b(?:between|from)\b`)
	abbrevWord = map[string]bool{"mar": true, "jan": true, "dec": true, "sep": true, "oct": true, "nov": true,
		"aug": true, "jul": true, "jun": true, "apr": true, "feb": true, "sept": true}
)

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

// TimeRef is one time expression: the half-open range of days [start, end) it names and where it is.
type TimeRef struct {
	Start, End day
	Label      string
	Span       [2]int
	Now        bool
	Lead       string
}

// point tells whether the range is one day.
func (r TimeRef) point() bool {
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
	out   []TimeRef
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

// add records an expression with the lead word in front of it.
func (f *finder) add(a, b int, start, end day, label string, now bool) {
	lead := ""
	if m := leadRe.FindStringSubmatch(f.text[max(0, a-22):a]); m != nil {
		lead = strings.ToLower(m[1])
	}
	f.taken = append(f.taken, [2]int{a, b})
	f.out = append(f.out, TimeRef{Start: start, End: end, Label: label, Span: [2]int{a, b}, Now: now, Lead: lead})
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

// FindTimes finds every time expression in the text, left to right, without overlaps.
func FindTimes(text string, today day) []TimeRef {
	f := &finder{text: text, today: today}
	f.isoDays()
	f.dayMonths()
	f.monthsOf()
	f.quarters()
	f.relUnits()
	f.agos()
	for _, m := range yesterRe.FindAllStringIndex(text, -1) {
		if f.free(m[0], m[1]) {
			d := today.AddDate(0, 0, -1)
			f.add(m[0], m[1], d, d.AddDate(0, 0, 1), fmtDay(d), false)
		}
	}
	f.years()
	for _, m := range nowRe.FindAllStringIndex(text, -1) {
		if f.free(m[0], m[1]) {
			f.add(m[0], m[1], today, today.AddDate(0, 0, 1), "now", true)
		}
	}
	sort.SliceStable(f.out, func(i, j int) bool {
		a, b := f.out[i].Span, f.out[j].Span
		return a[0] < b[0] || (a[0] == b[0] && a[1] < b[1])
	})
	return f.out
}

// isoDays finds 2026-03-01.
func (f *finder) isoDays() {
	for _, m := range isoDayRe.FindAllStringSubmatchIndex(f.text, -1) {
		y, _ := strconv.Atoi(group(f.text, m, 1))
		mo, _ := strconv.Atoi(group(f.text, m, 2))
		dd, _ := strconv.Atoi(group(f.text, m, 3))
		if d, ok := validDate(y, mo, dd); ok {
			f.add(m[0], m[1], d, d.AddDate(0, 0, 1), fmtDay(d), false)
		}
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
			if !f.free(m[0], m[1]) {
				continue
			}
			mon := months[strings.ToLower(group(f.text, m, p.monG))]
			dd, _ := strconv.Atoi(group(f.text, m, p.dayG))
			y := f.yearFor(mon, dd, "")
			if yr := group(f.text, m, p.yrG); yr != "" {
				y, _ = strconv.Atoi(yr)
			}
			if d, ok := validDate(y, mon, dd); ok {
				f.add(m[0], m[1], d, d.AddDate(0, 0, 1), fmtDay(d), false)
			}
		}
	}
}

// isDigit tells whether a byte is an ASCII digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// monthsOf finds March, last March and March 2026, "may" the verb and lone lower-case abbreviations are skipped.
func (f *finder) monthsOf() {
	for _, m := range monthRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		word, mod, yr := strings.ToLower(group(f.text, m, 2)), group(f.text, m, 1), group(f.text, m, 3)
		before := f.text[:m[0]]
		if word == "may" && mod == "" && yr == "" && !mayCtxRe.MatchString(before) {
			continue
		}
		raw := group(f.text, m, 2)
		if abbrevWord[word] && raw == strings.ToLower(raw) && mod == "" && yr == "" && !abbrCtxRe.MatchString(before) {
			continue
		}
		mon := months[word]
		y := f.yearFor(mon, 1, mod)
		if yr != "" {
			y, _ = strconv.Atoi(yr)
		}
		a, b := monthRange(y, mon)
		f.add(m[0], m[1], a, b, fmt.Sprintf("%s %d", time.Month(mon).String(), y), false)
	}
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
		if g := group(f.text, m, 3); g != "" {
			y, _ = strconv.Atoi(g)
		}
		a, b := quarterRange(y, q)
		f.add(m[0], m[1], a, b, fmt.Sprintf("Q%d %d", q, y), false)
	}
}

// relUnits finds last week, this month, last quarter and last year.
func (f *finder) relUnits() {
	t := f.today
	for _, m := range relUnitRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		back, unit := strings.ToLower(group(f.text, m, 1)) != "this", strings.ToLower(group(f.text, m, 2))
		switch unit {
		case "week":
			wd := (int(t.Weekday()) + 6) % 7
			if back {
				wd += 7
			}
			a := t.AddDate(0, 0, -wd)
			label := "this week"
			if back {
				label = "last week"
			}
			f.add(m[0], m[1], a, a.AddDate(0, 0, 7), label+" (from "+fmtDay(a)+")", false)
		case "month":
			a := date(t.Year(), int(t.Month()), 1)
			if back {
				a = shiftMonths(a, -1)
			}
			s, e := monthRange(a.Year(), int(a.Month()))
			f.add(m[0], m[1], s, e, fmt.Sprintf("%s %d", a.Month().String(), a.Year()), false)
		case "quarter":
			y, q := t.Year(), (int(t.Month())-1)/3+1
			if back && q > 1 {
				q--
			} else if back {
				y, q = y-1, 4
			}
			s, e := quarterRange(y, q)
			f.add(m[0], m[1], s, e, fmt.Sprintf("Q%d %d", q, y), false)
		default:
			y := t.Year()
			if back {
				y--
			}
			f.add(m[0], m[1], date(y, 1, 1), date(y+1, 1, 1), strconv.Itoa(y), false)
		}
	}
}

// agos finds two weeks ago and three months ago.
func (f *finder) agos() {
	for _, m := range agoRe.FindAllStringSubmatchIndex(f.text, -1) {
		if !f.free(m[0], m[1]) {
			continue
		}
		w := strings.ToLower(group(f.text, m, 1))
		n, err := strconv.Atoi(w)
		if err != nil {
			n = numWords[w]
		}
		var d day
		switch strings.ToLower(group(f.text, m, 2)) {
		case "day":
			d = f.today.AddDate(0, 0, -n)
		case "week":
			d = f.today.AddDate(0, 0, -7*n)
		case "year":
			d = shiftMonths(f.today, -n*12)
		default:
			d = shiftMonths(f.today, -n)
		}
		f.add(m[0], m[1], d, d.AddDate(0, 0, 1), fmtDay(d), false)
	}
}

// years finds "in 2025" and the like. The year alone is the expression.
func (f *finder) years() {
	for _, m := range yearRe.FindAllStringSubmatchIndex(f.text, -1) {
		if m[1] < len(f.text) && f.text[m[1]] == '-' {
			continue
		}
		if !f.free(m[0], m[1]) {
			continue
		}
		y, _ := strconv.Atoi(group(f.text, m, 1))
		lead := strings.ToLower(strings.Fields(f.text[m[0]:m[1]])[0])
		f.taken = append(f.taken, [2]int{m[2], m[3]})
		f.out = append(f.out, TimeRef{Start: date(y, 1, 1), End: date(y+1, 1, 1), Label: strconv.Itoa(y),
			Span: [2]int{m[2], m[3]}, Lead: lead})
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

// ReadTime is the time scope of a question: valid (a day "at", or a period "from"/"to"), known (an instant
// "at", and "from" for a question about changes), the intent (lookup, history or changes) and the spans read.
func ReadTime(question string, today day) map[string]any {
	refs := FindTimes(question, today)
	belief, changes := beliefRe.FindStringIndex(question), changesRe.FindStringIndex(question)
	intent := "lookup"
	if changes != nil {
		intent = "changes"
	} else if historyRe.MatchString(question) {
		intent = "history"
	}
	txIdx := txRef(refs, belief, changes)
	spans := make([]any, len(refs))
	for i, r := range refs {
		spans[i] = []int{r.Span[0], r.Span[1]}
	}
	out := map[string]any{"valid": nil, "known": nil, "intent": intent, "spans": spans}
	tomorrow := today.AddDate(0, 0, 1)
	if txIdx >= 0 {
		out["known"] = knownOf(refs[txIdx], changes != nil, intent, tomorrow)
	}
	var valid []TimeRef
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
	case len(valid) >= 2 && betweenRe.MatchString(question[:valid[0].Span[0]]):
		a, b := valid[0], valid[1]
		out["valid"] = map[string]any{"from": isoDay(a.Start), "to": isoDay(b.End), "label": a.Label + " to " + b.Label,
			"source": "question"}
	case len(valid) > 0:
		v, hist := validOf(valid[0])
		out["valid"] = v
		if hist && intent == "lookup" {
			out["intent"] = "history"
		}
	case explicitNow:
		out["valid"] = map[string]any{"at": nil, "label": "now", "source": "question", "now": true}
	}
	return out
}

// txRef picks the expression about our knowledge: with belief or change words, the dated one nearest them.
func txRef(refs []TimeRef, belief, changes []int) int {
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
func knownOf(r TimeRef, changes bool, intent string, tomorrow day) map[string]any {
	since := r.Lead == "since" || r.Lead == "after" || r.Lead == "from"
	switch {
	case (changes || since) && intent == "changes":
		return changeWindow(r, since, tomorrow)
	case changes || since:
		var at any
		if r.End.Before(tomorrow) {
			at = endInstant(r.End)
		}
		return map[string]any{"at": at, "label": "after " + r.Label, "source": "question"}
	case r.Lead == "before":
		return map[string]any{"at": endInstant(r.Start), "label": "just before " + r.Label, "source": "question"}
	case r.Lead == "start of" || r.Lead == "beginning of" || r.Lead == "early":
		return map[string]any{"at": endInstant(r.Start.AddDate(0, 0, 1)), "label": "at the start of " + r.Label,
			"source": "question"}
	case !r.End.Before(tomorrow):
		return map[string]any{"at": nil, "label": "now", "source": "question", "now": true}
	}
	label := "at the end of " + r.Label
	if r.point() {
		label = "on " + r.Label
	}
	return map[string]any{"at": endInstant(r.End), "label": label, "source": "question"}
}

// changeWindow is the window of knowledge a question about changes names.
func changeWindow(r TimeRef, since bool, tomorrow day) map[string]any {
	switch r.Lead {
	case "after":
		return map[string]any{"from": startInstant(r.End), "at": nil, "label": "after " + r.Label, "source": "question"}
	case "before":
		return map[string]any{"from": nil, "at": endInstant(r.Start), "label": "before " + r.Label,
			"source": "question"}
	}
	var at any
	label := "during " + r.Label
	if !r.End.Before(tomorrow) || since {
		label = "since " + r.Label
	}
	if r.End.Before(tomorrow) && !since {
		at = endInstant(r.End)
	}
	return map[string]any{"from": startInstant(r.Start), "at": at, "label": label, "source": "question"}
}

// validOf is the day or period in the world an expression names, and whether it opens a history ("since").
func validOf(r TimeRef) (map[string]any, bool) {
	switch r.Lead {
	case "since", "after", "from":
		from := r.Start
		if r.Lead == "after" {
			from = r.End
		}
		return map[string]any{"from": isoDay(from), "to": nil, "label": "since " + r.Label, "source": "question"}, true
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
		return map[string]any{"at": isoDay(d), "label": label, "source": "question"}, false
	case "end of", "late":
		return map[string]any{"at": isoDay(r.End.AddDate(0, 0, -1)), "label": "the end of " + r.Label,
			"source": "question"}, false
	case "start of", "beginning of", "early":
		return map[string]any{"at": isoDay(r.Start), "label": "the start of " + r.Label, "source": "question"}, false
	}
	if r.point() {
		return map[string]any{"at": isoDay(r.Start), "label": r.Label, "source": "question"}, false
	}
	return map[string]any{"from": isoDay(r.Start), "to": isoDay(r.End), "label": r.Label, "source": "question"}, false
}
