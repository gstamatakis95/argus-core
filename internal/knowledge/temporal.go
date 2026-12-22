// Valid time from wording (the port of temporal.py). A statement made on one day can be about another: "they moved
// to Enterprise two weeks ago", "on the Team plan since March", "the contract runs until 30 June", "they no longer
// use the connector". Resolve reads such expressions in the sentence that supports a fact and turns them into a
// valid interval relative to the day of the source. Only expressions with a cue word count: a bare date is as
// likely to be a value as the time a fact held. The patterns use look-around, so they run on regexp2, which reads
// them as Python's re does.

package knowledge

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

var monthNum = map[string]int{"january": 1, "february": 2, "march": 3, "april": 4, "may": 5, "june": 6, "july": 7,
	"august": 8, "september": 9, "october": 10, "november": 11, "december": 12, "jan": 1, "feb": 2, "mar": 3,
	"apr": 4, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12, "sept": 9}

var numWords = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12, "couple of": 2, "a couple of": 2,
	"few": 3, "a few": 3}

const (
	tMon = `(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|` +
		`oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`
	tNum = `(?:\d+|a couple of|couple of|a few|few|an?|one|two|three|four|five|six|seven|eight|nine|ten|eleven|` +
		`twelve)`
	tUnit  = `(day|week|month|quarter|year)s?`
	tStart = `since|as of|as from|starting(?: from| on| in)?|effective(?: from| on)?|beginning(?: on| in)?|from|by`
	tEnd   = `until|till|up to|through|thru|ending(?: on| in)?|ends(?: on| in)?|ended(?: on| in)?|` +
		`expires?(?: on| in)?|expired(?: on| in)?|expiring(?: on| in)?|valid (?:to|until)|runs (?:to|until|through)`
	tAt = `on|in|at|during|back in`
)

// rx2 compiles a Python pattern (named groups written (?P<name>) for regexp2.
func rx2(p string, ignoreCase bool) *regexp2.Regexp {
	opt := regexp2.None
	if ignoreCase {
		opt = regexp2.IgnoreCase
	}
	return regexp2.MustCompile(strings.ReplaceAll(p, "(?P<", "(?<"), opt)
}

var (
	tExpr = rx2(`(?P<iso>\d{4}-\d{2}-\d{2})`+
		`|(?P<dmy>\d{1,2})(?:st|nd|rd|th)?(?: of)? (?P<dmy_m>`+tMon+`)\.?,?(?: (?P<dmy_y>\d{4}))?`+
		`|(?P<mdy_m>`+tMon+`)\.? (?P<mdy>\d{1,2})(?:st|nd|rd|th)?(?:,? (?P<mdy_y>\d{4}))?(?![\d-])`+
		`|(?P<my_m>`+tMon+`)\.?(?: of)?,? (?P<my_y>\d{4})`+
		`|\bq(?P<q>[1-4])(?:(?: of)?,? (?P<q_y>\d{4}))?(?![\w-])`+
		`|(?P<ago_n>`+tNum+`)(?P<ago_h1> and a half)? (?P<ago_u>`+tUnit+`)(?P<ago_h2> and a half)? ago`+
		`|the (?P<bl_u>week|month) before last`+
		`|(?:the )?(?P<edge>beginning|start|end) of (?:the|this|last|next) (?P<edge_u>year|month|quarter)`+
		`|(?P<season>spring|summer|autumn|fall|winter)(?: of)? (?P<season_y>\d{4})`+
		`|the (?P<dom>\d{1,2})(?:st|nd|rd|th)(?! of)`+
		`|in (?P<in_n>`+tNum+`) (?P<in_u>`+tUnit+`)(?:' time)?`+
		`|(?P<rel>last|this|next) (?P<rel_u>week|month|quarter|year)`+
		`|(?P<word>yesterday|today|tomorrow)`+
		`|(?:the )?(?:start|beginning|end) of (?P<of_y>\d{4})`+
		`|(?P<m_only>`+tMon+`)(?![a-z])`+
		`|(?<![\d$€£.,])(?P<y_only>(?:19|20)\d{2})(?![\d%-])`, true)
	tCue = rx2(`\b(?P<cue>`+tStart+`|`+tEnd+`|`+tAt+`)\s+(?:the\s+)?(?:(?P<part>early|mid|late|`+
		`(?:the\s+)?(?:beginning|start|end)\s+of)[\s-]+)?$`, true)
	tFor     = rx2(`\b(?:has|have|'s|'ve) been\b[^.;]*?\bfor (?P<n>`+tNum+`) (?P<u>`+tUnit+`)\b`, true)
	tForLast = rx2(`\bfor (?:the |over the )?(?:last|past) (?P<n>`+tNum+`) (?P<u>`+tUnit+`)\b`, true)
	tBetween = rx2(`\bbetween\s+(?:the\s+)?$`, true)
	tEnded   = rx2(`\b(no longer|not any ?more|any ?more|used to|formerly|previously|stopped|ceased|discontinued|`+
		`was (?:on|using|with|at)|were (?:on|using|with|at)|churned|cancell?ed|left us|moved (?:off|away from)|`+
		`switched (?:off|away from))\b`, true)
	tStartFull = rx2(`\A(?:`+tStart+`)\z`, false)
	tEndFull   = rx2(`\A(?:`+tEnd+`)\z`, false)
	tEdgeOf    = rx2(`of (the|this|last|next)`, true)
)

