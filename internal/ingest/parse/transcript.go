// Transcripts: JSON exports, WebVTT and SRT subtitles, and plain speaker-labelled text. Each turn becomes a
// "turn" segment over the words its speaker said.

package parse

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

var (
	cueRe     = unicodeRE(`(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})\s*-->\s*(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})`)
	voiceRe   = unicodeRE(`(?s)^<v\s+([^>]+)>(.*?)(?:</v>)?$`)
	speakerRe = unicodeRE(`(?s)^([A-Z][\w .'\-()]{0,48}?):\s+(.*)$`)
	blockRe   = unicodeRE(`\n\s*\n`)
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	stampRe   = unicodeRE(`^\s*[\[(]?\d{1,2}:\d{2}(?::\d{2})?(?:[.,]\d+)?[\])]?\s*[-–]?\s*`)
	nameRe    = unicodeRE(`^[A-Z][\w.'\-]*(?: (?:[A-Z(][\w.'\-()]*|de|van|von|der|la|bin|al)){0,3}$`)
)

// turn is one speaker's turn before it is laid out: speaker, text, role and start time as given.
type turn struct {
	Speaker any
	Text    any
	Role    any
	T       any
}

// turnList collects turns. What continues a turn is joined to it only when the next one starts, so a turn of many lines
// is copied once.
type turnList struct {
	l     *limits
	turns []turn
	rest  []string
}

// add starts a turn.
func (t *turnList) add(x turn) {
	t.join()
	t.l.made(itemPart)
	t.turns = append(t.turns, x)
}

// more continues the last turn.
func (t *turnList) more(words string) {
	t.l.tick(1)
	t.rest = append(t.rest, words)
}

// join gives the last turn what continued it.
func (t *turnList) join() {
	if len(t.rest) > 0 {
		last := &t.turns[len(t.turns)-1]
		last.Text = loose.Show(last.Text) + " " + strings.Join(t.rest, " ")
		t.rest = nil
	}
}

// all returns the turns.
func (t *turnList) all() []turn {
	t.join()
	return t.turns
}

// inLine returns the turns with the words of each on one line, for a source that breaks lines only to fit them.
func (t *turnList) inLine() []turn {
	out := t.all()
	for i := range out {
		out[i].Text = squash(loose.Show(out[i].Text))
	}
	return out
}

// buildTranscript lays turns out as "Speaker: words", one below the other, with a segment over the words of each. The
// words stay exactly as they are given, line breaks included.
func buildTranscript(l *limits, ref, title string, turns []turn, meta map[string]any) RawDoc {
	roles := map[string]any{}
	if ps, ok := meta["participants"].([]any); ok {
		for _, p := range ps {
			if d, ok := p.(map[string]any); ok {
				roles[loose.Show(d["name"])] = d["role"]
			}
		}
	}
	body := textBuf{l: l}
	segs := []Segment{}
	for _, t := range turns {
		text := ""
		if t.Text != nil {
			text = loose.Show(t.Text)
		}
		if strip(text) == "" {
			continue
		}
		speaker := strip(loose.Show(or(t.Speaker, "Unknown")))
		prefix := speaker + ": "
		start := body.Len() + utf8.RuneCountInString(prefix)
		body.add(prefix, text, "\n")
		l.made(segmentPart)
		segs = append(segs, Segment{Start: start, End: start + utf8.RuneCountInString(text), Kind: "turn",
			Speaker: speaker,
			Role:    optStr(or(t.Role, roles[speaker])), TStart: optStr(t.T), Meta: map[string]any{}})
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return RawDoc{SourceType: "transcript", SourceRef: ref, Title: title, Body: body.String(), Segments: segs,
		Meta: meta}
}

// TranscriptJSON reads a transcript export: {"id", "title", "turns": [{"speaker", "text", "role", "t"}], ...}.
// Everything but the turns and the title is kept as metadata.
func TranscriptJSON(d map[string]any, ref string) RawDoc {
	return transcriptJSON(nil, d, ref)
}

// transcriptJSON is TranscriptJSON inside the budgets of a file.
func transcriptJSON(l *limits, d map[string]any, ref string) RawDoc {
	meta := map[string]any{}
	for k, v := range d {
		if k != "turns" && k != "title" {
			meta[k] = v
		}
	}
	var turns []turn
	if ts, ok := d["turns"].([]any); ok {
		for _, x := range ts {
			if t, ok := x.(map[string]any); ok {
				turns = append(turns, turn{Speaker: t["speaker"], Text: textOf(t), Role: t["role"], T: t["t"]})
			}
		}
	}
	if ref == "" {
		ref = optStr(d["id"])
	}
	title, ok := d["title"]
	if !ok {
		title = cmp.Or(ref, "transcript")
	}
	return buildTranscript(l, ref, optStr(title), turns, meta)
}

// textOf is a turn's text, empty when the turn has none.
func textOf(t map[string]any) any {
	v, ok := t["text"]
	if !ok {
		return ""
	}
	if v == nil {
		return "None"
	}
	return v
}

// transcriptJSONText is TranscriptJSONText inside the budgets of a file.
func transcriptJSONText(l *limits, data, ref string) (RawDoc, error) {
	l.made(itemPart * jsonValues(data))
	var d map[string]any
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return RawDoc{}, err
	}
	return transcriptJSON(l, d, ref), nil
}

