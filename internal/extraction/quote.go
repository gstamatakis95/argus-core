// Finding a quote in its text. A model may copy a curly apostrophe as a straight one or a line break as a space, so
// case, spacing and punctuation may differ. The words may not: one that is missing, added or changed can turn what the
// text says around.

package extraction

import (
	"strings"
	"unicode"
)

// placed is a word in lower case with the [start, end) where it stands.
type placed struct {
	text       string
	start, end int
}

// findQuote is where a text says a quote, false when it does not. An exact copy is looked for first.
func findQuote(text, quote string) (int, int, bool) {
	quote = strings.TrimSpace(quote)
	if quote == "" {
		return 0, 0, false
	}
	if at := find(text, quote, 0); at >= 0 {
		return at, at + rlen(quote), true
	}
	runes := []rune(text)
	words, wanted := wordsIn(runes), wordsIn([]rune(quote))
	at := indexWords(words, wanted)
	if at < 0 {
		return 0, 0, false
	}
	start, end := withSigns(runes, words[at].start, words[at+len(wanted)-1].end, strings.HasPrefix(quote, "|"))
	return start, end, true
}

// wordsIn lists the words of a text: runs of letters, digits and underscores.
func wordsIn(runes []rune) []placed {
	var out []placed
	for i := 0; i < len(runes); i++ {
		start := i
		for i < len(runes) && isWordRune(runes[i]) {
			i++
		}
		if i > start {
			out = append(out, placed{strings.ToLower(string(runes[start:i])), start, i})
		}
	}
	return out
}

// isWordRune tells whether a code point is part of a word.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || unicode.IsMark(r)
}

// indexWords is the place of the first run of words that reads like the wanted ones, -1 without any.
func indexWords(words, wanted []placed) int {
	if len(wanted) == 0 {
		return -1
	}
	for i := 0; i+len(wanted) <= len(words); i++ {
		same := 0
		for same < len(wanted) && words[i+same].text == wanted[same].text {
			same++
		}
		if same == len(wanted) {
			return i
		}
	}
	return -1
}

// withSigns widens [start, end) by the signs that touch it, so that a question keeps its question mark and an amount
// its currency. For a table row it takes the bars around it too.
func withSigns(text []rune, start, end int, row bool) (int, int) {
	sign := func(r rune) bool { return !isWordRune(r) && !isSpaceRune(r) }
	if row {
		sign = func(r rune) bool { return r == '|' || r == ' ' }
	}
	for start > 0 && sign(text[start-1]) {
		start--
	}
	for end < len(text) && sign(text[end]) {
		end++
	}
	for start < end && isSpaceRune(text[start]) {
		start++
	}
	for end > start && isSpaceRune(text[end-1]) {
		end--
	}
	return start, end
}
