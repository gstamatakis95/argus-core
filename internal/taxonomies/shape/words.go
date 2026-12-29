// Package shape has the algorithms of taxonomies: drafting a tree of subjects from texts, naming the subjects, filing a
// text under them, finding what to change in the tree, and measuring how good it is. It knows no database and no
// network. The four steps are stages of internal/algo, so another algorithm can take the place of any of them
// (stages.go), and each has one that needs no model.
//
// This file compares texts by their words. A word counts for more the more often a text has it and the fewer texts do.
package shape

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	bodyLong  = 40_000 // the characters of a text that are read, from its start
	everyday  = 0.4    // a word that more than this share of the texts have says nothing about them
	rarest    = 0.002  // the share that is assumed of a word that was not counted
	kept      = 0.01   // a word that fewer texts have is not kept in the counts
	mostWords = 300    // the words of a profile
	scale     = 5.0    // brings scores to a handy size
)

// Text is a document as the algorithms read it.
type Text struct {
	ID    string
	Title string
	Body  string
}

// all is the title and the beginning of the body.
func (t Text) all() string {
	b := t.Body
	if len(b) > bodyLong {
		b = strings.ToValidUTF8(b[:bodyLong], "")
	}
	return t.Title + "\n" + b
}

// empty are words that say nothing about a subject. Those of other languages are found by how many texts have them.
var empty = func() map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(`about above after again all also although always and another any anything are aren
		around because been before being below between both but can cannot could couldn did didn does doesn doing don
		done down during each either else ever every few for from further get gets getting give given gives going got
		had hadn has hasn have haven having her here hers him himself his how however into isn its itself just let like
		made make makes many may maybe might more most much must need needs never new next not nothing now off often
		once one only onto other others our out over own per please put quite rather really said same say says see seen
		several shall she should shouldn since some something still such take than that the their them then there these
		they thing things this those though through too two under until upon use used uses using very via want wants was
		wasn way ways well were weren what when where whether which while who whom whose why will with within without
		won would wouldn yes yet you your yours dear hello hi regards thank thanks sent wrote writes think know`) {
		out[w] = true
	}
	return out
}()

// telling tells whether a word can say what a text is about. Numbers, function words and Latin words of one or two
// letters do not.
func telling(w string) bool {
	if empty[w] || utf8.RuneCountInString(w) <= 2 && len(w) == utf8.RuneCountInString(w) {
		return false
	}
	return strings.IndexFunc(w, unicode.IsLetter) >= 0 && !unicode.IsDigit(rune(w[0]))
}

// Bag is the words of a text with how much each counts there, and the length of that as a vector.
type Bag struct {
	Of   map[string]float64
	Long float64
}

// BagOf reads the words of a text. A word that comes ten times counts for about three.
func BagOf(t Text) Bag {
	b := Bag{Of: map[string]float64{}}
	for _, w := range textutil.Words(t.all()) {
		if telling(w) {
			b.Of[w]++
		}
	}
	for w, n := range b.Of {
		v := 1 + math.Log(n)
		b.Of[w] = v
		b.Long += v * v
	}
	b.Long = math.Sqrt(b.Long)
	return b
}

// bags reads the words of many texts.
func bags(ts []Text) []Bag {
	out := make([]Bag, len(ts))
	for i, t := range ts {
		out[i] = BagOf(t)
	}
	return out
}

// Common says which share of the texts have each word. A word that is missing is rare.
type Common map[string]float64

// CommonOf counts the words of texts.
func CommonOf(bs []Bag) Common {
	n := map[string]int{}
	for _, b := range bs {
		for w := range b.Of {
			n[w]++
		}
	}
	out := Common{}
	for w, k := range n {
		if share := float64(k) / float64(len(bs)); share >= kept {
			out[w] = math.Round(share*1e4) / 1e4
		}
	}
	return out
}

// weight is how much a word tells, 0 for an everyday word. A few texts are too few to call a word everyday.
func (c Common) weight(w string) float64 {
	share := max(c[w], rarest)
	if share > everyday && len(c) > 0 {
		return 0
	}
	return math.Log(1 + 1/share)
}

// Profile is the words of a subject with how much each speaks for it.
type Profile map[string]float64

