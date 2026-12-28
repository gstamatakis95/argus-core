// What the wording of a sentence says about one fact: that it ended ("no longer works for Acme") or that it is not so
// ("doesn't work for Acme"). A cue counts only when it governs the fact: it stands between the subject and the object,
// or right before the predicate, in the same clause. The same words about something else in the sentence ("Alice,
// formerly of Globex, works for Acme") say nothing about it, and a question never ends or denies a fact. The rules that
// read time, and population when it checks a model's reading, both ask here, so they always agree.

package knowledge

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Statement is a fact as a sentence may state it: the words for its subject and predicate, and its object or value,
// in every wording it has.
type Statement struct {
	Subject   string
	Predicate string
	Objects   []string
}

const (
	pronouns = `she|he|they|it|we|i|you`
	joiners  = `for|with|at|on|in`
	// afterWhen is what may follow a finished clause about a fact: its end, a joining word or a time.
	afterWhen = `\s*(?:$|[.,;:!?)"]|(?:any ?more|and|or|but|in|on|at|for|since|as|by|with|from|after|before|until|` +
		`last|this|because|when|while|now|today|yesterday|recently|earlier|either|\d+|` + tNum + `)\b)`
	lastWhen = `\s*(?:$|[.,;:!?)"]|(?:in|on|by|since|from|as of|at|back in|after|before)\s+(?:the |early |mid |` +
		`late )*(?:` + tMon + `|\d|spring|summer|autumn|fall|winter|last|end|start|beginning|this|then|that)|` +
		`(?:last|this|` +
		`yesterday|today|recently|earlier|altogether|entirely|completely|` + tNum + ` ` + tUnit + ` ago)\b)`
)

var (
	straightener = strings.NewReplacer("’", "'", "‘", "'", "ʼ", "'", "＇", "'")
	tokenRx      = regexp.MustCompile(`[\p{L}\p{N}](?:[\p{L}\p{N}'_./-]*[\p{L}\p{N}])?|\S`)
	negatedRx    = regexp.MustCompile(`(?i)(?:\b(?:not|never|cannot)|n't)(?:\s+[a-z]+){0,2}\s*$`)
	usedToRx     = regexp.MustCompile(`(?i)(?:\b(?:is|are|was|were|am|be|been|being|get|gets|getting|got)|'s|'re|'m)` +
		`(?:\s+(?:not|now|already|still))?\s*$`)
	closesRx = regexp.MustCompile(`(?i)^(?:'s)?` + afterWhen)
	timedRx  = regexp.MustCompile(`(?i)\b(?:since|from|until|till|by|in|on|to)\s+(?:(?:the|early|mid|late)\s+)*0\b`)
	tDenied  = rx2(`\b(?:not|never|cannot|neither|nor)\b|n't\b`, true)
	// The cues behind an object: "Slack is no longer used", "Slack was cancelled", "used Slack but no longer does".
	tStillAfter = rx2(`\A(?:'s)?(?<mid>(?:\s+[\w'-]+){0,3}?)\s+(?<cue>no longer|not any ?more|any ?more)\b(?<tail>.*)`,
		true)
	tDroppedAfter = rx2(`\A(?:'s)?(?<mid>(?:\s+[\w'-]+){0,3}?)\s+(?:was|were|is|are|been|got)\s+`+
		`(?:(?:\w+ly|since|now) )?(?<cue>discontinued|cancell?ed|stopped|ceased)\b`, true)
	tThenAfter = rx2(`\A(?<mid>[^.;!?,]{0,60}?),?\s+(?:but|and|though|although|then)\s+(?<who>[\w'-]+\s+)?`+
		`(?:(?:has|have|had|is|are|since|then|now|later|recently|they've|we've)\s+)*`+
		`(?<cue>no longer|not any ?more|stopped|ceased|discontinued|cancell?ed|churned|left us)`+
		`(?:\s+(?:does|do|did|is|are|was|(?:\w+\s+(?:(?:`+joiners+`)\s+)?)?(?:it|them|there|that|so)))?`+
		`(?:`+lastWhen+`)`, true)

	// AuxWords only help a verb, so they are no part of a predicate's key.
	AuxWords = wordSet("is are was were be been being am has have had do does did will 's")
	// asides are words that change nothing about what a verb says.
	asides    = wordSet("currently now also just really still already actually recently probably definitely ever even")
	articles  = wordSet("the a an our their your his her its my any")
	narrowing = wordSet("just only merely simply solely")
	// breaks are the words that start another clause or name another subject.
	breaks = wordSet("i you he she it we they who which that because when while since where whose although though if " +
		"until before after once than then now instead yet whether so")
	telling   = wordSet("said says say told tells claimed claims announced mentioned reported confirmed asked thought")
	lists     = map[string]bool{"and": true, "&": true, ",": true, "or": true, "nor": true}
	somewhere = wordSet("by at in to over for off on with near short outside and when because")
	elsewhere = wordSet("to for onto into")
	placing   = wordSet("for by to in at on with from about into after over")
)

