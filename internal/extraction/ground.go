// Grounding and the context that goes with a quote: a fact survives only if its quote occurs in the chunk and names its
// arguments, and the evidence it is stored with carries the source lines that make the quote readable on its own.

package extraction

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

var (
	pronounRx = compile(`\b(i|me|my|mine|you|your|yours|we|us|our|ours|he|him|his|she|her|hers|they|them|their|`+
		`theirs|it|its)\b`, regexp2.IgnoreCase)
	turnRx     = compile(`^([^\n:|]{1,60}):\s`, regexp2.None)
	speakersRx = compile(`^([^\n:|]{1,60}):\s`, regexp2.Multiline)
	sentStopRx = compile(`[.!?]\s+`, regexp2.None)
	sentEndRx  = compile(`[.!?](\s|$)`, regexp2.None)
)

// tableStart is where the table a line belongs to starts, the line itself when it is the first row.
func tableStart(text string, lineStart int) int {
	head := upto(text, lineStart)
	at := len(head)
	for at > 0 {
		prev := strings.LastIndexByte(head[:at-1], '\n') + 1
		if head[prev] != '|' {
			break
		}
		at = prev
	}
	return byteToRune(head, at)
}

// headerOf is the header row of the table that a position in a chunk lies in, and whether it lies in a row of one.
func headerOf(ch Chunk, start int) (string, bool) {
	a, _ := lineAt(ch.Text, start)
	if sl(ch.Text, a, a+1) != "|" {
		return "", false
	}
	pos := tableStart(ch.Text, a)
	switch {
	case pos == 0 && ch.TableHeader != "":
		return ch.TableHeader, true
	case pos < a:
		return strings.TrimSpace(sl(ch.Text, pos, find(ch.Text, "\n", pos))), true
	}
	return "", true
}

// contextOf is what a reader needs before a quote to resolve "we", "they" and a table row: the preceding text, and
// for a table row the header line of its table.
func contextOf(ch Chunk, start int) string {
	text := ch.Text
	before := sl(text, max(0, start-300), start)
	if h, _ := headerOf(ch, start); h != "" && !strings.Contains(before, h) {
		return h + "\n" + before
	}
	return before
}

// lineAt is the [start, end) of the line that holds a position.
func lineAt(text string, pos int) (int, int) {
	a := rfind(text, "\n", pos) + 1
	b := find(text, "\n", pos)
	if b < 0 {
		b = utf8.RuneCountInString(text)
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
	right := utf8.RuneCountInString(line)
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

// inLabel tells whether a span lies in the label in front of a transcript turn.
func inLabel(doc *Document, start, end int) bool {
	if doc.SourceType != "transcript" {
		return false
	}
	body := doc.Body
	a, b := lineAt(body, start)
	line := sl(body, a, b)
	m := turnRx.match(line)
	return m != nil && !strings.HasPrefix(line, "|") && end <= a+utf8.RuneCountInString(m.group(1))
}

// citeContext lists the source lines that make a quote readable on its own, each copied verbatim: the header of
// the table a row belongs to, the speaker of the turn, and for each argument the quote does not name the nearest
// sentence that names it. The row and its header are looked for in the chunk, because a long table has many rows.
func citeContext(body string, ch Chunk, f *RawFact, transcript bool) string {
	var lines []string
	if header, row := headerOf(ch, f.Start-ch.Start); row {
		if header != "" {
			lines = append(lines, "table header: "+header)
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
		if name == "" || strings.Contains(nq, textutil.NormText(name)) ||
			utf8.RuneCountInString(textutil.NormText(name)) < 2 {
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
	s := sentenceAt(body, h, h+utf8.RuneCountInString(name))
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

// ground keeps the facts whose quote occurs in the chunk and names their arguments, repairing spans whose offsets
// are off, and the mentions found where they say. It returns what it kept and how many facts it dropped.
func ground(ch Chunk, ex *Extraction) (*Extraction, int) {
	text := ch.Text
	out := &Extraction{Hints: ex.Hints}
	dropped := 0
	ntext := textutil.NormText(text)
	speakers := map[string]bool{}
	for _, m := range speakersRx.finditer(text) {
		speakers[strings.TrimSpace(m.group(1))] = true
	}
	for _, f := range ex.Facts {
		if !locate(text, f) || !namesTarget(f, ntext, speakers) {
			dropped++
			continue
		}
		f.Context = contextOf(ch, f.Start)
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

// namesTarget tells whether the quote of a fact names its object or value. An object that only the rest of the chunk
// names counts when the quote refers to it with a pronoun or it is one of the speakers. A number counts with or without
// the points between its thousands.
func namesTarget(f *RawFact, ntext string, speakers map[string]bool) bool {
	target := f.target()
	if target == "" || strings.Contains(textutil.NormText(f.Quote), textutil.NormText(target)) ||
		strings.Contains(textutil.EntityKey(f.Quote), textutil.EntityKey(target)) {
		return true
	}
	if !f.HasObject {
		return strings.Contains(textutil.EntityKey(textutil.Ungrouped(f.Quote)),
			textutil.EntityKey(textutil.Ungrouped(target)))
	}
	return strings.Contains(ntext, textutil.NormText(target)) &&
		(pronounRx.search(f.Quote) != nil || speakers[target])
}

// locate checks that a fact's quote is in the text and repairs its span, false when it is not there. A quote that
// differs from the text becomes the words of the text.
func locate(text string, f *RawFact) bool {
	if f.Quote != "" && sl(text, f.Start, f.End) == f.Quote {
		return true
	}
	start, end, ok := findQuote(text, f.Quote)
	if ok {
		f.Quote, f.Start, f.End = sl(text, start, end), start, end
	}
	return ok
}
