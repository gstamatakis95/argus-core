// The deterministic rule-based backend: no model calls, no domain vocabulary. It reads text with classic pattern
// families (capitalised-name detection, determiner and apposition typing, Hearst and genus definitions,
// entity-connector-entity open relations, possessive and prepositional attributes, table structure, cue-word assertion
// status, and recency coreference). It is the offline baseline and the CI backend, the model backend implements the
// same contract with prompts.

package extraction

import (
	"context"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

var (
	common = basic.WordSet(`The A An So Right Um Yeah Okay And Just From Hi Hello Thanks Thank Can
		Could Please Let Sorry Give
Happy That This It Its They Their We Our I My You Your Sure If Every Each What Which Who When Yes No Well OK But Or
Also Then There Here He She His Her Is Are Was Do Does Will Would As At In On For To Of With By Not All Some Any
Monday Tuesday Wednesday Thursday Friday Saturday Sunday January February March April May June July August
September October November December USD EUR GBP Summary Details Notes Terms`)
	function = basic.WordSet(`with for of to by from at in on about is are was were be been has have
		had and or but that which
who the a an our their your this these those it they we you i not no new old current same other more most very also
just still only all some any each every than then so if as us me my its his her into over under after before
between during`)
	aux        = knowledge.AuxWords
	neg        = basic.WordSet("not never neither nor")
	modal      = basic.WordSet("might may could would should can")
	adv        = basic.WordSet("currently now also just really still already actually recently probably definitely")
	hypPhrases = []string{"thinking about", "considering", "planning to", "looking to", "interested in"}
	mayVerb    = `(?<!\d )(?<!\bin )(?<!\bof )(?<!\bsince )(?<!\buntil )(?<!\bfrom )(?<!\bto )` +
		`(?<!\bearly )(?<!\blate )may(?! \d)`
	hypRx   = compile(`\b(might|`+mayVerb+`|if|thinking about|considering|would|planning to)\b`, regexp2.IgnoreCase)
	hedgeRx = compile(hedgePat, regexp2.IgnoreCase)
	reqRx   = compile(`^(?:[\w ]+, |[A-Za-z]+ ){0,2}(could you|can you|please|would you)\b`, regexp2.IgnoreCase)
	namePat = `\b[A-Z][A-Za-z0-9]*(?:-\d+)?(?: (?:of |& )?[A-Z][A-Za-z0-9]*(?:-\d+)?)*`
	nameRx  = compile(namePat, regexp2.None)
	refRx   = compile(`(?<![\w/.#-])(?:#\p{L}[\w-]*\d[\w-]*|[a-z]{2,}(?:-[a-z]+)*-\d[\w-]*|`+
		`([a-z]+) #?\d{2,}(?![\w.,%]*\d))`,
		regexp2.None)
	pronRx   = compile(`\b([Ww]e|[Oo]ur|I|[Mm]y|[Tt]hey|[Tt]heir|[Ii]t|[Ii]ts)\b`, regexp2.None)
	sentRx   = compile(`(?<=[.?!])\s+(?=[A-Z\["'])`, regexp2.None)
	prefixRx = compile(`(?:^|\s)(the|our|a|an|this|that|their|your)\s+((?:[a-z]+\s){1,3})$`, regexp2.IgnoreCase)
	glossRx  = compile(`^(?:-\s*)?([A-Z][a-z]+(?: [a-z]+){0,2}): (.+)$`, regexp2.None)
	genusRx  = compile(`^(?:An?|The) ([a-z]+(?: [a-z]+)?) (?:that|which|who|where|caused|for|on|in|of|we|or|to)\b`, 0)
	isaRx    = compile(isaPat, regexp2.IgnoreCase)
	isaPlRx  = compile(`\b([A-Z][a-z]+(?: [a-z]+){0,2}) are (?:a |an )?(?:kind|type|sort)s? of `+
		`([a-z]+(?: [a-z]+){0,2})\.`, 0)
	synRx      = compile(`\b([A-Z][a-z]+(?: [a-z]+){0,2}) are also called ([a-z]+(?: [a-z]+){0,2})\.`, regexp2.None)
	syn2Rx     = compile(syn2Pat, regexp2.IgnoreCase)
	lowWordRx  = compile(`\b[a-z]+\b`, regexp2.None)
	afterRx    = compile(` ([a-z]+)(?: ([a-z]+))?`, regexp2.None)
	theEndRx   = compile(`\bthe $`, regexp2.None)
	apposRx    = compile(`,? is (?:a|an|one of our|one of the) ([a-z]+(?: [a-z]+)?)[.,]`, regexp2.None)
	literalRx  = compile(`([\w\[\]'-]+(?: [\w'-]+){0,4}?)(?=[.,;?!]| at the moment|$)`, regexp2.None)
	possRx     = compile(`(?: [a-z]+){0,2}'s `, regexp2.None)
	spaceRx    = compile(` `, regexp2.None)
	attrIsRx   = compile(`([a-z][a-z ]{1,40}?) (?:is|was|are) (?:about |around )?`, regexp2.None)
	prepRx     = compile(`\b[Tt]he ([a-z][a-z ]{1,40}?) (?:for|of|on) $`, regexp2.None)
	isWasRx    = compile(` (?:is|was) (?:about |around )?`, regexp2.None)
	unitRx     = compile(` ([a-z]+)\b`, regexp2.None)
	stopRx     = compile(`[.;:?!]`, regexp2.None)
	askVerbRx  = compile(`\b(?:you|please) ([a-z]+) (?:the |our )?(?:[a-z]+ ){0,2}$`, regexp2.None)
	noLongerRx = compile(`\bno longer\b`, regexp2.None)
	nonWordRx  = compile(`[^a-z0-9 ]`, regexp2.None)
	trailDetRx = compile(`\b(?:the|our|a|an|their|your|his|her)((?: [a-z]+){0,3})\s*$`, regexp2.None)
	introTmpl  = `(?:this is|I am|I'm) %s (?:from|with|at) (` + namePat + `)`
	hedgePat   = `,?\s*\b(if I remember correctly|if I(?: am|'m) not mistaken|if memory serves|as far as I know|` +
		`as far as I can tell|I think|I believe|I guess)\b`
	isaPat = `\b(?:An?|Every|Each) ([a-z]+(?: [a-z]+){0,2}) is (?:a kind of|a type of|a sort of|an?) ` +
		`([a-z]+(?: [a-z]+){0,2})\.`
	syn2Pat = `\b(?:An?|The) ([a-z]+(?: [a-z]+){0,2}) is also known as (?:an? )?([a-z]+(?: [a-z]+){0,2})\.`
)

// cleanConnector turns the words between two entities into a predicate, empty when they are not one.
func cleanConnector(c string) string {
	c = strings.ReplaceAll(negForms.Replace(strings.ToLower(c)), "'s", " ")
	c = noLongerRx.blank(c)
	for _, ph := range hypPhrases {
		c = strings.ReplaceAll(c, ph, " ")
	}
	c = nonWordRx.blank(c)
	if m := trailDetRx.search(c); m != nil && !anyIn(strings.Fields(m.group(1)), function) {
		c = upto(c, m.start())
	}
	toks := contentWords(c)
	if len(toks) == 0 || len(toks) > 5 {
		return ""
	}
	return strings.Join(toks, " ")
}

// connectorLead are the words dropped from the front of a connector.
var connectorLead = map[string]bool{"that": true, "and": true, "then": true, "who": true, "which": true}

// contentWords drops auxiliaries, negations, modals and adverbs from a connector, and its leading
// conjunctions and relative pronouns.
func contentWords(c string) []string {
	var toks []string
	for t := range strings.FieldsSeq(c) {
		if !aux[t] && !neg[t] && !modal[t] && !adv[t] {
			toks = append(toks, t)
		}
	}
	for len(toks) > 0 && connectorLead[toks[0]] {
		toks = toks[1:]
	}
	return toks
}

// anyIn tells whether any word is in the set.
func anyIn(words []string, s map[string]bool) bool {
	for _, w := range words {
		if s[w] {
			return true
		}
	}
	return false
}

// findValues is knowledge.FindValues with code-point offsets.
func findValues(text string) []knowledge.Literal {
	vals := knowledge.FindValues(text)
	if ascii(text) {
		return vals
	}
	for i := range vals {
		vals[i].Start, vals[i].End = byteToRune(text, vals[i].Start), byteToRune(text, vals[i].End)
	}
	return vals
}

// Heuristic is the rule-based backend. Several documents may be read with one of them at the same time.
type Heuristic struct {
	calls atomic.Int64
}

// NewHeuristic makes the rule-based backend.
func NewHeuristic() *Heuristic {
	return &Heuristic{}
}

// Name names the backend.
func (h *Heuristic) Name() string { return "heuristic-v1" }

// NeedsLexiconPasses is true: it learns type words from the corpus, then re-reads with them.
func (h *Heuristic) NeedsLexiconPasses() bool { return true }

// IndependentVerifier is false: verify re-reads the same span with the same rules.
func (h *Heuristic) IndependentVerifier() bool { return false }

// Workers is zero: nothing to prefetch.
func (h *Heuristic) Workers() int { return 0 }

// Usage reports the calls made.
func (h *Heuristic) Usage() Usage { return Usage{Calls: int(h.calls.Load())} }

// Prepare finds which organisation each speaker says they are from, so "we" can be resolved.
func (h *Heuristic) Prepare(_ context.Context, chunks []Chunk) map[string]any {
	we := map[string]string{}
	for _, ch := range chunks {
		for _, seg := range ch.Segments {
			sp := seg.Speaker
			if _, ok := we[sp]; sp == "" || ok {
				continue
			}
			text := sl(ch.Text, seg.Start, seg.End)
			re := compile(strings.Replace(introTmpl, "%s", escape(sp), 1), regexp2.None)
			if m := re.search(text); m != nil {
				we[sp] = m.group(1)
			}
		}
	}
	return map[string]any{"we": we}
}

// reader is the state of one chunk's reading.
type reader struct {
	lex         map[string]bool
	low         map[string]bool
	we          map[string]string
	out         *Extraction
	lastSubject string
}

// Extract reads one chunk.
func (h *Heuristic) Extract(_ context.Context, ch Chunk, schema *SchemaView, docCtx map[string]any) (*Extraction,
	error) {
	h.calls.Add(1)
	r := &reader{lex: map[string]bool{}, low: map[string]bool{}, out: &Extraction{}}
	for _, x := range schema.TypeLexicon {
		r.lex[textutil.NormLabel(x)] = true
	}
	for _, c := range schema.Classes {
		r.lex[textutil.NormLabel(c.Label)] = true
		for _, a := range c.Aliases {
			r.lex[textutil.NormLabel(a)] = true
		}
	}
	if we, ok := docCtx["we"].(map[string]string); ok {
		r.we = we
	}
	for _, m := range lowWordRx.finditer(ch.Text) {
		r.low[m.text()] = true
	}
	for _, seg := range ch.Segments {
		a, b := seg.Start, seg.End
		switch seg.Kind {
		case "table":
			header := ""
			if a == 0 {
				header = ch.TableHeader
			}
			readTable(sl(ch.Text, a, b), a, header, seg.Heading, r.out)
		case "section":
			r.section(sl(ch.Text, a, b), a)
		case "turn":
			r.line(sl(ch.Text, a, b), a, seg.Speaker, seg.Role)
		}
	}
	return r.out, nil
}

// section reads the lines of a section of a page that starts at pos, without headings and tables.
func (r *reader) section(text string, pos int) {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" && !isHeading(line) && !strings.HasPrefix(line, "|") {
			r.line(line, pos, "", "")
		}
		pos += utf8.RuneCountInString(line) + 1
	}
}

