// Finding a quote in its text. A model may copy a curly apostrophe as a straight one or a line break as a space, so
// case, spacing and punctuation may differ. The words may not: one that is missing, added or changed can turn what the
// text says around. So can the sign of a number, and the end of a sentence or of a row that the quote runs across.

package extraction

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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
		return at, at + utf8.RuneCountInString(quote), true
	}
	runes, copied := []rune(text), []rune(quote)
	words, wanted := wordsIn(runes), wordsIn(copied)
	at := indexWords(runes, copied, words, wanted)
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

// indexWords is the place of the first run of words that says what the wanted ones say, -1 without any.
func indexWords(text, quote []rune, words, wanted []placed) int {
	if len(wanted) == 0 {
		return -1
	}
	for i := 0; i+len(wanted) <= len(words); i++ {
		same := 0
		for same < len(wanted) && words[i+same].text == wanted[same].text &&
			agrees(before(text, words, i+same), before(quote, wanted, same), same == 0, words[i+same].text) {
			same++
		}
		if same == len(wanted) {
			return i
		}
	}
	return -1
}

// before is what stands between a word and the one in front of it.
func before(text []rune, words []placed, i int) string {
	from := 0
	if i > 0 {
		from = words[i-1].end
	}
	return string(text[from:words[i].start])
}

var (
	// newBlock is the end of a paragraph or of a row of a table.
	newBlock = regexp.MustCompile(`\n\s*\n|\|\s*\n|\n\s*(\||#)`)
	// newSentence is the end of a sentence.
	newSentence = regexp.MustCompile(`[.!?]["')\]]*\s`)
)

// below tells whether what stands in front of a number ends in a minus sign, and not in the dash between two words.
func below(gap string, first bool) bool {
	rest := strings.TrimRight(gap, "-−")
	return rest != gap && (rest != "" || first)
}

// agrees tells whether what stands in front of a word means the same in a text and in a quote of it. Signs and spaces
// may differ, but a quote that says nothing of it does not run on into another sentence, paragraph or row, and a number
// keeps its sign and its decimals. Of the first word only the sign counts.
func agrees(text, quote string, first bool, word string) bool {
	digit := word[0] >= '0' && word[0] <= '9'
	if digit && below(text, first) != below(quote, first) {
		return false
	}
	if first {
		return true
	}
	if digit && (text == "." || text == "," || quote == "." || quote == ",") {
		return text == quote
	}
	return (!newBlock.MatchString(text) || strings.Contains(quote, "\n")) &&
		(!newSentence.MatchString(text) || strings.ContainsAny(quote, ".!?"))
}

// withSigns widens [start, end) by the signs that touch it, so that a question keeps its question mark and an amount
// its currency. For a table row it takes the bars around it too.
func withSigns(text []rune, start, end int, row bool) (int, int) {
	sign := func(r rune) bool { return !isWordRune(r) && !unicode.IsSpace(r) }
	if row {
		sign = func(r rune) bool { return r == '|' || r == ' ' }
	}
	for start > 0 && sign(text[start-1]) {
		start--
	}
	for end < len(text) && sign(text[end]) {
		end++
	}
	for start < end && unicode.IsSpace(text[start]) {
		start++
	}
	for end > start && unicode.IsSpace(text[end-1]) {
		end--
	}
	return start, end
}