// ProfileOf is the profile of the texts about a subject.
func ProfileOf(bs []Bag, c Common) Profile {
	sum := Profile{}
	for _, b := range bs {
		long := 0.0
		for w, v := range b.Of {
			x := v * c.weight(w)
			long += x * x
		}
		if long == 0 {
			continue
		}
		long = math.Sqrt(long)
		for w, v := range b.Of {
			if x := v * c.weight(w); x > 0 {
				sum[w] += x / long
			}
		}
	}
	return sum.most(mostWords).unit(c)
}

// ProfileOfName is the profile of a subject that no text is known for yet: the words it is described with.
func ProfileOfName(label string, others []string, definition string, c Common) Profile {
	out := Profile{}
	add := func(text string, by float64) {
		for _, w := range textutil.Words(text) {
			for _, f := range formsOf(w) {
				out[f] = max(out[f], by*c.weight(f))
			}
		}
	}
	add(definition, 0.3)
	for _, o := range others {
		add(o, 0.8)
	}
	add(label, 1)
	return out.unit(c)
}

// formsOf is a word of a name as one and as many, because a subject is called "Refunds" and a text asks for a refund.
// It is empty for a word that says nothing.
func formsOf(w string) []string {
	if !telling(w) {
		return nil
	}
	if one := textutil.Singular(w); one != w {
		return []string{w, one}
	}
	return []string{w, w + "s"}
}

// unit gives a profile length one and then counts in how much each word tells, so that a text can be scored by how
// often it has the words alone.
func (p Profile) unit(c Common) Profile {
	long := 0.0
	for _, v := range p {
		long += v * v
	}
	if long == 0 {
		return Profile{}
	}
	long = math.Sqrt(long)
	for w := range p {
		p[w] = math.Round(p[w]/long*c.weight(w)*1e4) / 1e4
	}
	return p
}

// most keeps the words that count for the most.
func (p Profile) most(n int) Profile {
	if len(p) <= n {
		return p
	}
	out := make(Profile, n)
	for _, w := range p.Top(n) {
		out[w] = p[w]
	}
	return out
}

// Top are the words that count for the most, the first one the most.
func (p Profile) Top(n int) []string {
	ws := slices.SortedFunc(maps.Keys(p), func(a, b string) int {
		return cmp.Or(cmp.Compare(p[b], p[a]), cmp.Compare(a, b))
	})
	return ws[:min(n, len(ws))]
}

// Score is how much a text is about what a profile is of, from 0 to about 1.
func (p Profile) Score(b Bag) float64 {
	if b.Long == 0 {
		return 0
	}
	sum := 0.0
	for w, v := range b.Of {
		sum += v * p[w]
	}
	return sum / b.Long / scale
}

// together is the mean of profiles.
func together(ps []Profile) Profile {
	if len(ps) == 1 {
		return ps[0]
	}
	out := Profile{}
	for _, p := range ps {
		for w, v := range p {
			out[w] += v / float64(len(ps))
		}
	}
	return out
}

// Alike is how alike two profiles are, from 0 to 1.
func Alike(a, b Profile) float64 {
	dot, x, y := 0.0, 0.0, 0.0
	for w, v := range a {
		dot += v * b[w]
		x += v * v
	}
	for _, v := range b {
		y += v * v
	}
	if x == 0 || y == 0 {
		return 0
	}
	return dot / math.Sqrt(x*y)
}

// vectorsOf makes a vector of each text from its words, for a grouper, and tells how many places the vectors have. A
// word of one text only says nothing about others.
func vectorsOf(bs []Bag, c Common) ([]Vector, int) {
	in := map[string]int{}
	for _, b := range bs {
		for w := range b.Of {
			in[w]++
		}
	}
	place := map[string]int32{}
	for _, w := range slices.Sorted(maps.Keys(in)) {
		if in[w] > 1 && c.weight(w) > 0 {
			place[w] = int32(len(place)) //nolint:gosec // texts have far fewer words
		}
	}
	out := make([]Vector, len(bs))
	for i, b := range bs {
		for _, w := range slices.Sorted(maps.Keys(b.Of)) {
			if at, ok := place[w]; ok {
				out[i].At = append(out[i].At, at)
				out[i].Val = append(out[i].Val, float32(b.Of[w]*c.weight(w)))
			}
		}
		out[i].unit()
	}
	return out, len(place)
}
