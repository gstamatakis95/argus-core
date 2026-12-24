// What to offer somebody who named a thing that does not exist.

package textutil

import (
	"cmp"
	"slices"
	"strings"
)

// Option is something that exists: its name, its id when that is something else, and other names it goes by.
type Option struct {
	Name    string
	ID      string
	Aliases []string
}

// String is the option as it is offered.
func (o Option) String() string {
	if o.ID == "" || o.ID == o.Name {
		return o.Name
	}
	return o.Name + " (" + o.ID + ")"
}

const (
	// alike is how alike two names must be spelled for one to be meant by the other.
	alike = 0.6
	// alikeID is the same for ids, which all begin alike.
	alikeID = 0.85
	// maxOffered is the most options that are offered, and maxListed the most that are listed when none is alike.
	maxOffered, maxListed = 3, 12
)

// Offer is a sentence that helps somebody who named what is not there: the options that are alike, else all of them
// when they are few, else empty.
func Offer(word string, options []Option) string {
	if s := Meant(word, options); s != "" || len(options) == 0 || len(options) > maxListed {
		return s
	}
	names := make([]string, len(options))
	for i, o := range options {
		names[i] = o.String()
	}
	return "There is " + strings.Join(names, ", ") + "."
}

// Meant asks whether one of the options that are alike was meant, empty when none is.
func Meant(word string, options []Option) string {
	type hit struct {
		o     Option
		score float64
	}
	var hits []hit
	for _, o := range options {
		if s := o.alike(NormLabel(word)); s >= alike {
			hits = append(hits, hit{o, s})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	if len(hits) == 0 {
		return ""
	}
	names := make([]string, 0, maxOffered)
	for _, h := range hits[:min(len(hits), maxOffered)] {
		names = append(names, h.o.String())
	}
	return "Did you mean " + strings.Join(names, " or ") + "?"
}

// alike is how much a word looks like the option, by any of its names. A name that holds the word, or is held by it,
// counts as alike.
func (o Option) alike(word string) float64 {
	best := 0.0
	if s := Similarity(NormLabel(o.ID), word); s >= alikeID {
		best = s
	}
	for _, n := range append([]string{o.Name}, o.Aliases...) {
		n = NormLabel(n)
		if n == "" || word == "" {
			continue
		}
		s := Similarity(n, word)
		if min(len(n), len(word)) > 3 && (strings.Contains(n, word) || strings.Contains(word, n)) {
			s = max(s, 0.9)
		}
		best = max(best, s)
	}
	return best
}

// Names are options that have only a name.
func Names(names []string) []Option {
	out := make([]Option, len(names))
	for i, n := range names {
		out[i] = Option{Name: n}
	}
	return out
}
