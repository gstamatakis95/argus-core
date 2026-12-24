// The third check: JavaScript, TypeScript and shell scripts hold no semicolon the language can do without. What stays
// is the header of a counting loop and the end of a case in shell. The comments of a script and the words its html
// templates show are read as prose.
package main

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// js reads one JavaScript or TypeScript file.
type js struct {
	src   string
	at    int
	line  int
	last  string
	code  []line
	prose []line
}

// script returns the semicolons a JavaScript file could do without, and its prose.
func script(text string) (code, prose []line) {
	r := &js{src: text, line: 1}
	for r.at < len(r.src) {
		r.block()
	}
	return r.code, r.prose
}

// closing is what ends a nested part, by what opens it.
var closing = map[byte]byte{'(': ')', '[': ']', '{': '}'}

// block reads code up to and with the bracket that closes it, or to the end of the file.
func (r *js) block() {
	for open := []string{}; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case closing[c] != 0:
			open = append(open, r.last+string(c))
			r.step(1)
		case c == ')' || c == ']' || c == '}':
			r.step(1)
			if len(open) == 0 {
				return
			}
			open = open[:len(open)-1]
		case c == ';':
			if len(open) == 0 || open[len(open)-1] != "for(" {
				r.code = append(r.code, line{r.line, r.current()})
			}
			r.step(1)
		default:
			r.token(c)
		}
	}
}

// word matches a name, a keyword or a number at the start of a text.
var word = regexp.MustCompile(`^[\w$\x{80}-\x{10ffff}]+`)

// token reads a comment, a string, a template, a pattern, a word or a single sign.
func (r *js) token(c byte) {
	rest := r.src[r.at:]
	switch {
	case strings.HasPrefix(rest, "//"):
		r.comment(upTo(rest, "\n"))
	case strings.HasPrefix(rest, "/*"):
		r.comment(upTo(rest, "*/") + 2)
	case c == '"' || c == '\'':
		r.quoted(c)
	case c == '`':
		r.template(r.last == "html")
	case c == '/' && r.pattern():
		r.quoted(c)
	case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		r.move(1)
	default:
		r.step(max(1, len(word.FindString(rest))))
	}
}

// upTo is where the mark starts in a text, or the end of the text.
func upTo(text, mark string) int {
	if i := strings.Index(text, mark); i >= 0 {
		return i
	}
	return len(text)
}

// step passes n bytes of code and remembers them as the last token.
func (r *js) step(n int) {
	r.last = r.src[r.at : r.at+n]
	r.move(n)
}

// move passes up to n bytes and counts the lines.
func (r *js) move(n int) {
	n = min(n, len(r.src)-r.at)
	r.line += strings.Count(r.src[r.at:r.at+n], "\n")
	r.at += n
}

// current is the line of the file the reader is on.
func (r *js) current() string {
	from := strings.LastIndexByte(r.src[:r.at], '\n') + 1
	return r.src[from : r.at+upTo(r.src[r.at:], "\n")]
}

// comment keeps the next n bytes as prose.
func (r *js) comment(n int) {
	n = min(n, len(r.src)-r.at)
	for i, l := range strings.Split(r.src[r.at:r.at+n], "\n") {
		r.prose = append(r.prose, line{r.line + i, l})
	}
	r.move(n)
}

// before are the words after which a slash starts a pattern and does not divide.
var before = map[string]bool{"return": true, "typeof": true, "case": true, "in": true, "of": true}

// pattern says whether the slash here starts a regular expression.
func (r *js) pattern() bool {
	return before[r.last] || !word.MatchString(r.last) && !strings.Contains(")]}\"'`", r.last) || r.last == ""
}

// quoted passes a string or a pattern that starts and ends with the mark.
func (r *js) quoted(mark byte) {
	r.step(1)
	for set := false; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case c == '\\':
			r.move(2)
			continue
		case c == mark && !set:
			r.step(1)
			return
		case mark == '/' && (c == '[' || c == ']'):
			set = c == '['
		}
		r.move(1)
	}
}

// template passes a template string. The words an html template shows are prose, what is inside a tag is not.
func (r *js) template(html bool) {
	r.step(1)
	var shown strings.Builder
	keep := func() {
		if html {
			r.prose = append(r.prose, line{r.line, shown.String()})
		}
		shown.Reset()
	}
	defer keep()
	for tag := false; r.at < len(r.src); {
		c := r.src[r.at]
		switch {
		case c == '\\':
			r.move(2)
			continue
		case c == '`':
			r.step(1)
			return
		case strings.HasPrefix(r.src[r.at:], "${"):
			r.last = ""
			r.move(2)
			r.block()
			continue
		case c == '\n':
			keep()
		case c == '<' || c == '>':
			tag = c == '<'
		case !tag:
			shown.WriteByte(c)
		}
		r.move(1)
	}
}

// here matches the start of a text that a shell script holds, up to its closing word.
var here = regexp.MustCompile(`<<-?\s*["']?(\w+)["']?`)

// shell returns the semicolons a shell script could do without. Quoted text and texts held in the script are not read.
func shell(text string) []line {
	var out []line
	quote, until := byte(0), ""
	for i, l := range strings.Split(text, "\n") {
		if until != "" {
			if strings.TrimSpace(l) == until {
				until = ""
			}
			continue
		}
		var code string
		code, quote = bare(l, quote)
		if strings.Contains(strings.ReplaceAll(code, ";;", ""), ";") {
			out = append(out, line{i + 1, l})
		}
		if m := here.FindStringSubmatch(l); m != nil && strings.Contains(code, "<<") && !strings.Contains(code, "<<<") {
			until = m[1]
		}
	}
	return out
}

// bare is a line of shell without its quoted parts and its comment, and the quote still open at its end.
func bare(l string, quote byte) (string, byte) {
	var sb strings.Builder
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || l[i-1] == ' '):
			return sb.String(), 0
		case c < utf8.RuneSelf:
			sb.WriteByte(c)
		}
	}
	return sb.String(), quote
}
