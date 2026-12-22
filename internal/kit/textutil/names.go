// When two spellings name the same person. Every check that a name is free and every lookup by name goes through here,
// so that nobody can be found under a name that was free for somebody else.

package textutil

import (
	"strings"
	"unicode"
)

// NameKey is what every spelling of a person's name has in common: case and surrounding space do not count. Two names
// have one key exactly when strings.EqualFold holds for them, so "İ" is not "I".
func NameKey(name string) string {
	return strings.Map(foldRune, strings.TrimSpace(name))
}

// SameName tells whether two spellings name one person.
func SameName(a, b string) bool {
	return NameKey(a) == NameKey(b)
}

// foldRune is the smallest of the characters that differ from r by case only.
func foldRune(r rune) rune {
	least := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		least = min(least, next)
	}
	return least
}