// isHeading tells whether a line is a Markdown heading. "#incident-123 is over" is none.
func isHeading(line string) bool {
	text := strings.TrimLeft(line, "#")
	return text != line && (text == "" || text[0] == ' ')
}

// line reads one line: a glossary entry, else its sentences.
func (r *reader) line(line string, off int, speaker, role string) {
	body := line
	if strings.HasPrefix(line, "- ") {
		body = from(line, 2)
	}
	boff := off + (utf8.RuneCountInString(line) - utf8.RuneCountInString(body))
	if g := glossRx.match(body); g != nil && len(strings.Fields(g.group(2))) >= 3 {
		label, def := strings.ToLower(g.group(1)), g.group(2)
		end := boff + utf8.RuneCountInString(body)
		r.out.Hints = append(r.out.Hints, TypeHint{Kind: "definition", A: label, B: def, Quote: body, Start: boff,
			End: end})
		if gm := genusRx.match(def); gm != nil && textutil.NormLabel(gm.group(1)) != textutil.NormLabel(label) {
			r.out.Hints = append(r.out.Hints, TypeHint{Kind: "genus", A: label, B: gm.group(1), Quote: body,
				Start: boff, End: end})
		}
		return
	}
	pos := 0
	for _, sent := range sentRx.split(body) {
		start := find(body, sent, pos)
		pos = start + utf8.RuneCountInString(sent)
		r.sentence(sent, boff+start, speaker, role)
	}
}

