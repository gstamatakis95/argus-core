// Finding the controls in the source of the workbench: where each one starts and ends, and what it is.

package main

import (
	"regexp"
	"slices"
	"strings"
)

// control is one thing a person can do: a handler, a key, or a link.
type control struct {
	// file and line say where it is written.
	file string
	line int
	// what is its kind, such as onClick, link, or the text that the list of keys shows.
	what string
	// from and to are the code to wrap. They are the same for a link, which gets a mark in that place.
	from, to int
	// code is how it begins, to tell it from others in the same line.
	code string
}

// The ways a control is written in the workbench.
var (
	handler  = regexp.MustCompile(`\b(on[A-Z]\w*)=\$\{`)
	listener = regexp.MustCompile(`addEventListener\("(pointer|key|mouse|dbl|wheel|drag|drop)\w*", `)
	shortcut = regexp.MustCompile("\\[\\[(?:\"[^\"]*\"(?:, )?)+\\], (\"[^\"]*\"|`(?:[^`$]|\\$\\{[^}]*\\})*`), ")
	link     = regexp.MustCompile(`<(?:a|summary)\b`)
	comment  = regexp.MustCompile(`(?m)^\s*//.*$`)
)

// scan lists the controls of one script in the order they are written.
func scan(file, src string) []control {
	code := comment.ReplaceAllStringFunc(src, func(s string) string { return strings.Repeat(" ", len(s)) })
	var out []control
	add := func(what string, at, from, to int) {
		begin, _, _ := strings.Cut(src[from:min(from+70, len(src))], "\n")
		out = append(out, control{file, 1 + strings.Count(src[:at], "\n"), what, from, to, begin})
	}
	for _, m := range handler.FindAllStringSubmatchIndex(code, -1) {
		add(code[m[2]:m[3]], m[0], m[1], end(code, m[1]))
	}
	for _, m := range listener.FindAllStringIndex(code, -1) {
		add(strings.Trim(code[m[0]+len("addEventListener("):m[1]], `", `), m[0], m[1], end(code, m[1]))
	}
	for _, m := range shortcut.FindAllStringSubmatchIndex(code, -1) {
		add("key "+code[m[0]+1:m[2]-2], m[0], m[1], end(code, m[1]))
	}
	for _, m := range link.FindAllStringIndex(code, -1) {
		add("link", m[0], m[1], m[1])
	}
	slices.SortFunc(out, func(a, b control) int { return a.from - b.from })
	return out
}

// end finds where the expression that starts at i is over: before a comma or a bracket that is not its own.
func end(s string, i int) int {
	for depth := 0; i < len(s); i++ {
		switch c := s[i]; {
		case strings.IndexByte("([{", c) >= 0:
			depth++
		case strings.IndexByte(")]}", c) >= 0:
			if depth == 0 {
				return i
			}
			depth--
		case c == ',' && depth == 0:
			return i
		default:
			i = skip(s, i)
		}
	}
	return i
}

// skip gives the last place of the text, template, comment or pattern that starts at i, else i itself.
func skip(s string, i int) int {
	switch {
	case s[i] == '"' || s[i] == '\'':
		return quoted(s, i)
	case s[i] == '`':
		return template(s, i)
	case strings.HasPrefix(s[i:], "//"):
		if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
			return i + n
		}
		return len(s)
	case s[i] == '/' && startsPattern(s, i):
		return quoted(s, i)
	}
	return i
}

// startsPattern tells a regular expression from a division, by what stands before it.
func startsPattern(s string, i int) bool {
	before := strings.TrimRight(s[:i], " ")
	return before == "" || strings.IndexByte("(,=:[!&|?{}", before[len(before)-1]) >= 0
}

// quoted finds the end of a text or a pattern, which is the sign it starts with.
func quoted(s string, i int) int {
	for sign := s[i]; ; {
		if i++; i >= len(s) || s[i] == sign {
			return i
		}
		if s[i] == '\\' {
			i++
		}
	}
}

// template finds the end of a template, whose ${...} hold code again.
func template(s string, i int) int {
	for i++; i < len(s) && s[i] != '`'; i++ {
		switch {
		case s[i] == '\\':
			i++
		case strings.HasPrefix(s[i:], "${"):
			i = hole(s, i+2)
		}
	}
	return i
}

// hole finds the bracket that closes the code of a template.
func hole(s string, i int) int {
	for i = end(s, i); i < len(s) && s[i] != '}'; {
		i = end(s, i+1)
	}
	return i
}
