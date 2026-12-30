// Measures of a whole tree. Checks of one subject at a time do not show that a tree is poor: names that repeat the one
// above, subjects with one narrower subject, and documents that are everywhere at once.

package shape

import (
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Measures say how good a tree is. All but Levels are shares from 0 to 1.
type Measures struct {
	Filed   float64 `json:"filed"`
	InMany  float64 `json:"in_many"`
	Repeats float64 `json:"repeats"`
	Single  float64 `json:"single"`
	Largest float64 `json:"largest"`
	Levels  int     `json:"levels"`
}

// Measure measures a tree. docs are the documents filed right under each subject, one counts more
// documents under each that are filed nowhere else, and all is how many documents there are.
func Measure(t *Tree, docs map[string][]string, one map[string]int, all int) Measures {
	tops := map[string]int{}
	alone, largest, names, single, parents, levels := 0, 0, 0, 0, 0, 0
	for _, top := range t.Under("") {
		in, sole := map[string]bool{}, 0
		for _, id := range t.Below(top.ID) {
			sole += one[id]
			for _, d := range docs[id] {
				in[d] = true
			}
		}
		for d := range in {
			tops[d]++
		}
		alone += sole
		largest = max(largest, len(in)+sole)
	}
	many := 0
	for _, n := range tops {
		if n > 1 {
			many++
		}
	}
	for _, s := range t.Subjects {
		if again(t, s) {
			names++
		}
		if n := len(t.under[s.ID]); n > 0 {
			parents++
			if n == 1 {
				single++
			}
		}
		levels = max(levels, t.Level(s.ID))
	}
	filed := len(tops) + alone
	return Measures{Filed: part(filed, all), InMany: part(many, filed), Repeats: part(names, len(t.Subjects)),
		Single: part(single, parents), Largest: part(largest, filed), Levels: levels}
}

// part is a share, 0 of nothing.
func part(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return min(1, float64(n)/float64(of))
}

// again tells whether the name of a subject has no word that the names above it do not have.
func again(t *Tree, s Subject) bool {
	above := map[string]bool{}
	for up, ok := t.Get(s.Parent); ok; up, ok = t.Get(up.Parent) {
		for _, w := range textutil.Tokens(up.Label) {
			above[textutil.Singular(w)] = true
		}
	}
	return len(above) > 0 && !slices.ContainsFunc(textutil.Tokens(s.Label), func(w string) bool {
		return !above[textutil.Singular(w)]
	})
}

// overlap is the share of the smaller of two sets of documents that is in the other one too.
func overlap(a, b []string) float64 {
	in := map[string]bool{}
	for _, d := range a {
		in[d] = true
	}
	n := 0
	for d := range setOf(b) {
		if in[d] {
			n++
		}
	}
	return part(n, min(len(a), len(b)))
}

// setOf is a list as a set.
func setOf(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}