// Define writes a definition from the card, or a template one.
func (h *Heuristic) Define(_ context.Context, card ConceptCard, usages []string) (string, error) {
	if card.Definition != "" {
		return card.Definition, nil
	}
	if card.kind() == "class" {
		ex := card.Examples
		if len(ex) > 3 {
			ex = ex[:3]
		}
		if len(ex) > 0 {
			return "A " + card.Label + " mentioned in the sources, for example " + strings.Join(ex, ", ") + ".", nil
		}
		return "A " + card.Label + " mentioned in the sources.", nil
	}
	if len(usages) > 0 {
		return "Relates things as in: " + usages[0], nil
	}
	return "The " + card.Label + " of something.", nil
}

// SameConcept compares labels: equal keys are the same, a head-noun suffix is narrower or broader.
func (h *Heuristic) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	na, nb := textutil.NormLabel(a.Label), textutil.NormLabel(b.Label)
	if a.kind() != "class" {
		na, nb = knowledge.PredKey(a.Label), knowledge.PredKey(b.Label)
	}
	if na == nb {
		return "same", 0.95, nil
	}
	ta, tb := strings.Fields(na), strings.Fields(nb)
	if a.kind() == "class" {
		if len(ta) > len(tb) && suffix(ta, tb) {
			return "narrower", 0.8, nil
		}
		if len(tb) > len(ta) && suffix(tb, ta) {
			return "broader", 0.8, nil
		}
	}
	return "different", 0.6, nil
}

