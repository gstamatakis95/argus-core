// The terms of Turtle: IRIs, prefixed names, strings and numbers.

package rdf

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// pnStart tells whether a rune may start a name (PN_CHARS_BASE).
func pnStart(c rune) bool {
	if c < 0x80 {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for _, x := range [][2]rune{{0xC0, 0xD6}, {0xD8, 0xF6}, {0xF8, 0x2FF}, {0x370, 0x37D}, {0x37F, 0x1FFF},
		{0x200C, 0x200D}, {0x2070, 0x218F}, {0x2C00, 0x2FEF}, {0x3001, 0xD7FF}, {0xF900, 0xFDCF}, {0xFDF0, 0xFFFD},
		{0x10000, 0xEFFFF}} {
		if c >= x[0] && c <= x[1] {
			return true
		}
	}
	return false
}

// pnChar tells whether a rune may be inside a name (PN_CHARS).
func pnChar(c rune) bool {
	return pnStart(c) || c == '_' || c == '-' || c >= '0' && c <= '9' || c == 0xB7 || c >= 0x300 && c <= 0x36F ||
		c >= 0x203F && c <= 0x2040
}

// takePrefix reads the part of a prefixed name before its colon, which may be empty.
func (r *reader) takePrefix() string {
	end := r.i
	for end < len(r.s) {
		c, n := utf8.DecodeRuneInString(r.s[end:])
		if end == r.i && !pnStart(c) || end > r.i && !pnChar(c) && c != '.' {
			break
		}
		end += n
	}
	name := r.s[r.i:end]
	if strings.HasSuffix(name, ".") {
		return ""
	}
	r.i = end
	return name
}

// iri reads <...> or a prefixed name.
func (r *reader) iri() (Term, error) {
	if r.peek() == '<' {
		v, err := r.iriRef()
		return I(v), err
	}
	from := r.i
	name := r.takePrefix()
	if r.peek() != ':' {
		r.i = from
		return Term{}, fmt.Errorf("a term is expected, not %s", r.near())
	}
	r.i++
	ns, ok := r.prefix[name]
	if !ok {
		return Term{}, fmt.Errorf("the prefix %q is not declared", name)
	}
	local, err := r.local()
	if err != nil {
		return Term{}, err
	}
	v, err := r.names.keep(ns + local)
	return I(v), err
}

// iriRef reads <...>, resolved against the base.
func (r *reader) iriRef() (string, error) {
	if r.peek() != '<' {
		return "", fmt.Errorf("an IRI is expected, not %s", r.near())
	}
	var b strings.Builder
	for i := r.i + 1; i < len(r.s); {
		c := r.s[i]
		switch {
		case c == '>':
			r.i = i + 1
			return r.names.resolve(r.base, b.String())
		case c == '\\':
			v, n, err := uescape(r.s[i:])
			if err != nil {
				return "", err
			}
			if notInIRI(v) {
				return "", fmt.Errorf("%q cannot be in an IRI", v)
			}
			b.WriteRune(v)
			i += n
		case c <= ' ' || strings.IndexByte("<\"{}|^`", c) >= 0:
			return "", fmt.Errorf("%q cannot be in an IRI", c)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", fmt.Errorf("an IRI is not closed")
}

// uescape reads \uXXXX or \UXXXXXXXX and its length.
func uescape(s string) (rune, int, error) {
	size := 0
	if strings.HasPrefix(s, `\u`) {
		size = 4
	} else if strings.HasPrefix(s, `\U`) {
		size = 8
	}
	if size == 0 || len(s) < 2+size {
		return 0, 0, fmt.Errorf("bad escape %.10q", s)
	}
	v, err := strconv.ParseUint(s[2:2+size], 16, 32)
	if err != nil || !utf8.ValidRune(rune(v)) {
		return 0, 0, fmt.Errorf("bad escape %.10q", s)
	}
	return rune(v), 2 + size, nil
}

// local reads the part of a prefixed name after its colon.
func (r *reader) local() (string, error) {
	var b strings.Builder
	start, dots := r.i, 0
	for r.i < len(r.s) {
		c, n := utf8.DecodeRuneInString(r.s[r.i:])
		switch {
		case c == '%':
			if len(r.s)-r.i < 3 || !isHex(r.s[r.i+1]) || !isHex(r.s[r.i+2]) {
				return "", fmt.Errorf("bad escape %s", r.near())
			}
			n = 3
			b.WriteString(r.s[r.i : r.i+3])
		case c == '\\':
			if r.i+1 >= len(r.s) || strings.IndexByte("_~.-!$&'()*+,;=/?#@%", r.s[r.i+1]) < 0 {
				return "", fmt.Errorf("bad escape %s", r.near())
			}
			n = 2
			b.WriteByte(r.s[r.i+1])
		case localRune(c, r.i == start):
			b.WriteRune(c)
		default:
			r.i -= dots
			return b.String()[:b.Len()-dots], nil
		}
		r.i += n
		if dots++; c != '.' {
			dots = 0
		}
	}
	r.i -= dots
	return b.String()[:b.Len()-dots], nil
}

// localRune tells whether a rune may stand unescaped in a local name, at its start or later.
func localRune(c rune, first bool) bool {
	if pnStart(c) || c == '_' || c == ':' || c >= '0' && c <= '9' {
		return true
	}
	return !first && (pnChar(c) || c == '.')
}

// isHex tells whether a byte is a hexadecimal digit.
func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

var (
	numberRe = regexp.MustCompile(`^[+-]?(\d+\.\d*[eE][+-]?\d+|\.?\d+[eE][+-]?\d+|\d*\.\d+|\d+)`)
	langRe   = regexp.MustCompile(`^@[a-zA-Z]+(-[a-zA-Z0-9]+)*`)
)

// number reads an integer, decimal or double.
func (r *reader) number() (Term, error) {
	v := numberRe.FindString(r.s[r.i:])
	if v == "" {
		return Term{}, fmt.Errorf("a number is expected, not %s", r.near())
	}
	r.i += len(v)
	switch {
	case strings.ContainsAny(v, "eE"):
		return Typed(v, XSD+"double"), nil
	case strings.Contains(v, "."):
		return Typed(v, XSD+"decimal"), nil
	}
	return Typed(v, XSD+"integer"), nil
}

// literal reads a string with its language or datatype. A string typed xsd:string is a plain one.
func (r *reader) literal() (Term, error) {
	v, err := r.quoted()
	if err != nil {
		return Term{}, err
	}
	t := L(v)
	switch {
	case strings.HasPrefix(r.s[r.i:], "^^"):
		r.i += 2
		dt, err := r.iri()
		if err != nil {
			return t, err
		}
		if dt.Value != XSD+"string" {
			t.Datatype = dt.Value
		}
	case r.peek() == '@':
		tag := langRe.FindString(r.s[r.i:])
		if tag == "" {
			return t, fmt.Errorf("a language tag is expected, not %s", r.near())
		}
		r.i += len(tag)
		t.Lang = strings.ToLower(tag[1:])
	}
	return t, nil
}

// quoted reads a string in any of the four kinds of quotes.
func (r *reader) quoted() (string, error) {
	q := r.s[r.i : r.i+1]
	long := strings.HasPrefix(r.s[r.i:], q+q+q)
	if long {
		q = q + q + q
	}
	var b strings.Builder
	for i := r.i + len(q); i < len(r.s); {
		switch c := r.s[i]; {
		case strings.HasPrefix(r.s[i:], q):
			r.i = i + len(q)
			return b.String(), nil
		case c == '\\':
			v, n, err := escaped(r.s[i:])
			if err != nil {
				return "", err
			}
			b.WriteRune(v)
			i += n
		case !long && (c == '\n' || c == '\r'):
			return "", fmt.Errorf("a string is not closed on its line")
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", fmt.Errorf("a string is not closed")
}

// escaped reads one escape sequence of a string and its length.
func escaped(s string) (rune, int, error) {
	if len(s) > 1 {
		if at := strings.IndexByte(`tbnrf"'\`, s[1]); at >= 0 {
			return rune("\t\b\n\r\f\"'\\"[at]), 2, nil
		}
	}
	return uescape(s)
}
