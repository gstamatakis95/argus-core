// Texts cut to a length that people and models are shown.

package form

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Short puts a text on one line and cuts it after a word when it is longer than most characters.
func Short(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	cut := string([]rune(s)[:most-1])
	if i := strings.LastIndexFunc(cut, unicode.IsSpace); i > len(cut)/2 {
		cut = cut[:i]
	}
	return cut + "…"
}