// suffix tells whether a ends with the words of b (never with no words).
func suffix(a, b []string) bool {
	if len(b) == 0 || len(b) > len(a) {
		return false
	}
	for i := range b {
		if a[len(a)-len(b)+i] != b[i] {
			return false
		}
	}
	return true
}

// ChooseParent prefers a head-noun match, else trusts the ranked order.
func (h *Heuristic) ChooseParent(_ context.Context, child ConceptCard, cands []ConceptCard) (int, float64, error) {
	ct := strings.Fields(textutil.NormLabel(child.Label))
	for i, c := range cands {
		pt := strings.Fields(textutil.NormLabel(c.Label))
		if len(ct) > len(pt) && suffix(ct, pt) {
			return i, 0.85, nil
		}
	}
	if len(cands) > 0 {
		return 0, 0.6, nil
	}
	return -1, 0, nil
}

var pronWordRx = compile(`\b(we|our|i|my|they|their|it|its)\b`, regexp2.None)

// Verify checks that the span names the subject (or a pronoun) and the object or value.
func (h *Heuristic) Verify(_ context.Context, f *RawFact, span string) (bool, float64, error) {
	low := strings.ToLower(span)
	if f.Subject != "" && !strings.Contains(low, strings.ToLower(f.Subject)) && pronWordRx.search(low) == nil {
		return false, 0.9, nil
	}
	p := f.target()
	return p == "" || strings.Contains(low, strings.ToLower(p)), 0.9, nil
}

// ClusterEntities groups names by their spacing-insensitive normal form.
func (h *Heuristic) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	var groups [][]int
	for i, n := range names {
		placed := false
		for gi, g := range groups {
			if textutil.EntityKey(names[g[0]]) == textutil.EntityKey(n) {
				groups[gi] = append(groups[gi], i)
				placed = true
				break
			}
		}
		if !placed {
			groups = append(groups, []int{i})
		}
	}
	return groups, nil
}

