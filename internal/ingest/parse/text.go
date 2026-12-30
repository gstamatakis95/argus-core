// Package parse turns sources into text: transcripts, pages, PDF, Word, PowerPoint, spreadsheets, Markdown, plain
// text, HTML, subtitles and JSON exports. Every file becomes a RawDoc with one canonical body and segments that carry
// offsets into it. Offsets count Unicode code points.
package parse

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
)

// Segment is a span of the body: a speaker turn, a page section or a table. Start and End count code points.
type Segment struct {
	Start   int            `json:"start"`
	End     int            `json:"end"`
	Kind    string         `json:"kind"`
	Speaker string         `json:"speaker,omitempty"`
	Role    string         `json:"role,omitempty"`
	Heading string         `json:"heading,omitempty"`
	TStart  string         `json:"t_start,omitempty"`
	Meta    map[string]any `json:"meta"`
}

// RawDoc is one source before it is stored: its kind (transcript or page), stable reference, title, body,
// segments and metadata.
type RawDoc struct {
	SourceType string         `json:"source_type"`
	SourceRef  string         `json:"source_ref"`
	Title      string         `json:"title"`
	Body       string         `json:"body"`
	Segments   []Segment      `json:"segments"`
	Meta       map[string]any `json:"meta"`
	// Line and Rank are where the source came in, for one of a queue that keeps an order (ports/stream).
	Line string `json:"-"`
	Rank string `json:"-"`
}

// Unreadable is a file that cannot be turned into text. The message is written for the person who dropped it.
type Unreadable struct {
	Msg string
}

// Error returns the message.
func (u *Unreadable) Error() string {
	return u.Msg
}

// Unwrap is the kind of refusal it is.
func (u *Unreadable) Unwrap() error { return fault.ErrInvalid }

// unreadable builds an Unreadable error.
func unreadable(msg string) error {
	return &Unreadable{Msg: msg}
}

// isSpace tells whether a character is whitespace, the four separators below the space included.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// fields splits a text at whitespace.
func fields(s string) []string {
	return strings.FieldsFunc(s, isSpace)
}

// strip cuts the whitespace at both ends.
func strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

// rstrip cuts the whitespace at the end.
func rstrip(s string) string {
	return strings.TrimRightFunc(s, isSpace)
}

// lstrip cuts the whitespace at the start.
func lstrip(s string) string {
	return strings.TrimLeftFunc(s, isSpace)
}

// squash collapses every run of whitespace (no-break spaces included) to one space and trims the ends.
// It writes word by word: a list of the words of a long text takes many times the memory of the text.
func squash(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for word := range strings.FieldsFuncSeq(s, isSpace) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(word)
	}
	return b.String()
}

// splitLines splits a text at every kind of line break Unicode has, and leaves the breaks out.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			start = i + n
		case '\r':
			out = append(out, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				n++
			}
			start = i + n
		}
		i += n
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// runeLen counts code points.
func runeLen(s string) int {
	return utf8.RuneCountInString(s)
}

// textBuf builds a body and knows its length in code points and in bytes.
type textBuf struct {
	b strings.Builder
	n int
	l *limits
}

// add appends text.
func (t *textBuf) add(parts ...string) {
	for _, s := range parts {
		t.l.wrote(len(s))
		t.b.WriteString(s)
		t.n += utf8.RuneCountInString(s)
	}
}

// Len is the length in code points.
func (t *textBuf) Len() int {
	return t.n
}

// mark is a position of the buffer, in code points and in bytes.
func (t *textBuf) mark() [2]int {
	return [2]int{t.n, t.b.Len()}
}

// since returns the text written after a mark.
func (t *textBuf) since(m [2]int) string {
	return t.b.String()[m[1]:]
}

// String returns the body.
func (t *textBuf) String() string {
	return t.b.String()
}

// unicodeRE compiles a pattern whose \w, \d and \s mean the letters, digits and whitespace of Unicode, where Go's mean
// ASCII only.
func unicodeRE(p string) *regexp.Regexp {
	const word, digit, space = `\p{L}\p{N}_`, `\p{Nd}`, `\t-\r\x{1c}-\x{20}\x{85}\p{Z}`
	var b strings.Builder
	inClass := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\\' && i+1 < len(p):
			cls := map[byte]string{'w': word, 'd': digit, 's': space}[p[i+1]]
			neg := map[byte]string{'W': word, 'D': digit, 'S': space}[p[i+1]]
			switch {
			case neg != "" && !inClass:
				b.WriteString("[^" + neg + "]")
			case cls != "" && inClass:
				b.WriteString(cls)
			case cls != "":
				b.WriteString("[" + cls + "]")
			default:
				b.WriteString(p[i : i+2])
			}
			i++
			continue
		case c == '[' && !inClass:
			inClass = true
		case c == ']' && inClass:
			inClass = false
		}
		b.WriteByte(c)
	}
	return regexp.MustCompile(b.String())
}

// or returns the first value that says something, else the last.
func or(vals ...any) any {
	for _, v := range vals {
		if loose.Present(v) {
			return v
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return vals[len(vals)-1]
}

// optStr is a string value, or "" for None.
func optStr(v any) string {
	if v == nil {
		return ""
	}
	return loose.Show(v)
}
