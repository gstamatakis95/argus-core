// References: names that number or code a thing instead of describing it, such as #incident-123, INC-48213, 7f9c4-x2k
// or a UUID. They are told by their shape alone, so no list of patterns has to be kept for each source.

package textutil

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ref is a name that holds a number or a code.
type Ref struct {
	// Word is what stands before the number, in small letters: "incident" for #incident-123. It is empty when the name
	// starts with the number.
	Word string
	// Codes are the numbers and codes in the name, in small letters.
	Codes []string
	// Random is set when a code was made by a machine and does not count up, as the end of checkout-7f9c4-x2k.
	Random bool
	// Capitals is set when Word is written in capitals, as in PAY-12. It is a short name more often than a kind of thing.
	Capitals bool
}

// Series is what the references of one series share. Codes made by a machine are all of one series.
func (r Ref) Series() string {
	if r.Random {
		return ""
	}
	return r.Word
}

// ParseRef reads a name as a reference, false when it holds neither a number nor a code. A single digit that is part
// of a word, as in S3 or log4j, is no number.
func ParseRef(name string) (Ref, bool) {
	var r Ref
	var before []string
	for _, t := range pieces(name) {
		letters, digits, turns := shapeOf(t)
		switch {
		case letters == 0:
			r.Codes = append(r.Codes, strings.ToLower(t))
		case isRandom(t, letters, digits, turns):
			r.Codes, r.Random = append(r.Codes, strings.ToLower(t)), true
		case digits >= 2 && turns == 1 && unicode.IsLetter(firstRune(t)):
			at := strings.IndexFunc(t, unicode.IsDigit)
			if len(r.Codes) == 0 {
				before = append(before, t[:at])
			}
			r.Codes = append(r.Codes, t[at:])
		case r.Random && utf8.RuneCountInString(t) <= 5:
			r.Codes = append(r.Codes, strings.ToLower(t))
		case len(r.Codes) == 0:
			before = append(before, t)
		}
	}
	if len(r.Codes) == 0 {
		return Ref{}, false
	}
	word := strings.Join(before, " ")
	r.Word = strings.Join(Words(word), " ")
	r.Capitals = word != "" && strings.ToUpper(word) == word && strings.ToLower(word) != word
	return r, true
}

// SameCodes tells whether two names hold the same numbers and codes. Names that do not are never two spellings of one
// thing, however alike they look: #incident-123 and #incident-124 are one letter apart.
func SameCodes(a, b string) bool {
	ra, _ := ParseRef(a)
	rb, _ := ParseRef(b)
	return slices.Equal(ra.Codes, rb.Codes)
}

// pieces are the runs of letters and digits of a name, as written.
func pieces(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return !isWord(r) && !unicode.IsMark(r) })
}

// firstRune is the first character of a text.
func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

// shapeOf counts the letters and the digits of a piece, and how often one follows the other.
func shapeOf(t string) (letters, digits, turns int) {
	var last, seen bool
	for _, r := range t {
		d := unicode.IsDigit(r)
		if d {
			digits++
		} else {
			letters++
		}
		if seen && d != last {
			turns++
		}
		last, seen = d, true
	}
	return letters, digits, turns
}

// isRandom tells whether a piece looks made by a machine: letters and digits that keep changing places, or a long run
// of hexadecimal characters.
func isRandom(t string, letters, digits, turns int) bool {
	if turns >= 2 && digits >= 2 && letters+digits >= 5 {
		return true
	}
	hex := strings.IndexFunc(t, func(r rune) bool { return !unicode.Is(unicode.ASCII_Hex_Digit, r) }) < 0
	return hex && digits >= 2 && letters >= 1 && letters+digits >= 7
}
