// Grounding and the context that goes with a quote: a fact survives only if its quote occurs in the chunk and names its
// arguments, and the evidence it is stored with carries the source lines that make the quote readable on its own.

package extraction

import (
	"slices"
	"strings"
	"unicode"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

var (
	pronounRx = compile(`\b(i|me|my|mine|you|your|yours|we|us|our|ours|he|him|his|she|her|hers|they|them|their|`+
		`theirs|it|its)\b`, regexp2.IgnoreCase)
	turnRx     = compile(`^([^\n:|]{1,60}):\s`, regexp2.None)
	speakersRx = compile(`^([^\n:|]{1,60}):\s`, regexp2.Multiline)
	sentStopRx = compile(`[.!?]\s+`, regexp2.None)
	sentEndRx  = compile(`[.!?](\s|$)`, regexp2.None)
)

// isSpaceRune is unicode.IsSpace.
func isSpaceRune(r rune) bool {
	return unicode.IsSpace(r)
}

// NameKey is the blocking key of entity names: case, punctuation and spacing insensitive.
func NameKey(name string) string {
	return strings.ReplaceAll(textutil.NormName(name), " ", "")
}

// tableStart is where the table a line belongs to starts, the line itself when it is the first row.
func tableStart(text string, lineStart int) int {
	pos := lineStart
	for pos > 0 {
		prev := rfind(text, "\n", pos-1) + 1
		if sl(text, prev, prev+1) != "|" {
			break
		}
		pos = prev
	}
	return pos
}

// contextOf is what a reader needs before a quote to resolve "we", "they" and a table row: the preceding text, and
// for a table row the header line of its table.
func contextOf(text string, start int) string {
	head := ""
	lineStart := rfind(text, "\n", start) + 1
	if sl(text, lineStart, lineStart+1) == "|" {
		if pos := tableStart(text, lineStart); pos < lineStart {
			head = sl(text, pos, find(text, "\n", pos)) + "\n"
		}
	}
	before := sl(text, max(0, start-300), start)
	if h := strings.TrimSpace(head); h != "" && !strings.Contains(before, h) {
		return head + before
	}
	return before
}

// lineAt is the [start, end) of the line that holds a position.
func lineAt(text string, pos int) (int, int) {
	a := rfind(text, "\n", pos) + 1
	b := find(text, "\n", pos)
	if b < 0 {
		b = rlen(text)
	}
	return a, b
}

// sentenceAt is the sentence around [pos, end) inside its line, prefixed with the line's speaker when it has one.
func sentenceAt(text string, pos, end int) string {
	a, b := lineAt(text, pos)
	line := sl(text, a, b)
	if strings.HasPrefix(line, "|") {
		return strings.TrimSpace(line)
	}
	left := 0
	for _, m := range sentStopRx.finditer(upto(line, pos-a)) {
		left = max(left, m.end())
	}
	right := rlen(line)
	if m := sentEndRx.search(from(line, end-a)); m != nil {
		right = end - a + m.end()
	}
	s := strings.TrimSpace(sl(line, left, right))
	if sp := turnRx.match(line); sp != nil && left > 0 {
		return sp.group(1) + ": " + s
	}
	return s
}

// speakerAt is the speaker of the transcript turn that holds a position, read from the turn's own line.
func speakerAt(body string, pos int) string {
	a, b := lineAt(body, pos)
	line := sl(body, a, b)
	if m := turnRx.match(line); m != nil && !strings.HasPrefix(line, "|") {
		return strings.TrimSpace(m.group(1))
	}
	return ""
}

// citeContext lists the source lines that make a quote readable on its own, each copied verbatim: the header of
// the table a row belongs to, the speaker of the turn, and for each argument the quote does not name the nearest
// sentence that names it.
func citeContext(body string, f *RawFact, transcript bool) string {
	var lines []string
	a, _ := lineAt(body, f.Start)
	if sl(body, a, a+1) == "|" {
		if pos := tableStart(body, a); pos < a {
			lines = append(lines, "table header: "+strings.TrimSpace(sl(body, pos, find(body, "\n", pos))))
		}
	} else if transcript {
		if sp := speakerAt(body, f.Start); sp != "" && !strings.HasPrefix(f.Quote, sp+":") {
			lines = append(lines, "speaker: "+sp)
		}
	}
	nq := textutil.NormText(f.Quote)
	names := []string{f.Subject}
	if f.HasObject {
		names = append(names, f.Object)
	}
	for _, name := range names {
		if name == "" || strings.Contains(nq, textutil.NormText(name)) || rlen(textutil.NormText(name)) < 2 {
			continue
		}
		if l := nameContext(body, name, f.Start, nq, lines); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// nameContext is the sentence nearest before start (else the first) that names name, tagged earlier or later,
// or "" when there is none new.
func nameContext(body, name string, start int, nq string, lines []string) string {
	hits := compile(escape(name), regexp2.IgnoreCase).finditer(body)
	if len(hits) == 0 {
		return ""
	}
	h := hits[0].start()
	for _, m := range hits {
		if m.start() < start {
			h = m.start()
		}
	}
	s := sentenceAt(body, h, h+rlen(name))
	if s == "" || slices.Contains(lines, s) || textutil.NormText(s) == nq {
		return ""
	}
	tag := "later: "
	if h < start {
		tag = "earlier: "
	}
	return tag + upto(s, 300)
}

// EvidenceText is evidence as shown to a reviewer or a judge: the cited context lines, then the quote.
func EvidenceText(quote, context string) string {
	if c := strings.TrimSpace(context); c != "" {
		return c + "\nquote: " + quote
	}
	return quote
}

// named tells whether the quote of a fact names its object, or refers to one that the text names.
func (f *RawFact) named(ntext string, speakers map[string]bool) bool {
	nq, target := textutil.NormText(f.Quote), f.target()
	if target == "" || strings.Contains(nq, textutil.NormText(target)) ||
		strings.Contains(strings.ReplaceAll(nq, " ", ""), NameKey(target)) {
		return true
	}
	return f.HasObject && strings.Contains(ntext, textutil.NormText(target)) &&
		(pronounRx.search(f.Quote) != nil || speakers[target])
}

// canReword tells whether a fact may name its object in other words than its quote, "knee injury" for "messed up my
// knee". Only a model that reads words does that, and a number or a date is what the text writes.
func (f *RawFact) canReword() bool {
	return f.Sentence != "" && (f.HasObject || f.Datatype == "" || f.Datatype == "string")
}

// ground keeps the facts whose quote occurs in the chunk and names their arguments, repairing spans whose offsets
// are off, and the mentions found where they say. Facts whose object a model named in other words are
// marked. It returns what it kept and how many facts it dropped.
func ground(text string, ex *Extraction) (*Extraction, int) {
	out := &Extraction{Hints: ex.Hints}
	dropped := 0
	ntext := textutil.NormText(text)
	speakers := map[string]bool{}
	for _, m := range speakersRx.finditer(text) {
		speakers[strings.TrimSpace(m.group(1))] = true
	}
	n := rlen(text)
	for _, f := range ex.Facts {
		if !locate(text, ntext, n, f) {
			dropped++
			continue
		}
		if f.Reworded = !f.named(ntext, speakers); f.Reworded && !f.canReword() {
			dropped++
			continue
		}
		f.Context = contextOf(text, f.Start)
		out.Facts = append(out.Facts, f)
	}
	for _, m := range ex.Mentions {
		if m.Pronoun || sl(text, m.Start, m.End) == m.Text ||
			strings.Contains(textutil.NormText(sl(text, max(0, m.Start-5), m.End+5)), textutil.NormText(m.Text)) {
			out.Mentions = append(out.Mentions, m)
		}
	}
	return out, dropped
}

// locate checks that a fact's quote is in the text and repairs its span, false when it is not there.
func locate(text, ntext string, n int, f *RawFact) bool {
	q := strings.TrimSpace(f.Quote)
	if q == "" {
		return false
	}
	if sl(text, f.Start, f.End) == f.Quote {
		return true
	}
	pos := find(text, q, 0)
	if pos >= 0 {
		f.Start, f.End = pos, pos+rlen(q)
		return true
	}
	if !strings.Contains(ntext, textutil.NormText(q)) {
		return false
	}
	pos = max(0, min(f.Start, n-1))
	f.Start, f.End = pos, min(n, pos+rlen(q))
	return true
}
