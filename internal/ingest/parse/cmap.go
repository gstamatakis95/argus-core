// ToUnicode CMaps. pypdf prefers a font's ToUnicode map over its encoding whenever there is one, and so does this
// reader. The codespace ranges also say how many bytes each character code takes, which the glyph widths need.

package parse

import (
	"unicode/utf16"

	"github.com/ledongthuc/pdf"
)

// cmapRange is a bfrange entry: codes lo to hi map to dst (a string to count up from, or an array of strings).
type cmapRange struct {
	lo, hi string
	dst    pdf.Value
}

// toUnicode is a parsed ToUnicode CMap.
type toUnicode struct {
	spaces [4][][2]string
	chars  map[string]string
	ranges []cmapRange
	l      *limits
}

// readToUnicode parses a ToUnicode stream, nil when it cannot be read. scratch is any dictionary, lent to the
// interpreter for the resource dictionaries the CMap program opens.
func readToUnicode(l *limits, strm, scratch pdf.Value) (m *toUnicode) {
	defer func() {
		if r := recover(); r != nil {
			passStop(r)
			m = nil
		}
	}()
	m = &toUnicode{chars: map[string]string{}, l: l}
	pdf.Interpret(strm, func(stk *pdf.Stack, op string) {
		l.tick(1)
		switch op {
		case "findresource":
			stk.Pop()
			stk.Pop()
			stk.Push(scratch)
		case "defineresource":
			stk.Pop()
			v := stk.Pop()
			stk.Pop()
			stk.Push(v)
		case "endcodespacerange":
			for stk.Len() >= 2 {
				hi, lo := stk.Pop().RawString(), stk.Pop().RawString()
				if len(lo) > 0 && len(lo) == len(hi) && len(lo) <= 4 {
					m.spaces[len(lo)-1] = append(m.spaces[len(lo)-1], [2]string{lo, hi})
				}
			}
		case "endbfchar":
			for stk.Len() >= 2 {
				repl, orig := stk.Pop().RawString(), stk.Pop().RawString()
				m.chars[orig] = utf16BE(repl)
			}
		case "endbfrange":
			for stk.Len() >= 3 {
				dst, hi, lo := stk.Pop(), stk.Pop().RawString(), stk.Pop().RawString()
				m.ranges = append(m.ranges, cmapRange{lo: lo, hi: hi, dst: dst})
			}
		case "begincodespacerange", "beginbfchar", "beginbfrange":
			stk.Pop()
		}
	})
	return m
}

// utf16BE decodes a big-endian UTF-16 string.
func utf16BE(s string) string {
	u := make([]uint16, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		u = append(u, uint16(s[i])<<8|uint16(s[i+1]))
	}
	return string(utf16.Decode(u))
}

// beUint reads a big-endian number.
func beUint(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n<<8 | int(s[i])
	}
	return n
}

// codeLen is how many bytes the code at the start of raw takes.
func (m *toUnicode) codeLen(raw string, fallback int) int {
	for n := 1; n <= 4 && n <= len(raw); n++ {
		for _, sp := range m.spaces[n-1] {
			if sp[0] <= raw[:n] && raw[:n] <= sp[1] {
				return n
			}
		}
	}
	return min(fallback, len(raw))
}

// lookup maps one code to text.
func (m *toUnicode) lookup(code string) (string, bool) {
	if s, ok := m.chars[code]; ok {
		return s, true
	}
	for _, r := range m.ranges {
		if len(r.lo) != len(code) || code < r.lo || code > r.hi {
			continue
		}
		off := beUint(code) - beUint(r.lo)
		if r.dst.Kind() == pdf.Array {
			return utf16BE(r.dst.Index(off).RawString()), true
		}
		s := []byte(r.dst.RawString())
		carry := off
		for i := len(s) - 1; i >= 0 && carry > 0; i-- {
			sum := int(s[i]) + carry&0xff
			s[i] = byte(sum)
			carry = carry>>8 + sum>>8
		}
		return utf16BE(string(s)), true
	}
	return "", false
}

// decode splits raw into codes and maps each to text, codes the map lacks fall back to the font's encoding.
func (m *toUnicode) decode(raw string, fallback int, char func(code string) string) (string, []int) {
	var text []byte
	var codes []int
	ranges := len(m.spaces[0]) + len(m.spaces[1]) + len(m.spaces[2]) + len(m.spaces[3])
	for len(raw) > 0 {
		m.l.tick(1 + (len(m.ranges)+ranges)/8)
		n := m.codeLen(raw, fallback)
		code := raw[:n]
		raw = raw[n:]
		codes = append(codes, beUint(code))
		s, ok := m.lookup(code)
		if !ok {
			s = char(code)
		}
		m.l.wrote(len(s))
		text = append(text, s...)
	}
	return string(text), codes
}

// codeOf finds the code that maps to a text, for single-character entries: the lowest one, so that every reading of a
// file finds the same.
func (m *toUnicode) codeOf(text string) (int, bool) {
	if m == nil {
		return 0, false
	}
	low, found := 0, false
	for code, s := range m.chars {
		if n := beUint(code); s == text && (!found || n < low) {
			low, found = n, true
		}
	}
	if found {
		return low, true
	}
	for _, r := range m.ranges {
		if r.dst.Kind() != pdf.String {
			continue
		}
		start, want := []rune(utf16BE(r.dst.RawString())), []rune(text)
		if len(start) != 1 || len(want) != 1 {
			continue
		}
		if want[0] >= start[0] && int(want[0]-start[0]) <= beUint(r.hi)-beUint(r.lo) {
			return beUint(r.lo) + int(want[0]-start[0]), true
		}
	}
	return 0, false
}
