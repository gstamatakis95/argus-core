// Package grouping puts texts into groups, without a model of its own and without knowing where the texts come from.
//
// There are two ways. Patterns are texts that share most of their words, such as a hundred reports of one error that
// differ in an id and a time (patterns.go). Topics are texts that mean about the same, found from one vector per
// text (topics.go). Both are stages of internal/algo, so another algorithm can take the place of either.
package grouping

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

// Blank stands in the place of a word that varies.
const Blank int32 = 0

// Words numbers the words of many texts, so that a text is a short list of numbers. Blank is no word.
type Words struct {
	ids  map[string]int32
	list []string
}

// newWords starts a numbering.
func newWords() *Words {
	return &Words{ids: map[string]int32{}, list: []string{""}}
}

// ID is the number of a word, and whether any text has it.
func (w *Words) ID(key string) (int32, bool) {
	id, ok := w.ids[key]
	return id, ok
}

// Word is the word with a number.
func (w *Words) Word(id int32) string { return w.list[id] }

// Len is one more than the highest number.
func (w *Words) Len() int { return len(w.list) }

// add numbers a word.
func (w *Words) add(key string) int32 {
	id, ok := w.ids[key]
	if !ok {
		id = int32(len(w.list)) //nolint:gosec // a corpus has far fewer words
		w.ids[key], w.list = id, append(w.list, key)
	}
	return id
}

// read is a text as numbers, with Blank for what varies. Blanks in a row are one.
func (w *Words) read(s string, limit int) []int32 {
	var out []int32
	for _, t := range Tokens(s, limit) {
		id := Blank
		if !t.Varies {
			id = w.add(t.Key)
		}
		out = put(out, id)
	}
	return out
}

// put adds a word to a text, unless it is a second blank in a row.
func put(to []int32, id int32) []int32 {
	if id == Blank && len(to) > 0 && to[len(to)-1] == Blank {
		return to
	}
	return append(to, id)
}