// Hit is the valid interval a sentence states, the rule that read it and the phrase it read.
type Hit struct {
	ValidFrom string
	ValidTo   string
	Rule      string
	Phrase    string
	Ended     bool
}

// Found tells whether the wording said anything about time.
func (h Hit) Found() bool {
	return h.ValidFrom != "" || h.ValidTo != "" || h.Ended
}

type day = time.Time

// mkDate makes a day, false when it does not exist.
func mkDate(y, m, d int) (day, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t, y >= 1 && y <= 9999 && t.Year() == y && int(t.Month()) == m && t.Day() == d
}

// iso writes a day as YYYY-MM-DD.
func iso(d day) string {
	return d.Format("2006-01-02")
}

// daysIn is the number of days of a month.
func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// shiftMonths moves a day by n months, keeping the day of the month where it exists.
func shiftMonths(d day, n int) day {
	total := d.Year()*12 + int(d.Month()) - 1 + n
	y, m := floorDiv(total, 12), total-12*floorDiv(total, 12)
	return time.Date(y, time.Month(m+1), min(d.Day(), daysIn(y, m+1)), 0, 0, 0, 0, time.UTC)
}

// floorDiv divides rounding down.
func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// shift moves a day by n units.
func shift(d day, n int, unit string) day {
	switch strings.TrimRight(strings.ToLower(unit), "s") {
	case "day":
		return d.AddDate(0, 0, n)
	case "week":
		return d.AddDate(0, 0, 7*n)
	case "month":
		return shiftMonths(d, n)
	case "quarter":
		return shiftMonths(d, 3*n)
	}
	return shiftMonths(d, 12*n)
}

// count reads a number word or digits.
func count(tok string) int {
	tok = strings.ToLower(tok)
	if n, err := strconv.Atoi(tok); err == nil && isDigits(tok) {
		return n
	}
	if n, ok := numWords[tok]; ok {
		return n
	}
	return 1
}

// isDigits tells whether a string is only digits.
func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// weekday is the day of the week counted from Monday as 0.
func weekday(d day) int {
	return (int(d.Weekday()) + 6) % 7
}

// nearest is a month (and day) with no year: the occurrence closest to the reference day, or the latest past one.
func nearest(ref day, month, dom int, pastOnly bool) day {
	var cands []day
	for _, y := range []int{ref.Year() - 1, ref.Year(), ref.Year() + 1} {
		d := max(dom, 1)
		if t, ok := mkDate(y, month, d); ok {
			cands = append(cands, t)
		} else {
			cands = append(cands, time.Date(y, time.Month(month), daysIn(y, month), 0, 0, 0, 0, time.UTC))
		}
	}
	if pastOnly {
		var past []day
		for _, c := range cands {
			if !c.After(ref) {
				past = append(past, c)
			}
		}
		if len(past) == 0 {
			past = cands[:1]
		}
		best := past[0]
		for _, c := range past {
			if c.After(best) {
				best = c
			}
		}
		return best
	}
	best := cands[0]
	for _, c := range cands {
		if absDays(c, ref) < absDays(best, ref) {
			best = c
		}
	}
	return best
}

