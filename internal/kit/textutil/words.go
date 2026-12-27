// Words in any language: how search, Ask, name matching and the embedders split a text, so they all agree on what a
// word is and that "Αθήνα", "ΑΘΗΝΑ" and "αθηνα" are the same one.

package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// letters are the Latin letters that carry no separate accent to take off, and the sigma that ends a Greek word.
var letters = strings.NewReplacer("ς", "σ", "ß", "ss", "æ", "ae", "œ", "oe", "ø", "o", "ł", "l", "đ", "d", "ð", "d",
	"þ", "th", "ı", "i")

// Fold lowercases a text and takes the accents off its letters. Marks that are part of how a script is written, as in
// Hindi or Japanese, stay.
func Fold(s string) string {
	low := strings.ToLower(s)
	if isASCII(low) {
		return low
	}
	var b strings.Builder
	for _, r := range norm.NFD.String(low) {
		if r < 0x300 || r > 0x36f {
			b.WriteRune(r)
		}
	}
	return letters.Replace(norm.NFC.String(b.String()))
}

// Words are the folded words of a text: runs of letters and digits of any script. Chinese characters and Japanese
// hiragana are a word each, since those languages put no spaces between words.
func Words(s string) []string {
	return split(Fold(s), func(string, int, rune) bool { return false })
}

// split cuts a folded text into words. sign tells which other characters belong to the word they stand right behind,
// from the text, their place in it and themselves.
func split(s string, sign func(s string, at int, r rune) bool) []string {
	var out []string
	start := -1
	for i, r := range s {
		alone := r >= utf8.RuneSelf && unicode.In(r, unicode.Han, unicode.Hiragana)
		inside := !alone && (isWord(r) || (start >= 0 && (r >= utf8.RuneSelf && unicode.IsMark(r) || sign(s, i, r))))
		if start >= 0 && !inside {
			out = append(out, s[start:i])
			start = -1
		}
		if alone {
			out = append(out, string(r))
		} else if inside && start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// isWord tells whether a character is a letter or a digit.
func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isASCII tells whether a text has only ASCII characters.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
