// The words of a text, the way texts of the same wording are compared.

package form

import (
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Token is a word of a text: where it stands, in bytes, and how it is compared.
type Token struct {
	Start, End int
	Key        string
	Varies     bool // a number, an id or a code, which says nothing about the kind of text
}

// Tokens splits a text into at most limit words, runs of letters and digits of any script. Chinese characters and
// Japanese hiragana are a word each.
func Tokens(s string, limit int) []Token {
	var out []Token
	start := -1
	end := func(at int) {
		if start >= 0 {
			out = append(out, tokenOf(s, start, at))
			start = -1
		}
	}
	for i, r := range s {
		if len(out) >= limit {
			return out[:limit]
		}
		switch {
		case r >= utf8.RuneSelf && unicode.In(r, unicode.Han, unicode.Hiragana):
			end(i)
			out = append(out, tokenOf(s, i, i+utf8.RuneLen(r)))
		case unicode.IsLetter(r) || unicode.IsDigit(r) || start >= 0 && unicode.IsMark(r):
			if start < 0 {
				start = i
			}
		default:
			end(i)
		}
	}
	end(len(s))
	return out[:min(len(out), limit)]
}

// tokenOf is one word of a text.
func tokenOf(s string, start, end int) Token {
	w := s[start:end]
	return Token{Start: start, End: end, Key: textutil.Fold(w), Varies: varies(w)}
}

// varies tells by its shape whether a word is a number, an id or a code.
func varies(w string) bool {
	first, digits := true, 0
	for _, r := range w {
		if unicode.IsDigit(r) {
			if first {
				return true
			}
			digits++
		}
		first = false
	}
	if digits == 0 {
		return false
	}
	if utf8.RuneCountInString(w) >= 5 {
		return true
	}
	_, ref := textutil.ParseRef(w)
	return ref
}