// wordSet builds a set of words.
func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(words) {
		out[w] = true
	}
	return out
}

// Straight writes every apostrophe the plain way. The text keeps its length in code points.
func Straight(s string) string {
	return straightener.Replace(s)
}

// stem is the heuristic stemmer of English predicate words. A word in another alphabet stays as it is.
func stem(w string) string {
	if w[0] >= utf8.RuneSelf {
		return w
	}
	if len(w) > 4 && strings.HasSuffix(w, "ies") {
		return w[:len(w)-3] + "y"
	}
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if strings.HasSuffix(w, suf) && len(w)-len(suf) >= 3 {
			w = w[:len(w)-len(suf)]
			break
		}
	}
	if strings.HasSuffix(w, "e") && len(w) > 3 {
		return w[:len(w)-1]
	}
	return w
}

// PredKey is the normalisation key of predicate surface forms in any alphabet ("moved to", "moves to" and "move to"
// agree). It is empty when only helping words are left, and such a key names nothing.
func PredKey(label string) string {
	var out []string
	for _, t := range textutil.Words(label) {
		if !AuxWords[t] {
			out = append(out, stem(t))
		}
	}
	return strings.Join(out, " ")
}

// verbKey is PredKey with one key for every form of "use", which the stemmer keeps apart.
func verbKey(words string) string {
	toks := strings.Fields(PredKey(words))
	for i, t := range toks {
		if t == "using" || t == "used" {
			toks[i] = "use"
		}
	}
	return strings.Join(toks, " ")
}

// EndCue is the first wording for an end in a text, whatever it is about, empty when there is none.
func EndCue(text string) string {
	if m := search(tEnded, Straight(text)); m != nil {
		return m.m.String()
	}
	return ""
}

// Ended tells whether a text says that the fact no longer holds, and in which words. The last mention of the object
// that says anything about the fact decides.
func (s Statement) Ended(text string) (string, bool) {
	r := s.read(text)
	if len(r.objects) == 0 {
		return r.endedLoose()
	}
	return r.decide(r.endedAt)
}

// Denied tells whether a text says, in the words of the predicate, that the fact is not so.
func (s Statement) Denied(text string) bool {
	r := s.read(text)
	_, no := r.decide(r.deniedAt)
	return no
}

// span is a stretch of a text in code points.
type span struct{ from, to int }

// clause is a sentence of the text, and whether it asks.
type clause struct {
	span
	asks bool
}

// scan is a text in which a statement was looked up.
type scan struct {
	s        Statement
	pred     string
	text     []rune
	subjects []span
	objects  []span
	clauses  []clause
	own      map[string]bool
}

// read finds the statement's names and the sentences in a text.
func (s Statement) read(text string) *scan {
	r := &scan{s: s, pred: verbKey(s.Predicate), text: []rune(Straight(text)), own: map[string]bool{}}
	r.subjects, r.objects = r.spots(s.Subject), r.spots(s.Objects...)
	for w := range strings.FieldsSeq(Straight(s.Subject)) {
		r.own[w] = true
	}
	r.split()
	return r
}

// cut is a part of the text.
func (r *scan) cut(from, to int) string {
	return string(r.text[from:max(from, to)])
}

// inWord tells whether a letter or digit is on both sides of a place in the text.
func (r *scan) inWord(at int) bool {
	is := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	return at > 0 && at < len(r.text) && is(r.text[at-1]) && is(r.text[at])
}

// spots are the places where the text has one of the names as whole words, in order.
func (r *scan) spots(names ...string) []span {
	low := []rune(strings.Map(unicode.ToLower, string(r.text)))
	var out []span
	for _, n := range names {
		name := []rune(strings.Map(unicode.ToLower, Straight(strings.TrimSpace(n))))
		if len(name) == 0 {
			continue
		}
		for from := 0; ; {
			i := runeIndex(low[from:], name)
			if i < 0 {
				break
			}
			at := span{from + i, from + i + len(name)}
			if from = at.to; !r.inWord(at.from) && !r.inWord(at.to) && !slices.Contains(out, at) {
				out = append(out, at)
			}
		}
	}
	slices.SortFunc(out, func(a, b span) int { return a.from - b.from })
	return out
}

