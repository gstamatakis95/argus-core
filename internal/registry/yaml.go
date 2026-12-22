// A YAML writer that gives byte-for-byte what PyYAML's safe_dump(sort_keys=False) gives for the LinkML export:
// block mappings, indentless sequences, the same choice between plain, single- and double-quoted scalars, and
// the same folding of long scalars at 80 columns.

package registry

import (
	"fmt"
	"regexp"
	"strings"
)

// yamlMap is a mapping that keeps its key order.
type yamlMap []yamlKV

// yamlKV is one key and value of a mapping.
type yamlKV struct {
	K string
	V any
}

const yamlWidth = 80

var yamlImplicit = []*regexp.Regexp{
	regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`),
	regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?` +
		`|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`),
	regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+` +
		`|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`),
	regexp.MustCompile(`^(?:<<)$`),
	regexp.MustCompile(`^(?:~|null|Null|NULL|)$`),
	regexp.MustCompile(`^(?:[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]|[0-9][0-9][0-9][0-9]-[0-9][0-9]?-[0-9][0-9]?` +
		`(?:[Tt]|[ \t]+)[0-9][0-9]?:[0-9][0-9]:[0-9][0-9](?:\.[0-9]*)?` +
		`(?:[ \t]*(?:Z|[-+][0-9][0-9]?(?::[0-9][0-9])?))?)$`),
	regexp.MustCompile(`^(?:=)$`),
}

var yamlEscapes = map[rune]string{0: "0", 0x07: "a", 0x08: "b", 0x09: "t", 0x0A: "n", 0x0B: "v", 0x0C: "f",
	0x0D: "r", 0x1B: "e", '"': `"`, '\\': `\`, 0x85: "N", 0xA0: "_", 0x2028: "L", 0x2029: "P"}

// yamlWriter writes YAML and tracks the column, for folding.
type yamlWriter struct {
	b      strings.Builder
	column int
	white  bool
}

// toYAML writes a document.
func toYAML(v yamlMap) string {
	w := &yamlWriter{white: true}
	w.mapping(v, 0, true)
	return w.b.String() + "\n"
}

// write appends text.
func (w *yamlWriter) write(s string) {
	w.b.WriteString(s)
	w.column += len([]rune(s))
	w.white = false
}

// newline starts a line at an indent.
func (w *yamlWriter) newline(indent int) {
	w.b.WriteString("\n" + strings.Repeat(" ", indent))
	w.column = indent
	w.white = true
}

// mapping writes a block mapping whose keys sit at indent.
func (w *yamlWriter) mapping(m yamlMap, indent int, first bool) {
	for i, kv := range m {
		if i > 0 || !first {
			w.newline(indent)
		}
		w.scalar(kv.K, indent+2, true)
		w.write(":")
		w.value(kv.V, indent)
	}
}

// value writes the value of a key whose mapping sits at indent.
func (w *yamlWriter) value(v any, indent int) {
	switch x := v.(type) {
	case yamlMap:
		if len(x) == 0 {
			w.write(" {}")
			return
		}
		w.mapping(x, indent+2, false)
	case []string:
		if len(x) == 0 {
			w.write(" []")
			return
		}
		for _, s := range x {
			w.newline(indent)
			w.write("-")
			w.scalar(s, indent+2, false)
		}
	case bool:
		w.write(fmt.Sprintf(" %t", x))
	case string:
		w.scalar(x, indent+2, false)
	default:
		w.write(" null")
	}
}

// yamlAnalysis is what a scalar allows (PyYAML's analyze_scalar).
type yamlAnalysis struct {
	empty, multiline, plain, single bool
}

// analyze decides which styles a scalar allows in block context.
func analyze(s string) yamlAnalysis {
	if s == "" {
		return yamlAnalysis{empty: true, single: true}
	}
	f := scanScalar([]rune(s))
	a := yamlAnalysis{multiline: f.lineBreaks, plain: true, single: true}
	if f.leadingSpace || f.leadingBreak || f.trailingSpace || f.trailingBreak || f.lineBreaks || f.blockIndicators {
		a.plain = false
	}
	if f.breakSpace || f.spaceBreak || f.special {
		a.plain, a.single = false, false
	}
	return a
}

