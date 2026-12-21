// Strings as the Python reference sees them: offsets count code points, a pattern search can look behind and
// ahead, and match, search, fullmatch, finditer and split behave as Python's re does. Every offset the domain
// stores or compares is a code-point offset, as ingest writes them.

package extraction

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

// rlen is the length of a string in code points.
func rlen(s string) int {
	return utf8.RuneCountInString(s)
}

// ascii tells whether a string has only one-byte code points, so byte offsets are code-point offsets.
func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// clamp keeps a Python slice bound inside [0, n], counting a negative bound from the end.
func clamp(i, n int) int {
	if i < 0 {
		i += n
		if i < 0 {
			return 0
		}
	}
	if i > n {
		return n
	}
	return i
}

// sl is s[a:b] in code points, with Python's slice rules.
func sl(s string, a, b int) string {
	if ascii(s) {
		n := len(s)
		a, b = clamp(a, n), clamp(b, n)
		if a >= b {
			return ""
		}
		return s[a:b]
	}
	r := []rune(s)
	n := len(r)
	a, b = clamp(a, n), clamp(b, n)
	if a >= b {
		return ""
	}
	return string(r[a:b])
}

// from is s[a:] in code points.
func from(s string, a int) string {
	return sl(s, a, rlen(s))
}

// upto is s[:b] in code points.
func upto(s string, b int) string {
	return sl(s, 0, b)
}

// byteToRune turns a byte offset of s into a code-point offset.
func byteToRune(s string, b int) int {
	if b < 0 {
		return b
	}
	return utf8.RuneCountInString(s[:b])
}

// find is s.find(sub, start) in code points.
func find(s, sub string, start int) int {
	n := rlen(s)
	start = clamp(start, n)
	rest := from(s, start)
	i := strings.Index(rest, sub)
	if i < 0 {
		return -1
	}
	return start + byteToRune(rest, i)
}

// rfind is s.rfind(sub, 0, end) in code points.
func rfind(s, sub string, end int) int {
	head := upto(s, end)
	i := strings.LastIndex(head, sub)
	if i < 0 {
		return -1
	}
	return byteToRune(head, i)
}

// pyStrip is str.strip() with no argument.
func pyStrip(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}

// pySplit is str.split() with no argument: runs of whitespace separate, empty pieces are dropped.
func pySplit(s string) []string {
	return strings.Fields(s)
}

// isSpace is str.isspace() for a non-empty string.
func isSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// rx is a compiled pattern with Python's three ways to apply it.
type rx struct {
	any, start, full *regexp2.Regexp
}

// compile builds a pattern; the flags are regexp2's (IgnoreCase, Multiline).
func compile(pat string, flags regexp2.RegexOptions) *rx {
	return &rx{any: regexp2.MustCompile(pat, flags), start: regexp2.MustCompile(`\A(?:`+pat+`)`, flags),
		full: regexp2.MustCompile(`\A(?:`+pat+`)\z`, flags)}
}

// match is one match: its span and groups in code points.
type match struct {
	m *regexp2.Match
}

// search is re.search: the first match anywhere, or nil.
func (r *rx) search(s string) *match {
	m, err := r.any.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	return &match{m}
}

// match is re.match: a match at the start, or nil.
func (r *rx) match(s string) *match {
	m, err := r.start.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	return &match{m}
}

// fullmatch is re.fullmatch.
func (r *rx) fullmatch(s string) bool {
	ok, err := r.full.MatchString(s)
	return err == nil && ok
}

// finditer lists every non-overlapping match in order.
func (r *rx) finditer(s string) []*match {
	var out []*match
	m, err := r.any.FindStringMatch(s)
	for err == nil && m != nil {
		out = append(out, &match{m})
		m, err = r.any.FindNextMatch(m)
	}
	return out
}

// split is re.split for a pattern without groups.
func (r *rx) split(s string) []string {
	var out []string
	pos := 0
	for _, m := range r.finditer(s) {
		out = append(out, sl(s, pos, m.start()))
		pos = m.end()
	}
	return append(out, from(s, pos))
}

// sub is re.sub with a literal replacement.
func (r *rx) sub(s, repl string) string {
	out, err := r.any.Replace(s, repl, -1, -1)
	if err != nil {
		return s
	}
	return out
}

// start is the match's first code point.
func (m *match) start() int {
	return m.m.Index
}

// end is one past the match's last code point.
func (m *match) end() int {
	return m.m.Index + m.m.Length
}

// text is the matched text.
func (m *match) text() string {
	return m.m.String()
}

// group is the text of group i, empty when it did not take part.
func (m *match) group(i int) string {
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return ""
	}
	return g.String()
}

// has tells whether group i took part in the match.
func (m *match) has(i int) bool {
	g := m.m.GroupByNumber(i)
	return g != nil && len(g.Captures) > 0
}

// gstart is where group i starts, -1 when it did not take part.
func (m *match) gstart(i int) int {
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return -1
	}
	return g.Index
}

// gend is where group i ends, -1 when it did not take part.
func (m *match) gend(i int) int {
	g := m.m.GroupByNumber(i)
	if g == nil || len(g.Captures) == 0 {
		return -1
	}
	return g.Index + g.Length
}

// escape is re.escape.
func escape(s string) string {
	return regexp2.Escape(s)
}
