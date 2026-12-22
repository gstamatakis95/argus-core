// Package parse turns sources into text: transcripts, pages, PDF, Word, PowerPoint, Markdown, plain text, HTML,
// subtitles and JSON exports (the port of the parsers in Python's ingest.py and files.py). Every file becomes a
// RawDoc with one canonical body and segments that carry offsets into it. Offsets count Unicode code points, as
// Python's string indices do, so a span means the same text in both implementations.
package parse

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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
}

// Unreadable is a file that cannot be turned into text. The message is written for the person who dropped it.
type Unreadable struct {
	Msg string
}

// Error returns the message.
func (u *Unreadable) Error() string {
	return u.Msg
}

// unreadable builds an Unreadable error.
func unreadable(msg string) error {
	return &Unreadable{Msg: msg}
}

// isSpace is Python's str.isspace for one character.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// fields is Python's str.split() with no arguments.
func fields(s string) []string {
	return strings.FieldsFunc(s, isSpace)
}

// strip is Python's str.strip() with no arguments.
func strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

// rstrip is Python's str.rstrip() with no arguments.
func rstrip(s string) string {
	return strings.TrimRightFunc(s, isSpace)
}

// lstrip is Python's str.lstrip() with no arguments.
func lstrip(s string) string {
	return strings.TrimLeftFunc(s, isSpace)
}

// squash collapses every run of whitespace (no-break spaces included) to one space and trims the ends.
func squash(s string) string {
	return strings.Join(fields(strings.ReplaceAll(s, "\u00a0", " ")), " ")
}

// splitLines is Python's str.splitlines(): every line boundary Python knows, without the boundaries.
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

// runeLen counts code points, as Python's len() does.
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

// pyre compiles a Python regular expression whose \w, \d and \s mean what they mean in Python 3 (Unicode letters,
// digits and whitespace) rather than their ASCII meaning in Go.
func pyre(p string) *regexp.Regexp {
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

// pyStr is Python's str() of a decoded JSON value.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// Truthy is Python's truth value of a decoded JSON value.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// or returns the first truthy value, Python's `a or b`.
func or(vals ...any) any {
	for _, v := range vals {
		if Truthy(v) {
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
	return pyStr(v)
}