// scalarFlags are the facts analyze_scalar collects.
type scalarFlags struct {
	blockIndicators, lineBreaks, special bool
	leadingSpace, leadingBreak           bool
	trailingSpace, trailingBreak         bool
	breakSpace, spaceBreak               bool
}

// isYAMLSpace tells whether a rune counts as whitespace for indicators.
func isYAMLSpace(r rune) bool {
	return strings.ContainsRune("\x00 \t\r\n\u0085\u2028\u2029", r)
}

// isYAMLBreak tells whether a rune is a line break.
func isYAMLBreak(r rune) bool {
	return strings.ContainsRune("\n\u0085\u2028\u2029", r)
}

// scanScalar walks a scalar as analyze_scalar does.
func scanScalar(rs []rune) scalarFlags {
	var f scalarFlags
	if strings.HasPrefix(string(rs), "---") || strings.HasPrefix(string(rs), "...") {
		f.blockIndicators = true
	}
	preceded, prevSpace, prevBreak := true, false, false
	for i, ch := range rs {
		followed := i+1 >= len(rs) || isYAMLSpace(rs[i+1])
		f.blockIndicators = f.blockIndicators || indicator(ch, i, preceded, followed)
		if isYAMLBreak(ch) {
			f.lineBreaks = true
		}
		if ch != '\n' && (ch < 0x20 || ch > 0x7E) {
			f.special = true
		}
		prevSpace, prevBreak = f.spacing(ch, i == 0, i == len(rs)-1, prevSpace, prevBreak)
		preceded = isYAMLSpace(ch)
	}
	return f
}

// spacing records leading, trailing and adjacent spaces and breaks, and returns what the rune was.
func (f *scalarFlags) spacing(ch rune, first, last, prevSpace, prevBreak bool) (bool, bool) {
	switch {
	case ch == ' ':
		f.leadingSpace = f.leadingSpace || first
		f.trailingSpace = f.trailingSpace || last
		f.breakSpace = f.breakSpace || prevBreak
		return true, false
	case isYAMLBreak(ch):
		f.leadingBreak = f.leadingBreak || first
		f.trailingBreak = f.trailingBreak || last
		f.spaceBreak = f.spaceBreak || prevSpace
		return false, true
	}
	return false, false
}

// indicator tells whether a rune at a position makes a scalar unusable as a block plain scalar.
func indicator(ch rune, i int, preceded, followed bool) bool {
	if i == 0 {
		return strings.ContainsRune("#,[]{}&*!|>'\"%@`", ch) || (strings.ContainsRune("?:-", ch) && followed)
	}
	return (ch == ':' && followed) || (ch == '#' && preceded)
}

