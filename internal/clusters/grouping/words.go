// Package grouping puts texts into groups, without a model of its own and without knowing where the texts come from.
//
// There are two ways. Patterns are texts that share most of their words, such as a hundred reports of one error that
// differ in an id and a time (patterns.go). Topics are texts that mean about the same, found from one vector per
// text (topics.go). Both are stages of internal/algo, so another algorithm can take the place of either.
package grouping

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
)

// Token is a word of a text.
type Token = form.Token

// Blank stands in the place of a word that varies.
const Blank int32 = 0

// blankMark is Blank in a wording that is written out. No word looks like it.
const blankMark = "_"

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

// put adds a word to a text, unless it is a second blank in a row.
func put(to []int32, id int32) []int32 {
	if id == Blank && len(to) > 0 && to[len(to)-1] == Blank {
		return to
	}
	return append(to, id)
}