// tableCell is one cell of a Markdown table row, stripped, with its offset in the text.
type tableCell struct {
	text string
	pos  int
}

// tableRow is one row of a Markdown table: its line, offset and cells.
type tableRow struct {
	line  string
	pos   int
	cells []tableCell
}

// tableRows splits the Markdown table rows of a text (separator rows left out) into cells.
func tableRows(text string) []tableRow {
	var rows []tableRow
	pos := 0
	for ln := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(ln, "|") && strings.Trim(ln, "|- ") != "" {
			var cells []tableCell
			p := 1
			for c := range strings.SplitSeq(strings.Trim(strings.TrimSpace(ln), "|"), "|") {
				lead := utf8.RuneCountInString(c) - utf8.RuneCountInString(strings.TrimLeftFunc(c, unicode.IsSpace))
				cells = append(cells, tableCell{strings.TrimSpace(c), pos + p + lead})
				p += utf8.RuneCountInString(c) + 1
			}
			rows = append(rows, tableRow{ln, pos, cells})
		}
		pos += utf8.RuneCountInString(ln) + 1
	}
	return rows
}

// rowType is the kind of thing the rows of a table are about, by the name of its first column: "Customer name" is a
// customer. A column that is only called "Name" takes the kind from a heading in the plural, such as "Customers".
func rowType(column, heading string) string {
	t := strings.TrimSuffix(strings.ToLower(column), " name")
	if t != "name" && t != "title" {
		return t
	}
	last := strings.ToLower(strings.TrimSpace(heading[strings.LastIndex(heading, ">")+1:]))
	if one := textutil.Singular(last); one != last && len(strings.Fields(last)) <= 2 {
		return one
	}
	return t
}

// readTable reads a Markdown table: the first column names the entity, every other cell is a fact about it. above is
// the header row when the text is a later part of the table, else the first row is the header. heading names the
// section the table is in.
func readTable(text string, off int, above, heading string, out *Extraction) {
	rows := tableRows(text)
	if above != "" {
		rows = append(tableRows(above), rows...)
	}
	if len(rows) < 2 {
		return
	}
	header := make([]string, len(rows[0].cells))
	for i, c := range rows[0].cells {
		header[i] = c.text
	}
	ht := rowType(header[0], heading)
	for _, rw := range rows[1:] {
		if len(rw.cells) == 0 || rw.cells[0].text == "" {
			continue
		}
		name, npos := rw.cells[0].text, rw.cells[0].pos
		out.Mentions = append(out.Mentions, Mention{Text: name, Start: off + npos, End: off + npos +
			utf8.RuneCountInString(name),
			TypeLabel: ht})
		for j := 1; j < len(rw.cells); j++ {
			c := rw.cells[j]
			if c.text == "" || j >= len(header) {
				continue
			}
			f := &RawFact{Subject: name, SubjectType: ht, Predicate: strings.ToLower(header[j]),
				Quote: strings.TrimSpace(rw.line), Start: off + rw.pos, End: off + rw.pos +
					utf8.RuneCountInString(rw.line),
				Confidence: 0.9,
				Status:     "asserted"}
			readCell(c, off, f, out)
			out.Facts = append(out.Facts, f)
		}
	}
}

// readCell makes a table cell the fact's value, or its object when it reads as a name.
func readCell(c tableCell, off int, f *RawFact, out *Extraction) {
	vals := findValues(c.text)
	switch {
	case len(vals) > 0 && vals[0].Start == 0 && vals[0].End == utf8.RuneCountInString(c.text):
		f.Value, f.HasValue, f.Datatype = c.text, true, vals[0].Datatype
	case nameRx.fullmatch(c.text):
		out.Mentions = append(out.Mentions, Mention{Text: c.text, Start: off + c.pos,
			End: off + c.pos + utf8.RuneCountInString(c.text)})
		f.Object, f.HasObject = c.text, true
	default:
		f.Value, f.HasValue = c.text, true
	}
}
