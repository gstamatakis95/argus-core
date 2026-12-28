// The reranker that needs no model. It looks at what the search methods cannot see one document at a time: which words
// of the question tell these candidates apart, whether they stand close together, and whether they are in the name.

package rerank

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
)

// mostText is how many bytes of a text are compared.
const mostText = 4000

// alike is what a word counts that only shares its stem with a word of the question.
const alike = 0.8

// Words weighs four things, each between 0 and 1: the score of the search, how much of the question the candidate
// covers, how much of it stands in the title, and how close together the words stand.
type Words struct {
	Search float64 `json:"search"`
	Cover  float64 `json:"cover"`
	Title  float64 `json:"title"`
	Close  float64 `json:"close"`
}

// defaultWords are the weights that did best on the saas documents of the search benchmark, of 81 that were tried. The
// insurance documents were not looked at for it.
func defaultWords() Words { return Words{Search: 0.2, Cover: 0.4, Title: 0.3, Close: 0.1} }

// Check refuses weights that are no shares.
func (w Words) Check() error {
	return shares(map[string]float64{"search": w.Search, "cover": w.Cover, "title": w.Title, "close": w.Close})
}

// shares reports a parameter that is not between 0 and 1.
func shares(params map[string]float64) error {
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if v := params[name]; !(v >= 0 && v <= 1) {
			return fmt.Errorf("%s must be between 0 and 1", name)
		}
	}
	return nil
}

// Info names it.
func (Words) Info() port.Info { return port.Info{Name: "words"} }

// match is how the words of the question were found in one candidate: how well each fits, in the text and in the title,
// and where they stand.
type match struct {
	all, title []float64
	at         []place
}

// place is where a word of the question stands.
type place struct{ word, pos int }

// Rerank scores every candidate. Words that no candidate has say nothing about their order and are left out.
func (w Words) Rerank(_ context.Context, r port.Request) ([]port.Score, error) {
	var words []string
	for _, x := range textutil.Words(r.Query) {
		if !slices.Contains(words, x) {
			words = append(words, x)
		}
	}
	found := make([]match, len(r.Candidates))
	in := make([]float64, len(words))
	for i, c := range r.Candidates {
		found[i] = matchOf(words, c)
		for k, fit := range found[i].all {
			if fit > 0 {
				in[k]++
			}
		}
	}
	rare, total := make([]float64, len(words)), 0.0
	for k, n := range in {
		if n > 0 {
			rare[k] = math.Log(1 + (float64(len(found))-n+0.5)/(n+0.5))
			total += rare[k]
		}
	}
	if total == 0 {
		return nil, nil
	}
	top := max(r.Candidates[0].Score, math.SmallestNonzeroFloat64)
	out := make([]port.Score, len(found))
	for i, m := range found {
		c := r.Candidates[i]
		out[i] = port.Score{ID: c.ID, Relevance: w.Search*c.Score/top + w.Cover*weigh(m.all, rare)/total +
			w.Title*weigh(m.title, rare)/total + w.Close*closeness(m.at)*weigh(m.all, rare)/total}
	}
	return out, nil
}

// weigh adds up how well the words fit, the rare ones counting most.
func weigh(fits, rare []float64) float64 {
	s := 0.0
	for k, f := range fits {
		s += f * rare[k]
	}
	return s
}

// matchOf looks for the words of the question in a candidate.
func matchOf(words []string, c port.Candidate) match {
	m := match{all: make([]float64, len(words)), title: make([]float64, len(words))}
	title := textutil.Words(c.Title)
	for pos, x := range append(title, textutil.Words(head(c.Text))...) {
		for k, q := range words {
			f := fit(q, x)
			if f == 0 {
				continue
			}
			m.all[k] = max(m.all[k], f)
			if pos < len(title) {
				m.title[k] = max(m.title[k], f)
				continue
			}
			m.at = append(m.at, place{word: k, pos: pos})
		}
	}
	return m
}

// head is the start of a long text, cut between two characters.
func head(s string) string {
	if len(s) <= mostText {
		return s
	}
	n := mostText
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fit is 1 for the same word, less for two words with a long common start such as subscribe and subscription, else 0.
func fit(a, b string) float64 {
	if a == b {
		return 1
	}
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	if n >= 4 && 2*n > max(len(a), len(b)) {
		return alike
	}
	return 0
}

// closeness is the number of different words divided by the length of the shortest stretch that has them all, 0 for
// fewer than two words.
func closeness(at []place) float64 {
	count := map[int]int{}
	for _, p := range at {
		count[p.word] = 0
	}
	need, have, from := len(count), 0, 0
	if need < 2 {
		return 0
	}
	best := math.MaxInt
	for _, p := range at {
		if count[p.word]++; count[p.word] == 1 {
			have++
		}
		for have == need {
			best = min(best, p.pos-at[from].pos+1)
			if count[at[from].word]--; count[at[from].word] == 0 {
				have--
			}
			from++
		}
	}
	return min(1, float64(need)/float64(best))
}
