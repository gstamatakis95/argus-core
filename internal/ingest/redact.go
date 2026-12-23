// PII redaction. The default redactor replaces e-mail addresses, card numbers, social security numbers and phone
// numbers with stable tokens (the same value always gives the same token), so identity keys such as e-mail addresses
// still resolve entities. The patterns look around a match, so they run on a backtracking engine, with Unicode word,
// digit and boundary rules. Offsets count code points.

package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/dlclark/regexp2"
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

const unicodeWord = `[\p{L}\p{N}_]`

// unicodePattern rewrites \w, \d and \b into explicit Unicode classes and lookarounds.
func unicodePattern(p string) *regexp2.Regexp {
	b := `(?:(?<=` + unicodeWord + `)(?!` + unicodeWord + `)|(?<!` + unicodeWord + `)(?=` + unicodeWord + `))`
	r := strings.NewReplacer(`\w`, `\p{L}\p{N}_`, `\d`, `\p{Nd}`, `\b`, b)
	return regexp2.MustCompile(r.Replace(p), regexp2.None)
}

var piiPatterns = []struct {
	kind string
	rx   *regexp2.Regexp
}{
	{"EMAIL", unicodePattern(`\b[\w.+-]+@[\w-]+(?:\.[\w-]+)+\b`)},
	{"CARD", unicodePattern(`\b(?:\d[ -]?){13,16}\b`)},
	{"SSN", unicodePattern(`\b\d{3}-\d{2}-\d{4}\b`)},
	{"PHONE", unicodePattern(`(?<![\w-])\+?\d{1,3}[ .-]?\(?\d{2,4}\)?[ .-]\d{3,4}[ .-]\d{3,4}\b`)},
}

// RegexRedactor is the default redactor.
type RegexRedactor struct{}

// hit is one match of a PII pattern, in code points.
type hit struct {
	start, end int
	kind, val  string
}

// Redact replaces every PII value with its token. A match that overlaps an earlier kind's is skipped.
func (RegexRedactor) Redact(text string) (string, []Edit, []PII) {
	runes := []rune(text)
	var hits []hit
	for _, p := range piiPatterns {
		m, _ := p.rx.FindRunesMatch(runes)
		for m != nil {
			s, e := m.Index, m.Index+m.Length
			if !overlaps(hits, s, e) {
				hits = append(hits, hit{s, e, p.kind, m.String()})
			}
			m, _ = p.rx.FindNextMatch(m)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if a.end != b.end {
			return a.end < b.end
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.val < b.val
	})
	var out []rune
	var edits []Edit
	var mapping []PII
	pos := 0
	for _, h := range hits {
		sum := sha256.Sum256([]byte(strings.ToLower(h.val)))
		token := "[" + h.kind + "_" + hex.EncodeToString(sum[:])[:8] + "]"
		out = append(out, runes[pos:h.start]...)
		n := len([]rune(token))
		edits = append(edits, Edit{h.start, h.end, len(out), len(out) + n})
		out = append(out, []rune(token)...)
		mapping = append(mapping, PII{Token: token, Original: h.val, Kind: h.kind})
		pos = h.end
	}
	return string(append(out, runes[pos:]...)), edits, mapping
}

// overlaps tells whether [s, e) overlaps a hit already taken.
func overlaps(hits []hit, s, e int) bool {
	for _, h := range hits {
		if s < h.end && h.start < e {
			return true
		}
	}
	return false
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