// implicitNonString tells whether a plain scalar would read back as something other than a string.
func implicitNonString(s string) bool {
	for _, re := range yamlImplicit {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// scalar writes a string in the style PyYAML picks, key is the simple key context (no folding).
func (w *yamlWriter) scalar(s string, indent int, key bool) {
	a := analyze(s)
	switch {
	case (!key || (!a.empty && !a.multiline)) && a.plain && !a.empty && !implicitNonString(s):
		w.plain([]rune(s), indent, !key)
	case a.single && (!key || !a.multiline):
		w.single([]rune(s), indent, !key)
	default:
		w.double([]rune(s), indent, !key)
	}
}

// indicatorStart writes an opening character, after a space unless the line is fresh.
func (w *yamlWriter) indicatorStart(s string) {
	if !w.white {
		s = " " + s
	}
	w.write(s)
}

// plain writes a plain scalar, folding at single spaces past the width.
func (w *yamlWriter) plain(rs []rune, indent int, split bool) {
	if !w.white {
		w.write(" ")
	}
	start, spaces := 0, false
	for end := 0; end <= len(rs); end++ {
		var ch rune = -1
		if end < len(rs) {
			ch = rs[end]
		}
		if spaces {
			if ch != ' ' {
				if start+1 == end && w.column > yamlWidth && split {
					w.newline(indent)
					w.white = false
				} else {
					w.write(string(rs[start:end]))
				}
				start = end
			}
		} else if ch == -1 || ch == ' ' {
			w.write(string(rs[start:end]))
			start = end
		}
		spaces = ch == ' '
	}
}

// single writes a single-quoted scalar, doubling quotes, folding at single spaces past the width and writing
// line breaks as PyYAML does (an empty line, then the indent).
func (w *yamlWriter) single(rs []rune, indent int, split bool) {
	w.indicatorStart("'")
	q := &quoted{rs: rs, indent: indent, split: split}
	for end := 0; end <= len(rs); end++ {
		var ch rune = -1
		if end < len(rs) {
			ch = rs[end]
		}
		w.singleStep(q, end, ch)
		if ch == '\'' {
			w.write("''")
			q.start = end + 1
		}
		q.spaces, q.breaks = ch == ' ', ch != -1 && isYAMLBreak(ch)
	}
	w.write("'")
}

// quoted is the state of writing one single-quoted scalar.
type quoted struct {
	rs             []rune
	indent, start  int
	split          bool
	spaces, breaks bool
}

// singleStep writes what is pending before position end of a single-quoted scalar.
func (w *yamlWriter) singleStep(q *quoted, end int, ch rune) {
	switch {
	case q.spaces && ch != ' ':
		w.singleSpaces(q, end)
	case q.breaks && (ch == -1 || !isYAMLBreak(ch)):
		w.lineBreaks(q.rs[q.start:end], q.indent)
		q.start = end
	case !q.spaces && !q.breaks && (ch == -1 || ch == ' ' || isYAMLBreak(ch) || ch == '\'') && q.start < end:
		w.write(string(q.rs[q.start:end]))
		q.start = end
	}
}

// singleSpaces writes a run of spaces inside a single-quoted scalar, folding the line at a lone space past the width.
func (w *yamlWriter) singleSpaces(q *quoted, end int) {
	if q.start+1 == end && w.column > yamlWidth && q.split && q.start != 0 && end != len(q.rs) {
		w.newline(q.indent)
		w.white = false
	} else {
		w.write(string(q.rs[q.start:end]))
	}
	q.start = end
}

// lineBreaks writes a run of line breaks inside a quoted scalar: one more break than the run when it starts with
// a newline, then the indent.
func (w *yamlWriter) lineBreaks(run []rune, indent int) {
	if len(run) > 0 && run[0] == '\n' {
		w.b.WriteString("\n")
	}
	for _, br := range run {
		if br == '\n' {
			w.b.WriteString("\n")
		} else {
			w.b.WriteString(string(br))
		}
	}
	w.b.WriteString(strings.Repeat(" ", indent))
	w.column = indent
	w.white = true
}

// double writes a double-quoted scalar with PyYAML's escapes and folding.
func (w *yamlWriter) double(rs []rune, indent int, split bool) {
	w.indicatorStart(`"`)
	start := 0
	for end := 0; end <= len(rs); end++ {
		var ch rune = -1
		if end < len(rs) {
			ch = rs[end]
		}
		if ch == -1 || strings.ContainsRune("\"\\\u0085\u2028\u2029\uFEFF", ch) || ch < 0x20 || ch > 0x7E {
			start = w.escape(rs, start, end, ch)
		}
		if end > 0 && end < len(rs)-1 && (ch == ' ' || start >= end) && w.column+(end-start) > yamlWidth && split {
			start = w.fold(rs, start, end, indent)
		}
	}
	w.write(`"`)
}

// escape writes the text before a rune that needs escaping, then its escape. It returns the new start.
func (w *yamlWriter) escape(rs []rune, start, end int, ch rune) int {
	if start < end {
		w.write(string(rs[start:end]))
		start = end
	}
	if ch != -1 {
		w.write(escapeYAML(ch))
		start = end + 1
	}
	return start
}

// fold breaks a double-quoted scalar with a backslash. It returns the new start.
func (w *yamlWriter) fold(rs []rune, start, end, indent int) int {
	if start < end {
		w.write(string(rs[start:end]))
		start = end
	}
	w.write(`\`)
	w.newline(indent)
	w.white = false
	if rs[start] == ' ' {
		w.write(`\`)
	}
	return start
}

// escapeYAML is the double-quoted escape of a rune.
func escapeYAML(ch rune) string {
	if e, ok := yamlEscapes[ch]; ok {
		return `\` + e
	}
	switch {
	case ch <= 0xFF:
		return fmt.Sprintf(`\x%02X`, ch)
	case ch <= 0xFFFF:
		return fmt.Sprintf(`\u%04X`, ch)
	}
	return fmt.Sprintf(`\U%08X`, ch)
}