// jsonValues counts the places in a JSON text where a value of a list or an object can start.
func jsonValues(data string) int {
	n, quoted := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && (c == ',' || c == '[' || c == '{'):
			n++
		}
	}
	return n
}

// VTTSRT reads WebVTT and SRT, which share the cue shape. Speakers come from <v Name> tags or a "Name:" prefix,
// and a cue with no new speaker continues the turn before it.
func VTTSRT(text, ref, title string, meta map[string]any) RawDoc {
	return vttsrt(nil, text, ref, title, meta)
}

// vttsrt is VTTSRT inside the budgets of a file.
func vttsrt(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * strings.Count(text, "\n"))
	t := &turnList{l: l}
	for _, block := range blockRe.Split(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		l.tick(1 + len(block)/64)
		t0, payload, ok := cue(block)
		if !ok {
			continue
		}
		speaker, said := "", tagRe.ReplaceAllString(payload, "")
		m := voiceRe.FindStringSubmatch(payload)
		if m == nil {
			m = speakerRe.FindStringSubmatch(payload)
		}
		if m != nil {
			speaker, said = strip(m[1]), strip(m[2])
		}
		if n := len(t.turns); n > 0 && (m == nil || speaker == t.turns[n-1].Speaker) {
			t.more(said)
			continue
		}
		if m == nil {
			speaker = "Unknown"
		}
		t.add(turn{Speaker: speaker, T: t0, Text: said})
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}

// cue reads the start time and the words of one subtitle, ok is false for a block that is none.
func cue(block string) (start, words string, ok bool) {
	var lines []string
	for ln := range strings.SplitSeq(strip(block), "\n") {
		if strip(ln) != "" {
			lines = append(lines, ln)
		}
	}
	for i, ln := range lines {
		if m := cueRe.FindStringSubmatch(ln); m != nil {
			return m[1], strip(strings.Join(lines[i+1:], " ")), true
		}
	}
	return "", "", false
}

// TranscriptText reads "Name: words" lines, a line with no speaker continues the turn before it.
func TranscriptText(text, ref, title string, meta map[string]any) RawDoc {
	return transcriptText(nil, text, ref, title, meta)
}

// transcriptText is TranscriptText inside the budgets of a file.
func transcriptText(l *limits, text, ref, title string, meta map[string]any) RawDoc {
	l.made(itemPart * (strings.Count(text, "\n") + strings.Count(text, "\r")))
	t := &turnList{l: l}
	for _, ln := range splitLines(text) {
		l.tick(1 + len(ln)/64)
		s := strip(ln)
		m := speakerRe.FindStringSubmatch(s)
		switch {
		case m != nil:
			t.add(turn{Speaker: strip(m[1]), Text: m[2]})
		case s != "" && len(t.turns) > 0:
			t.more(s)
		case s != "":
			t.add(turn{Speaker: "Unknown", Text: s})
		}
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}

// looksLikeTranscript tells speaker-labelled lines ("Dana: hello") apart from prose: at least two people who
// each speak more than once, with enough of the lines theirs.
func looksLikeTranscript(lines []string) bool {
	var full []string
	for _, ln := range lines {
		if strip(ln) != "" {
			full = append(full, ln)
		}
	}
	who := map[string]int{}
	for _, ln := range full {
		m := speakerRe.FindStringSubmatch(stampRe.ReplaceAllString(strip(ln), ""))
		if m != nil && nameRe.MatchString(strip(m[1])) {
			who[strip(m[1])]++
		}
	}
	people, turns := 0, 0
	for _, n := range who {
		if n >= 2 {
			people++
			turns += n
		}
	}
	return people >= 2 && turns >= 4 && float64(turns) >= 0.3*float64(len(full))
}

// transcriptFromLines reads speaker-labelled lines with optional time stamps ("[00:00:09] Sam: hi").
func transcriptFromLines(l *limits, lines []string, ref, title string, meta map[string]any) RawDoc {
	t := &turnList{l: l}
	for _, ln := range lines {
		l.tick(1 + len(ln)/64)
		s := strip(ln)
		if s == "" {
			continue
		}
		loc := stampRe.FindStringIndex(s)
		rest := s
		if loc != nil {
			rest = s[loc[1]:]
		}
		m := speakerRe.FindStringSubmatch(rest)
		switch {
		case m != nil && nameRe.MatchString(strip(m[1])):
			var at any
			if loc != nil {
				at = strings.Trim(s[:loc[1]], " []()-–")
			}
			t.add(turn{Speaker: strip(m[1]), Text: m[2], T: at})
		case len(t.turns) > 0:
			t.more(rest)
		default:
			t.add(turn{Speaker: "Unknown", Text: rest})
		}
	}
	return buildTranscript(l, ref, cmp.Or(title, ref), t.inLine(), meta)
}