// split cuts the text into sentences. A full stop before a small letter belongs to a word such as "Inc.".
func (r *scan) split() {
	from := 0
	for i := 0; i < len(r.text); i++ {
		if !strings.ContainsRune(".!?\n", r.text[i]) {
			continue
		}
		end := i
		for end < len(r.text) && strings.ContainsRune(".!?\"')\n", r.text[end]) {
			end++
		}
		next := end
		for next < len(r.text) && unicode.IsSpace(r.text[next]) {
			next++
		}
		asks := slices.Contains(r.text[i:end], '?')
		if next == len(r.text) || r.stops(end, next) && (asks || r.text[i] != '.' || !unicode.IsLower(r.text[next])) {
			r.clauses = append(r.clauses, clause{span{from, end}, asks})
			from = next
		}
		i = end - 1
	}
	if from < len(r.text) {
		r.clauses = append(r.clauses, clause{span{from, len(r.text)}, false})
	}
}

// stops tells whether white space follows a mark that may end a sentence.
func (r *scan) stops(end, next int) bool {
	return next > end || r.text[end-1] == '\n'
}

// around is the sentence a place is in.
func (r *scan) around(at span) clause {
	for _, c := range r.clauses {
		if c.from <= at.from && at.from < c.to {
			return c
		}
	}
	return clause{span: span{0, len(r.text)}}
}

// decide asks about each mention of the object, the last one first, until one says something or states the fact.
func (r *scan) decide(judge func(c clause, at span) string) (string, bool) {
	for _, at := range slices.Backward(r.objects) {

		c := r.around(at)
		if c.asks {
			continue
		}
		if cue := judge(c, at); cue != "" {
			return cue, true
		}
		if r.states(r.cut(c.from, at.from)) {
			return "", false
		}
	}
	return "", false
}

// states tells whether words end in the predicate, so that what follows them is its object.
func (r *scan) states(before string) bool {
	toks := tokenRx.FindAllString(strings.ToLower(before), -1)
	for len(toks) > 0 && (articles[toks[len(toks)-1]] || asides[toks[len(toks)-1]]) {
		toks = toks[:len(toks)-1]
	}
	if r.pred == "" || len(toks) == 0 || PredKey(toks[len(toks)-1]) == "" {
		return false
	}
	return strings.HasSuffix(" "+verbKey(strings.Join(toks, " ")), " "+r.pred)
}

// endedAt is the cue that ends the fact at one mention of its object, empty when there is none.
func (r *scan) endedAt(c clause, at span) string {
	if cue := r.before(c, at, tEnded, r.ends); cue != "" {
		return cue
	}
	if who, ok := r.turned(c, at); ok {
		cue := r.before(c, who, tEnded, func(cue, before, gap, after string) bool {
			i := strings.LastIndex(before, r.cut(at.from, at.to))
			return i >= 0 && r.plain(before[i+len(r.cut(at.from, at.to)):]) && r.ends(cue, before, gap, after)
		})
		if cue != "" {
			return cue
		}
	}
	return r.endedBehind(c, at)
}

// turned is the subject when the sentence has it behind the object ("Slack is no longer used by Acme").
func (r *scan) turned(c clause, at span) (span, bool) {
	for _, s := range r.subjects {
		if s.from >= c.from && s.from < at.from {
			return span{}, false
		}
		if s.from >= at.to && s.from < c.to {
			return s, true
		}
	}
	return span{}, false
}

// deniedAt is the denial of the fact at one mention of its object, empty when there is none.
func (r *scan) deniedAt(c clause, at span) string {
	return r.before(c, at, tDenied, r.denies)
}

// before looks for a cue in front of a name that governs it. The check gets the cue, the words before it, those
// between it and the name, and those behind the name.
func (r *scan) before(c clause, at span, cues *regexp2.Regexp, governs func(cue, before, gap, after string) bool,
) string {
	for _, m := range allMatches(cues, r.cut(c.from, at.from)) {
		here := span{c.from + m.start(), c.from + m.end()}
		if r.named(here) || r.other(c, here) {
			continue
		}
		if governs(strings.ToLower(m.m.String()), r.cut(c.from, here.from), r.cut(here.to, at.from),
			r.cut(at.to, c.to)) {
			return m.m.String()
		}
	}
	return ""
}

