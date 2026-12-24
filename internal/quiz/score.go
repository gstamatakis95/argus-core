// The scores that need no model, and how far two judges agree.

package quiz

import (
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Verdicts, of a model or a person.
const (
	Right  = "right"
	Partly = "partly"
	Wrong  = "wrong"
)

// filler are words that say nothing about whether an answer is right.
var filler = map[string]bool{"a": true, "an": true, "the": true, "is": true, "are": true, "was": true, "were": true,
	"on": true, "in": true, "of": true, "to": true, "and": true, "by": true}

// F1 is the harmonic mean of precision and recall.
func F1(precision, recall float64) float64 {
	if precision+recall == 0 {
		return 0
	}
	return 2 * precision * recall / (precision + recall)
}

// wordsOf are the words of a text that count.
func wordsOf(text string) []string {
	return slices.DeleteFunc(textutil.Words(strings.ReplaceAll(text, "**", "")), func(w string) bool {
		return filler[w]
	})
}

// wordF1 compares the words of an answer with those of the expected one, as question answering benchmarks do.
func wordF1(answer, expected string) float64 {
	a, e := wordsOf(numbersRe.ReplaceAllString(answer, " ")), wordsOf(expected)
	if len(a) == 0 || len(e) == 0 {
		return 0
	}
	left := map[string]int{}
	for _, w := range e {
		left[w]++
	}
	same := 0
	for _, w := range a {
		if left[w] > 0 {
			left[w]--
			same++
		}
	}
	return F1(float64(same)/float64(len(a)), float64(same)/float64(len(e)))
}

// has tells whether an answer has an item, in one of its spellings, as whole words.
func has(answer, item string) bool {
	in := " " + strings.Join(textutil.Words(answer), " ") + " "
	for one := range strings.SplitSeq(item, "|") {
		if w := textutil.Words(one); len(w) > 0 && strings.Contains(in, " "+strings.Join(w, " ")+" ") {
			return true
		}
	}
	return false
}

// count is how many items an answer has.
func count(answer string, items []string) int {
	n := 0
	for _, x := range items {
		if has(answer, x) {
			n++
		}
	}
	return n
}

// Score fills in what can be told without a model.
func (a *Answer) Score(q Question) {
	text := numbersRe.ReplaceAllString(strings.ReplaceAll(a.Text, "**", ""), " ")
	a.Said = nil
	for _, x := range q.Wrong {
		if has(text, x) {
			a.Said = append(a.Said, x)
		}
	}
	found := count(text, q.Items)
	switch {
	case q.Open():
		a.Rule = verdict(a.Status != "answered" && len(a.Said) == 0, false)
	case len(q.Items) > 0:
		recall, precision := float64(found)/float64(len(q.Items)), 0.0
		if found > 0 {
			precision = float64(found) / float64(found+len(a.Said))
		}
		f := F1(precision, recall)
		a.ItemF1 = &f
		a.Rule = verdict(f == 1, found > 0)
	default:
		a.Rule = verdict(wordF1(text, q.Expected) >= 0.6, wordF1(text, q.Expected) >= 0.3)
	}
	if q.Expected != "" {
		f := wordF1(text, q.Expected)
		a.WordF1 = &f
	}
	if len(q.Sources) > 0 {
		n := 0
		for _, s := range q.Sources {
			if slices.Contains(a.Sources, s) {
				n++
			}
		}
		r := float64(n) / float64(len(q.Sources))
		a.SourceRecall = &r
	}
}

// verdict is right, partly or wrong.
func verdict(right, partly bool) string {
	switch {
	case right:
		return Right
	case partly:
		return Partly
	}
	return Wrong
}

// Agreement is how far two judges agree: the share of equal verdicts, and Cohen's kappa, which takes off what they would
// agree on by chance. 1 is full agreement, 0 is chance. Kappa is nil when both only ever gave one verdict.
type Agreement struct {
	Between string   `json:"between"`
	N       int      `json:"n"`
	Share   float64  `json:"share"`
	Kappa   *float64 `json:"kappa"`
}

// agree compares pairs of verdicts, leaving out those where one is missing. Nil when nothing is left.
func agree(between string, pairs [][2]string) *Agreement {
	n, same := 0, 0
	var by [2]map[string]float64
	by[0], by[1] = map[string]float64{}, map[string]float64{}
	for _, p := range pairs {
		if p[0] == "" || p[1] == "" {
			continue
		}
		n++
		if p[0] == p[1] {
			same++
		}
		by[0][p[0]]++
		by[1][p[1]]++
	}
	if n == 0 {
		return nil
	}
	out := &Agreement{Between: between, N: n, Share: float64(same) / float64(n)}
	chance := 0.0
	for v, k := range by[0] {
		chance += k * by[1][v] / float64(n*n)
	}
	if chance < 1 {
		k := (out.Share - chance) / (1 - chance)
		out.Kappa = &k
	}
	return out
}
