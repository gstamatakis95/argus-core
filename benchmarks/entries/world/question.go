// The questions about the invented company and the check that needs no model.

package world

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Question is one question. Expected is the answer in a sentence, Items the names or dates that a right answer has,
// each in spellings divided by "|", and Wrong the ones that it must not have, such as an owner whose handover was
// cancelled. A question without Items has no answer on record, and saying so is right.
type Question struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Question string   `json:"question"`
	Expected string   `json:"expected,omitempty"`
	Items    []string `json:"items,omitempty"`
	Wrong    []string `json:"wrong,omitempty"`
	Sources  []string `json:"sources,omitempty"` // references of the entries that hold the answer
	Today    string   `json:"today"`             // the day it is asked on
}

// numbersRe finds the source numbers of an answer.
var numbersRe = regexp.MustCompile(`\[\d+\]`)

// Right tells whether an answer has all it should have and nothing it should not. Answered is false when argus said
// that it does not know.
func (q Question) Right(answer string, answered bool) bool {
	text := " " + strings.Join(textutil.Words(numbersRe.ReplaceAllString(answer, " ")), " ") + " "
	has := func(item string) bool {
		return slices.ContainsFunc(strings.Split(item, "|"), func(one string) bool {
			return strings.Contains(text, " "+strings.Join(textutil.Words(one), " ")+" ")
		})
	}
	if slices.ContainsFunc(q.Wrong, has) {
		return false
	}
	if len(q.Items) == 0 {
		return !answered
	}
	return !slices.ContainsFunc(q.Items, func(item string) bool { return !has(item) })
}