// named tells whether a cue is part of a name.
func (r *scan) named(at span) bool {
	return slices.ContainsFunc(slices.Concat(r.subjects, r.objects), func(n span) bool {
		return at.from < n.to && n.from < at.to
	})
}

// other tells whether a cue has another name for its subject, right before it, than the fact has before that.
func (r *scan) other(c clause, cue span) bool {
	last := -1
	for _, s := range r.subjects {
		if s.from >= c.from && s.to <= cue.from {
			last = s.to
		}
	}
	if last < 0 {
		return false
	}
	toks := tokenRx.FindAllString(r.cut(last, cue.from), -1)
	for len(toks) > 0 && (AuxWords[strings.ToLower(toks[len(toks)-1])] || asides[strings.ToLower(toks[len(toks)-1])]) {
		toks = toks[:len(toks)-1]
	}
	return len(toks) > 0 && r.name(toks[len(toks)-1])
}

// name tells whether a word is the name of something other than the subject or a month.
func (r *scan) name(w string) bool {
	first := []rune(w)[0]
	return unicode.IsUpper(first) && w != "I" && !r.own[strings.TrimSuffix(w, "'s")] &&
		monthNum[strings.ToLower(strings.Trim(w, "."))] == 0
}

// ends tells whether a cue for an end governs the name behind the gap.
func (r *scan) ends(cue, before, gap, after string) bool {
	switch word, _, _ := strings.Cut(cue, " "); word {
	case "no", "not", "formerly", "previously":
		gap = r.fronted(gap)
		if r.states(before) {
			return false
		}
	case "any", "anymore":
		return false
	case "used":
		if usedToRx.MatchString(before) {
			return false
		}
	case "was", "were":
		if hasWord(gap, placing) {
			return false
		}
	default:
		if negatedRx.MatchString(before) || r.states(before) || !leaves(word, gap) {
			return false
		}
	}
	_, ok := r.scope(gap, after)
	return ok
}

// leaves tells whether a verb for an end can have what follows it as its object: "stopped by the office" has not, and
// what somebody moved to is not what they left.
func leaves(verb, gap string) bool {
	switch verb {
	case "stopped":
		w := tokenRx.FindString(strings.ToLower(gap))
		return !somewhere[w]
	case "moved", "switched", "churned", "left":
		return !hasWord(gap, elsewhere)
	}
	return true
}

// hasWord tells whether any word of a text is in a set.
func hasWord(text string, set map[string]bool) bool {
	return slices.ContainsFunc(tokenRx.FindAllString(strings.ToLower(text), -1), func(w string) bool { return set[w] })
}

// fronted drops the subject from the words behind an adverb that opens the clause ("previously, Alice worked for").
func (r *scan) fronted(gap string) string {
	who := pronouns
	if r.s.Subject != "" {
		who = regexp.QuoteMeta(Straight(r.s.Subject)) + "|" + who
	}
	re, err := regexp.Compile(`(?i)^\s*,?\s*(?:(?:does|do|did|has|have|had|is|are|was|were|the)\s+)?(?:` + who + `)\b`)
	if err != nil {
		return gap
	}
	return re.ReplaceAllString(gap, "")
}

// denies tells whether a denial governs the name behind the gap: the gap is the predicate, or the end of it.
func (r *scan) denies(_, _, gap, after string) bool {
	if w := tokenRx.FindString(strings.ToLower(gap)); narrowing[w] || r.pred == "" {
		return false
	}
	parts, ok := r.scope(gap, after)
	if !ok {
		return false
	}
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last.words) == 0 {
		last = parts[0]
	}
	return strings.HasSuffix(" "+r.pred, " "+verbKey(strings.Join(last.words, " "))) || len(last.words) == 0
}

// part is one member of a list, or all there is: the word that joins it to the one before, how many names of others it
// has, and its other words that say something.
type part struct {
	join  string
	names int
	words []string
}

// parts splits words at the joints of a list. It is false when another clause starts in them.
func (r *scan) parts(text string) ([]part, bool) {
	out := []part{{}}
	for _, tok := range tokenRx.FindAllString(strings.Trim(text, " ,\"'"), -1) {
		low, cur := strings.ToLower(tok), &out[len(out)-1]
		switch {
		case lists[low]:
			if len(cur.words)+cur.names == 0 && len(out) > 1 {
				cur.join = low
				continue
			}
			out = append(out, part{join: low})
		case breaks[low] || telling[low] || !unicode.IsLetter([]rune(tok)[0]) && !unicode.IsDigit([]rune(tok)[0]):
			return nil, false
		case r.name(tok):
			cur.names++
		case !articles[low] && !asides[low] && !AuxWords[low]:
			cur.words = append(cur.words, low)
		}
	}
	return out, true
}