// absDays is the distance between two days.
func absDays(a, b day) int {
	d := int(a.Sub(b).Hours() / 24)
	if d < 0 {
		return -d
	}
	return d
}

type tmatch struct {
	m *regexp2.Match
}

// g returns a named group's text, empty when it did not take part.
func (t tmatch) g(name string) string {
	gr := t.m.GroupByName(name)
	if gr == nil || len(gr.Captures) == 0 {
		return ""
	}
	return gr.String()
}

// start and end are the rune offsets of the match.
func (t tmatch) start() int { return t.m.Index }

// end is the rune offset after the match.
func (t tmatch) end() int { return t.m.Index + t.m.Length }

// period is the [start, end) days an expression denotes.
func period(t tmatch, ref day, pastOnly bool) (day, day, bool) {
	oneDay := func(d day, ok bool) (day, day, bool) { return d, d.AddDate(0, 0, 1), ok }
	switch {
	case t.g("iso") != "":
		d, err := time.Parse("2006-01-02", t.g("iso"))
		return oneDay(d, err == nil)
	case t.g("dmy") != "" || t.g("mdy") != "":
		return oneDay(dayMonth(t, ref, pastOnly))
	case t.g("my_m") != "":
		y, _ := strconv.Atoi(t.g("my_y"))
		d, ok := mkDate(y, monthNum[strings.ToLower(t.g("my_m"))], 1)
		return d, shiftMonths(d, 1), ok
	case t.g("q") != "":
		y := ref.Year()
		if t.g("q_y") != "" {
			y, _ = strconv.Atoi(t.g("q_y"))
		}
		q, _ := strconv.Atoi(t.g("q"))
		d, ok := mkDate(y, 3*q-2, 1)
		return d, shiftMonths(d, 3), ok
	case t.g("ago_n") != "":
		return oneDay(ago(t, ref), true)
	case t.g("bl_u") != "":
		if strings.ToLower(t.g("bl_u")) == "week" {
			d := ref.AddDate(0, 0, -weekday(ref)-14)
			return d, d.AddDate(0, 0, 7), true
		}
		d := shiftMonths(firstOfMonth(ref), -2)
		return d, shiftMonths(d, 1), true
	case t.g("edge") != "":
		return edge(t, ref)
	}
	return period2(t, ref, pastOnly)
}

// period2 covers the remaining kinds of expression.
func period2(t tmatch, ref day, pastOnly bool) (day, day, bool) {
	switch {
	case t.g("season") != "":
		y, _ := strconv.Atoi(t.g("season_y"))
		seasons := map[string]int{"spring": 3, "summer": 6, "autumn": 9, "fall": 9, "winter": 12}
		m := seasons[strings.ToLower(t.g("season"))]
		d, ok := mkDate(y, m, 1)
		return d, shiftMonths(d, 3), ok
	case t.g("dom") != "":
		n, _ := strconv.Atoi(t.g("dom"))
		d, ok := mkDate(ref.Year(), int(ref.Month()), min(n, daysIn(ref.Year(), int(ref.Month()))))
		if d.After(ref) {
			d = shiftMonths(d, -1)
		}
		return d, d.AddDate(0, 0, 1), ok
	case t.g("in_n") != "":
		d := shift(ref, count(t.g("in_n")), t.g("in_u"))
		return d, d.AddDate(0, 0, 1), true
	case t.g("rel") != "":
		return relative(t, ref)
	case t.g("word") != "":
		d := ref.AddDate(0, 0, map[string]int{"yesterday": -1, "today": 0, "tomorrow": 1}[strings.ToLower(t.g("word"))])
		return d, d.AddDate(0, 0, 1), true
	case t.g("of_y") != "":
		y, _ := strconv.Atoi(t.g("of_y"))
		if strings.Contains(strings.ToLower(t.m.String()), "end") {
			a, ok := mkDate(y, 12, 31)
			return a, a.AddDate(0, 0, 1), ok
		}
		a, ok := mkDate(y, 1, 1)
		return a, a.AddDate(0, 0, 1), ok
	case t.g("m_only") != "":
		d := nearest(ref, monthNum[strings.ToLower(t.g("m_only"))], 0, pastOnly)
		return d, shiftMonths(d, 1), true
	case t.g("y_only") != "":
		y, _ := strconv.Atoi(t.g("y_only"))
		a, ok := mkDate(y, 1, 1)
		b, _ := mkDate(y+1, 1, 1)
		return a, b, ok
	}
	return day{}, day{}, false
}

