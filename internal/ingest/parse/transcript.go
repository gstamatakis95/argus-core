// Transcripts: JSON exports, WebVTT and SRT subtitles, and plain speaker-labelled text. Each turn becomes a
// "turn" segment over the words its speaker said.

package parse

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	cueRe     = pyre(`(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})\s*-->\s*(\d{1,2}:\d{2}(?::\d{2})?[.,]\d{3})`)
	voiceRe   = pyre(`(?s)^<v\s+([^>]+)>(.*?)(?:</v>)?$`)
	speakerRe = pyre(`(?s)^([A-Z][\w .'\-()]{0,48}?):\s+(.*)$`)
	blockRe   = pyre(`\n\s*\n`)
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	stampRe   = pyre(`^\s*[\[(]?\d{1,2}:\d{2}(?::\d{2})?(?:[.,]\d+)?[\])]?\s*[-–]?\s*`)
	nameRe    = pyre(`^[A-Z][\w.'\-]*(?: (?:[A-Z(][\w.'\-()]*|de|van|von|der|la|bin|al)){0,3}$`)
)

// Turn is one speaker's turn before it is laid out: speaker, text, role and start time as given.
type Turn struct {
	Speaker any
	Text    any
	Role    any
	T       any
}

// BuildTranscript lays turns out as "Speaker: words" lines, one turn segment per line over the words.
func BuildTranscript(ref, title string, turns []Turn, meta map[string]any) RawDoc {
	roles := map[string]any{}
	if ps, ok := meta["participants"].([]any); ok {
		for _, p := range ps {
			if d, ok := p.(map[string]any); ok {
				roles[pyStr(d["name"])] = d["role"]
			}
		}
	}
	var body textBuf
	segs := []Segment{}
	for _, t := range turns {
		text := ""
		if t.Text != nil {
			text = strings.Join(fields(pyStr(t.Text)), " ")
		}
		if text == "" {
			continue
		}
		speaker := strip(pyStr(or(t.Speaker, "Unknown")))
		prefix := speaker + ": "
		start := body.Len() + runeLen(prefix)
		body.add(prefix, text, "\n")
		segs = append(segs, Segment{Start: start, End: start + runeLen(text), Kind: "turn", Speaker: speaker,
			Role: optStr(or(t.Role, roles[speaker])), TStart: optStr(t.T), Meta: map[string]any{}})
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
	meta := map[string]any{}
	for k, v := range d {
		if k != "turns" && k != "title" {
			meta[k] = v
		}
	}
	var turns []Turn
	if ts, ok := d["turns"].([]any); ok {
		for _, x := range ts {
			if t, ok := x.(map[string]any); ok {
				turns = append(turns, Turn{Speaker: t["speaker"], Text: textOf(t), Role: t["role"], T: t["t"]})
			}
		}
	}
	if ref == "" {
		ref = optStr(d["id"])
		if _, ok := d["id"]; !ok {
			ref = "transcript"
		}
	}
	title, ok := d["title"]
	if !ok {
		title = ref
	}
	return BuildTranscript(ref, optStr(title), turns, meta)
}

// textOf is a turn's text as Python reads t.get("text", "").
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

// TranscriptJSONText parses a transcript export from JSON text.
func TranscriptJSONText(data, ref string) (RawDoc, error) {
	var d map[string]any
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		return RawDoc{}, err
	}
	return TranscriptJSON(d, ref), nil
}

// VTTSRT reads WebVTT and SRT, which share the cue shape; speakers come from <v Name> tags or a "Name:" prefix,
// and a cue with no new speaker continues the turn before it.
func VTTSRT(text, ref, title string, meta map[string]any) RawDoc {
	var turns []Turn
	for _, block := range blockRe.Split(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		var lines []string
		for _, ln := range strings.Split(strip(block), "\n") {
			if strip(ln) != "" {
				lines = append(lines, ln)
			}
		}
		idx := -1
		for i, ln := range lines {
			if cueRe.MatchString(ln) {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		t0 := cueRe.FindStringSubmatch(lines[idx])[1]
		payload := strip(strings.Join(lines[idx+1:], " "))
		speaker, said := "", tagRe.ReplaceAllString(payload, "")
		m := voiceRe.FindStringSubmatch(payload)
		if m == nil {
			m = speakerRe.FindStringSubmatch(payload)
		}
		if m != nil {
			speaker, said = strip(m[1]), strip(m[2])
		}
		if len(turns) > 0 && (m == nil || speaker == turns[len(turns)-1].Speaker) {
			last := &turns[len(turns)-1]
			last.Text = last.Text.(string) + " " + said
			continue
		}
		if m == nil {
			speaker = "Unknown"
		}
		turns = append(turns, Turn{Speaker: speaker, T: t0, Text: said})
	}
	return BuildTranscript(ref, firstOf(title, ref), turns, meta)
}

// firstOf returns the first non-empty string.
func firstOf(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// TranscriptText reads "Name: words" lines; a line with no speaker continues the turn before it.
func TranscriptText(text, ref, title string, meta map[string]any) RawDoc {
	var turns []Turn
	for _, ln := range splitLines(text) {
		s := strip(ln)
		m := speakerRe.FindStringSubmatch(s)
		switch {
		case m != nil:
			turns = append(turns, Turn{Speaker: strip(m[1]), Text: m[2]})
		case s != "" && len(turns) > 0:
			turns[len(turns)-1].Text = turns[len(turns)-1].Text.(string) + " " + s
		case s != "":
			turns = append(turns, Turn{Speaker: "Unknown", Text: s})
		}
	}
	return BuildTranscript(ref, firstOf(title, ref), turns, meta)
}

// LooksLikeTranscript tells speaker-labelled lines ("Dana: hello") apart from prose: at least two people who
// each speak more than once, with enough of the lines theirs.
func LooksLikeTranscript(lines []string) bool {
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

// TranscriptFromLines reads speaker-labelled lines with optional time stamps ("[00:00:09] Sam: hi").
func TranscriptFromLines(lines []string, ref, title string, meta map[string]any) RawDoc {
	var turns []Turn
	for _, ln := range lines {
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
			var t any
			if loc != nil {
				t = strings.Trim(s[:loc[1]], " []()-–")
			}
			turns = append(turns, Turn{Speaker: strip(m[1]), Text: m[2], T: t})
		case len(turns) > 0:
			turns[len(turns)-1].Text = turns[len(turns)-1].Text.(string) + " " + rest
		default:
			turns = append(turns, Turn{Speaker: "Unknown", Text: rest})
		}
	}
	return BuildTranscript(ref, firstOf(title, ref), turns, meta)
}