// scope tells whether what a cue says reaches over the words behind it to the name that follows them. It does over one
// verb phrase, over "or", and over a list that the name is a member of ("no longer uses Slack and Teams").
func (r *scan) scope(gap, after string) ([]part, bool) {
	ps, ok := r.parts(gap)
	if !ok {
		return nil, false
	}
	last := ps[len(ps)-1]
	switch {
	case last.names > 0:
		return nil, false
	case len(ps) == 1 || last.join == "or" || last.join == "nor":
		return ps, true
	case len(last.words) > 0 || !closesRx.MatchString(after):
		return nil, false
	}
	mixed := slices.ContainsFunc(ps[1:], func(p part) bool { return p.names > 0 && len(p.words) > 0 })
	return ps, !mixed
}

// plain tells whether words stay in one clause and name nothing else.
func (r *scan) plain(text string) bool {
	ps, ok := r.parts(text)
	return ok && len(ps) == 1 && ps[0].names == 0
}

// timeless drops the times from a text, with the words that lead to them.
func timeless(text string) string {
	out, err := tExpr.Replace(text, "0", -1, -1)
	if err != nil {
		return text
	}
	return timedRx.ReplaceAllString(out, "")
}

// endedBehind is a cue behind the object that ends the fact, empty when there is none.
func (r *scan) endedBehind(c clause, at span) string {
	rest, stated := r.cut(at.to, c.to), r.states(r.cut(c.from, at.from))
	if m := search(tStillAfter, rest); m != nil && r.plain(m.g("mid")) {
		if closesRx.MatchString(m.g("tail")) || !stated && strings.HasPrefix(strings.ToLower(m.g("cue")), "no") {
			return m.g("cue")
		}
	}
	if m := search(tDroppedAfter, rest); m != nil && !stated && r.plain(m.g("mid")) &&
		!negatedRx.MatchString(m.g("mid")) {
		return m.g("cue")
	}
	if m := search(tThenAfter, rest); m != nil && r.plain(timeless(m.g("mid"))) && r.same(m.g("who")) {
		return m.g("cue")
	}
	return ""
}

// same tells whether a word in front of a verb means the subject of the clause before, or is no name at all.
func (r *scan) same(who string) bool {
	who = strings.TrimSpace(who)
	low := strings.ToLower(who)
	return who == "" || r.own[who] || AuxWords[low] || asides[low] || low == "since" || low == "later" ||
		slices.Contains(strings.Split(pronouns+"|who|then", "|"), low)
}

// endedLoose looks for an end in a text that does not name the object. The cue has to stand right before the predicate
// or alone in a simple sentence. Without any name to look for, every cue outside a question counts.
func (r *scan) endedLoose() (string, bool) {
	free := r.s.Subject == "" && r.pred == "" && len(r.s.Objects) == 0
	for _, c := range r.clauses {
		if c.asks {
			continue
		}
		for _, m := range allMatches(tEnded, r.cut(c.from, c.to)) {
			here := span{c.from + m.start(), c.from + m.end()}
			if !r.named(here) && (free || r.endsAlone(c, here)) {
				return m.m.String(), true
			}
		}
	}
	return "", false
}

// endsAlone tells whether a cue in a sentence that does not name the object is about the fact.
func (r *scan) endsAlone(c clause, cue span) bool {
	before, rest := r.cut(c.from, cue.from), r.cut(cue.to, c.to)
	word, _, _ := strings.Cut(strings.ToLower(r.cut(cue.from, cue.to)), " ")
	switch word {
	case "used":
		if usedToRx.MatchString(before) {
			return false
		}
	case "no", "not", "any", "anymore", "formerly", "previously", "was", "were":
	default:
		if negatedRx.MatchString(before) || !leaves(word, rest) {
			return false
		}
	}
	first, _, _ := strings.Cut(r.pred, " ")
	next, _, _ := strings.Cut(verbKey(rest), " ")
	if first != "" && first == next {
		return true
	}
	simple := func(w string) bool {
		return !lists[w] && !telling[w] && (!breaks[w] || slices.Contains(strings.Split(pronouns, "|"), w)) &&
			!strings.Contains(":;", w)
	}
	words := tokenRx.FindAllString(strings.ToLower(before+" "+strings.TrimRight(rest, ".!\"')")), -1)
	return !slices.ContainsFunc(words, func(w string) bool { return !simple(w) })
}
