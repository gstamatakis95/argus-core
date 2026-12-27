// When two spellings are one value, such as an amount, a grade or a version. Whatever asks that of the values of facts
// asks here.

package textutil

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// thousandsRx is a comma that groups the digits of a number.
	thousandsRx = regexp.MustCompile(`(\d),(\d{3})\b`)
	// pointsRx is a number whose digits are grouped by points.
	pointsRx = regexp.MustCompile(`\b\d{1,3}(\.\d{3})+\b`)
	// numberedRx is a hyphen between a word and its number, as in ISO-27001.
	numberedRx = regexp.MustCompile(`(^|[^\pL\pN])(\pL+)-(\d)`)
	// dashes writes every dash and the minus sign as a hyphen.
	dashes = strings.NewReplacer("‐", "-", "‑", "-", "‒", "-", "–", "-", "—", "-", "―", "-", "−", "-")
)

// ValueKey is what the spellings of one value have in common. Case, accents, spaces and punctuation do not count in
// words, apart from the sign that ends a grade such as A- or a name such as C++. In a value with digits every sign
// counts, so 1.5% is not 15%, $5M is not €5M and 1.11.2 is not 11.1.2. Only the commas of thousands, a comma before a
// space and the hyphen between a word and its number do not. Every dash is a hyphen.
func ValueKey(v string) string {
	v = strings.Trim(dashes.Replace(v), " \t\r\n\"'")
	if !strings.ContainsFunc(v, unicode.IsDigit) {
		if strings.HasSuffix(v, "-") {
			return EntityKey(v) + "-"
		}
		return EntityKey(v)
	}
	v = strings.TrimRight(Fold(v), ".,;:!?")
	for thousandsRx.MatchString(v) {
		v = thousandsRx.ReplaceAllString(v, "$1$2")
	}
	words := strings.Fields(numberedRx.ReplaceAllString(v, "$1$2 $3"))
	for i, w := range words {
		words[i] = strings.TrimRight(w, ",")
	}
	return joinWords(words)
}

// Ungrouped writes the numbers of a text without the points between their thousands. It also takes the point out of
// 1.500, which may be one and a half, so it is for finding a number in a text and not for telling two apart.
func Ungrouped(s string) string {
	return pointsRx.ReplaceAllStringFunc(s, func(n string) string { return strings.ReplaceAll(n, ".", "") })
}

// joinWords writes words without the spaces between them, except where two numbers would become one.
func joinWords(ws []string) string {
	var b strings.Builder
	last := rune(0)
	for _, w := range ws {
		if first, _ := utf8.DecodeRuneInString(w); unicode.IsDigit(last) && unicode.IsDigit(first) {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		last, _ = utf8.DecodeLastRuneInString(w)
	}
	return b.String()
}