// dayMonth reads "3 March 2025", "March 3" and the like.
func dayMonth(t tmatch, ref day, pastOnly bool) (day, bool) {
	dd, mm, yy := t.g("dmy"), t.g("dmy_m"), t.g("dmy_y")
	if dd == "" {
		dd, mm, yy = t.g("mdy"), t.g("mdy_m"), t.g("mdy_y")
	}
	mon, ok := monthNum[strings.TrimRight(strings.ToLower(mm), ".")]
	if !ok {
		return day{}, false
	}
	n, _ := strconv.Atoi(dd)
	if yy == "" {
		return nearest(ref, mon, n, pastOnly), true
	}
	y, _ := strconv.Atoi(yy)
	return mkDate(y, mon, n)
}

// ago reads "two weeks ago", "a year and a half ago".
func ago(t tmatch, ref day) day {
	d := shift(ref, -count(t.g("ago_n")), t.g("ago_u"))
	if t.g("ago_h1") != "" || t.g("ago_h2") != "" {
		half := map[string]struct {
			n    int
			unit string
		}{"year": {6, "month"}, "month": {15, "day"}, "week": {4, "day"}, "quarter": {6, "week"}, "day": {0, "day"}}
		h := half[strings.TrimRight(strings.ToLower(t.g("ago_u")), "s")]
		d = shift(d, -h.n, h.unit)
	}
	return d
}

