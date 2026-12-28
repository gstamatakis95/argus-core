// PII redaction. The default redactor replaces e-mail addresses, card numbers, social security numbers and phone
// numbers with stable tokens (the same value always gives the same token), so identity keys such as e-mail addresses
// still resolve entities. Letters and digits of every script count. Offsets count code points.

package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
)

// Edit is one replacement: the span [Start, End) of the input became [NewStart, NewEnd) of the output.
type Edit struct {
	Start, End, NewStart, NewEnd int
}

// PII is one value a redactor replaced.
type PII struct {
	Token    string `json:"token"`
	Original string `json:"original"`
	Kind     string `json:"kind"`
}

// Redactor takes PII out of a text, saying where it edited and what it replaced.
type Redactor interface {
	Redact(text string) (string, []Edit, []PII)
}

// piiPatterns find each kind of PII in the shape of a text. The first group is the value. What stands before it may be
// part of the match.
var piiPatterns = []struct {
	kind string
	rx   *regexp.Regexp
}{
	{"EMAIL", regexp.MustCompile(`\b([\w.+-]+@[\w-]+(?:\.[\w-]+)+)\b`)},
	{"CARD", regexp.MustCompile(`\b((?:\d[ -]?){13,16})\b`)},
	{"SSN", regexp.MustCompile(`\b(\d{3}-\d{2}-\d{4})\b`)},
	{"PHONE", regexp.MustCompile(`(?:^|[^\w-])(\+?\d{1,3}[ .-]?\(?\d{2,4}\)?[ .-]\d{3,4}[ .-]\d{3,4})\b`)},
}

// shape writes a text with one byte for each code point, so that the patterns, which know ASCII only, see the letters
// and digits of every script, and a place in the shape is a place in the text.
func shape(text []rune) []byte {
	out := make([]byte, len(text))
	for i, r := range text {
		switch {
		case r <= unicode.MaxASCII:
			out[i] = byte(r)
		case unicode.IsDigit(r):
			out[i] = '0'
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			out[i] = 'x'
		}
	}
	return out
}

// RegexRedactor is the default redactor.
type RegexRedactor struct{}

// hit is one match of a PII pattern, in code points.
type hit struct {
	start, end int
	kind       string
}

// hitsOf finds the PII of a text in the order of the text. A match that overlaps an earlier kind's is skipped.
func hitsOf(text []rune) []hit {
	var hits []hit
	shaped, taken := shape(text), make([]bool, len(text))
	for _, p := range piiPatterns {
		for _, m := range p.rx.FindAllSubmatchIndex(shaped, -1) {
			start, end := m[2], m[3]
			if slices.Contains(taken[start:end], true) {
				continue
			}
			for i := start; i < end; i++ {
				taken[i] = true
			}
			hits = append(hits, hit{start, end, p.kind})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int { return a.start - b.start })
	return hits
}

// Redact replaces every PII value with its token.
func (RegexRedactor) Redact(text string) (string, []Edit, []PII) {
	runes := []rune(text)
	var out []rune
	var edits []Edit
	var mapping []PII
	pos := 0
	for _, h := range hitsOf(runes) {
		val := string(runes[h.start:h.end])
		sum := sha256.Sum256([]byte(strings.ToLower(val)))
		token := "[" + h.kind + "_" + hex.EncodeToString(sum[:])[:8] + "]"
		out = append(out, runes[pos:h.start]...)
		edits = append(edits, Edit{h.start, h.end, len(out), len(out) + len(token)})
		out = append(out, []rune(token)...)
		mapping = append(mapping, PII{Token: token, Original: val, Kind: h.kind})
		pos = h.end
	}
	return string(append(out, runes[pos:]...)), edits, mapping
}

// notRedacted are the metadata that keep their words: what says when a document holds, which has to name other sources
// as they are called, and which file was dropped by whom.
var notRedacted = append([]string{metaUpload}, periodKeys...)

// redacted is a source without PII in its body, its title, its segments and its metadata, and what was replaced.
func redacted(r Redactor, raw parse.RawDoc) (parse.RawDoc, []PII) {
	body, edits, found := r.Redact(raw.Body)
	hide := func(s string) string {
		out, _, more := r.Redact(s)
		for _, p := range more {
			if !slices.Contains(found, p) {
				found = append(found, p)
			}
		}
		return out
	}
	raw.Body, raw.Title = body, hide(raw.Title)
	segs := make([]parse.Segment, len(raw.Segments))
	for i, s := range raw.Segments {
		s.Start, s.End = remap(s.Start, edits), remap(s.End, edits)
		s.Speaker, s.Heading, s.Meta = hide(s.Speaker), hide(s.Heading), changedTexts(s.Meta, hide)
		segs[i] = s
	}
	raw.Segments = segs
	meta := changedTexts(raw.Meta, hide)
	for _, k := range notRedacted {
		if v, ok := raw.Meta[k]; ok {
			meta[k] = v
		}
	}
	raw.Meta = meta
	return raw, found
}

// remap moves an offset of the input to the output: past an edit it shifts, inside one it goes to its end.
func remap(pos int, edits []Edit) int {
	shift := 0
	for _, e := range edits {
		switch {
		case pos >= e.End:
			shift = e.NewEnd - e.End
		case pos > e.Start:
			return e.NewEnd
		default:
			return pos + shift
		}
	}
	return pos + shift
}

// Remap moves an offset of a text to where it lands after redaction.
func Remap(pos int, edits []Edit) int {
	return remap(pos, edits)
}