// firstOfMonth is the first day of a day's month.
func firstOfMonth(d day) day {
	return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// quarterStart is the first day of a day's quarter.
func quarterStart(d day) day {
	return time.Date(d.Year(), time.Month(3*((int(d.Month())-1)/3)+1), 1, 0, 0, 0, 0, time.UTC)
}

// edge reads "the end of last year", "the beginning of the quarter".
func edge(t tmatch, ref day) (day, day, bool) {
	m, _ := tEdgeOf.FindStringMatch(t.m.String())
	if m == nil {
		return day{}, day{}, false
	}
	k := map[string]int{"the": 0, "this": 0, "last": -1, "next": 1}[strings.ToLower(m.GroupByNumber(1).String())]
	var a day
	var n int
	switch strings.ToLower(t.g("edge_u")) {
	case "year":
		a, n = time.Date(ref.Year()+k, 1, 1, 0, 0, 0, 0, time.UTC), 12
	case "month":
		a, n = shiftMonths(firstOfMonth(ref), k), 1
	default:
		a, n = shiftMonths(quarterStart(ref), 3*k), 3
	}
	b := shiftMonths(a, n)
	if strings.ToLower(t.g("edge")) == "end" {
		return b.AddDate(0, 0, -1), b, true
	}
	return a, a.AddDate(0, 0, 1), true
}

// relative reads "last week", "this quarter", "next year".
func relative(t tmatch, ref day) (day, day, bool) {
	k := map[string]int{"last": -1, "this": 0, "next": 1}[strings.ToLower(t.g("rel"))]
	switch strings.ToLower(t.g("rel_u")) {
	case "week":
		d := ref.AddDate(0, 0, -weekday(ref)+7*k)
		return d, d.AddDate(0, 0, 7), true
	case "month":
		d := shiftMonths(firstOfMonth(ref), k)
		return d, shiftMonths(d, 1), true
	case "quarter":
		d := shiftMonths(quarterStart(ref), 3*k)
		return d, shiftMonths(d, 3), true
	}
	return time.Date(ref.Year()+k, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(ref.Year()+k+1, 1, 1, 0, 0, 0, 0,
		time.UTC), true
}

// allMatches lists every match of a pattern in a text.
func allMatches(re *regexp2.Regexp, text string) []tmatch {
	var out []tmatch
	for m, _ := re.FindStringMatch(text); m != nil; m, _ = re.FindNextMatch(m) {
		out = append(out, tmatch{m})
	}
	return out
}

// search returns the first match of a pattern, or nil.
func search(re *regexp2.Regexp, text string) *tmatch {
	m, _ := re.FindStringMatch(text)
	if m == nil {
		return nil
	}
	return &tmatch{m}
}

type resolver struct {
	text  []rune
	ref   day
	spans [][2]int
	ms    []tmatch
	hit   Hit
}

// Resolve reads the valid interval stated in a text, relative to the day of the source (YYYY-MM-DD). exclude lists
// the fact's own value or object, when they are all that is known of the fact.
func Resolve(text, refDate string, exclude ...string) Hit {
	return ResolveFact(text, refDate, Statement{Objects: slices.DeleteFunc(exclude,
		func(x string) bool { return x == "" })})
}

// ResolveFact reads the valid interval that a text states for a fact. A time expression inside the fact's own value or
// object is the value, not the time the fact held, and only wording about this fact ends it.
func ResolveFact(text, refDate string, s Statement) Hit {
	if len(refDate) > 10 {
		refDate = refDate[:10]
	}
	ref, err := time.Parse("2006-01-02", refDate)
	if err != nil {
		return Hit{}
	}
	r := &resolver{text: []rune(text), ref: ref, ms: allMatches(tExpr, text)}
	low := []rune(strings.ToLower(text))
	for _, x := range s.Objects {
		if x == "" {
			continue
		}
		if i := runeIndex(low, []rune(strings.ToLower(x))); i >= 0 {
			r.spans = append(r.spans, [2]int{i, i + len([]rune(x))})
		}
	}
	for i := 0; i < len(r.ms); i++ {
		if r.step(i) {
			i++
		}
	}
	r.durations()
	if cue, over := s.Ended(text); over {
		r.ended(cue)
	}
	if r.hit.ValidFrom != "" && r.hit.ValidTo != "" && r.hit.ValidFrom >= r.hit.ValidTo {
		return Hit{}
	}
	return r.hit
}

// runeIndex finds a rune slice in another, -1 when absent.
func runeIndex(hay, needle []rune) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		if string(hay[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	return -1
}

// excluded tells whether an offset falls inside the fact's own value.
func (r *resolver) excluded(at int) bool {
	for _, s := range r.spans {
		if s[0] <= at && at < s[1] {
			return true
		}
	}
	return false
}

// step reads one time expression. It returns true when it also used the next one (a from-to range).
func (r *resolver) step(i int) bool {
	m := r.ms[i]
	if r.excluded(m.start()) {
		return false
	}
	cueM, cue, part, rel, btw, ok := r.cueOf(m)
	if !ok {
		return false
	}
	isStart, _ := tStartFull.MatchString(cue)
	isEnd, _ := tEndFull.MatchString(cue)
	start, end, ok := period(m, r.ref, strings.HasPrefix(cue, "since") || cue == "back in")
	if !ok {
		return false
	}
	if (cue == "by" || (isStart && strings.Contains(part, "end"))) && strings.Contains(part, "end") {
		start = end
	}
	if r.fromTo(i, cue, btw, start) {
		return true
	}
	if btw {
		return false
	}
	phrase := m.m.String()
	if cueM != nil {
		phrase = string(r.text[cueM.start():m.end()])
	}
	r.place(cue, part, phrase, isStart, isEnd, rel, start, end)
	return false
}

// cueOf reads the cue before an expression (since, until, from ...), whether the expression is relative and
// whether a between precedes it, ok is false when the expression gives no time.
func (r *resolver) cueOf(m tmatch) (*tmatch, string, string, bool, bool, bool) {
	before := string(r.text[:m.start()])
	rel := m.g("ago_n") != "" || m.g("rel") != "" || m.g("word") != "" || m.g("in_n") != "" || m.g("bl_u") != ""
	cueM := search(tCue, before)
	cue, part := "", ""
	if cueM != nil {
		cue, part = strings.ToLower(cueM.g("cue")), strings.ToLower(cueM.g("part"))
	}
	if m.g("in_n") != "" {
		cue = "starting"
	}
	btw := search(tBetween, before) != nil
	if cue == "" && !rel && !btw {
		return nil, "", "", false, false, false
	}
	if (m.g("m_only") != "" || m.g("y_only") != "") && (cue == "at" || cue == "on" || cue == "") {
		return nil, "", "", false, false, false
	}
	return cueM, cue, part, rel, btw, true
}

// fromTo reads "from January to March" and "between March and May" as one interval.
func (r *resolver) fromTo(i int, cue string, btw bool, start day) bool {
	if i+1 >= len(r.ms) {
		return false
	}
	m, nxt := r.ms[i], r.ms[i+1]
	gap := strings.ToLower(strings.TrimSpace(string(r.text[m.end():nxt.start()])))
	isRange := cue == "from" && (gap == "to" || gap == "until" || gap == "till" || gap == "through" || gap == "-" ||
		gap == "–")
	if !isRange && (!btw || gap != "and") {
		return false
	}
	s2, e2, ok := period(nxt, r.ref, false)
	if !ok {
		return false
	}
	to := s2
	if gap == "through" {
		to = e2
	}
	r.hit = Hit{ValidFrom: iso(start), ValidTo: iso(to), Rule: "from_to", Phrase: string(r.text[m.start():nxt.end()])}
	return true
}

// place puts one expression on the interval: an end, or a start when none is known yet.
func (r *resolver) place(cue, part, phrase string, isStart, isEnd, rel bool, start, end day) {
	if isEnd {
		r.hit.ValidTo = iso(start)
		if inclusive(cue, part) {
			r.hit.ValidTo = iso(end)
		}
		r.hit.Rule = firstNonEmpty(r.hit.Rule, "until")
		r.hit.Phrase = firstNonEmpty(r.hit.Phrase, phrase)
		return
	}
	starts := isStart || rel || cue == "on" || cue == "in" || cue == "at" || cue == "during" || cue == "back in"
	if !starts || r.hit.ValidFrom != "" {
		return
	}
	r.hit.ValidFrom = iso(start)
	switch {
	case isStart:
		r.hit.Rule = "since"
	case rel:
		r.hit.Rule = "relative"
	default:
		r.hit.Rule = "at"
	}
	r.hit.Phrase = phrase
}

// inclusive tells whether an end cue includes the period it names (through March, expires end of May).
func inclusive(cue, part string) bool {
	incl := strings.HasPrefix(cue, "through") || strings.HasPrefix(cue, "thru") ||
		strings.HasPrefix(cue, "runs through") || strings.Contains(cue, "expire") || strings.Contains(cue, "ends") ||
		strings.Contains(cue, "ending")
	return (incl || strings.Contains(part, "end")) && !strings.Contains(part, "start") &&
		!strings.Contains(part, "beginning")
}

// durations reads "has been on Scale for three months" when nothing else gave a time.
func (r *resolver) durations() {
	text := string(r.text)
	d := search(tFor, text)
	if d == nil {
		d = search(tForLast, text)
	}
	if d == nil || r.hit.ValidFrom != "" || r.hit.ValidTo != "" {
		return
	}
	r.hit.ValidFrom = iso(shift(r.ref, -count(d.g("n")), d.g("u")))
	r.hit.Rule, r.hit.Phrase = "since", d.m.String()
}

// goneSince tells whether a start is when the fact stopped: "as of May, they stopped" and "no longer since March", but
// not "on Scale since March, no longer needed".
func (r *resolver) goneSince(cue string) bool {
	if r.hit.Rule != "since" || strings.HasPrefix(cue, "was ") || strings.HasPrefix(cue, "were ") {
		return false
	}
	text, phrase := Straight(string(r.text)), Straight(r.hit.Phrase)
	low := strings.ToLower(phrase)
	return strings.HasPrefix(low, "as ") || strings.HasPrefix(low, "effective") ||
		strings.Index(text, phrase) > strings.Index(text, cue)
}

// ended ends the fact on the day of the statement, or by the stated day, for wording that says it no longer holds.
func (r *resolver) ended(cue string) {
	h := &r.hit
	h.Ended = true
	if h.ValidTo == "" {
		if h.ValidFrom != "" && (h.Rule == "relative" || h.Rule == "at" || r.goneSince(cue)) &&
			h.ValidFrom <= iso(r.ref) {
			h.ValidTo, h.ValidFrom = h.ValidFrom, ""
		} else {
			h.ValidTo = iso(r.ref)
		}
	}
	if h.Rule != "" {
		h.Rule += "+ended"
	} else {
		h.Rule = "ended"
	}
	h.Phrase = firstNonEmpty(h.Phrase, cue)
}
