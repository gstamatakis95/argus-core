// The tree as documents are filed under it, and the filing by words. A document goes down from the top: at every level
// it follows the subjects whose words it has, and more than one only where they fit about as well.

package shape

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Subject is a subject of a tree. Words is what it has learned from its documents, nil when there were none.
type Subject struct {
	ID         string
	Parent     string
	Label      string
	Definition string
	Others     []string
	Words      Profile
	Without    []string // words that say nothing about it, whatever its documents have
	ByPerson   bool
	WordsID    string // what its words are kept under, for the caller
}

// Tree is the subjects of a taxonomy, ready for filing.
type Tree struct {
	Plan     Plan
	Subjects []Subject
	Common   Common
	Floor    float64 // a text that scores less on a subject is not about it
	at       map[string]int
	under    map[string][]int
	speaks   map[string][]vote // for each word, the subjects it speaks for
}

// vote is how much a word speaks for a subject.
type vote struct {
	subject int
	by      float64
}

// LeastFloor is the floor of a tree that was not drafted from documents.
const LeastFloor = 0.02

// NewTree makes a tree. A subject whose parent is not there is at the top, and so is one that would be above itself.
func NewTree(p Plan, subjects []Subject, c Common, floor float64) *Tree {
	t := &Tree{Plan: p, Subjects: subjects, Common: c, Floor: max(floor, LeastFloor), at: map[string]int{},
		under: map[string][]int{}, speaks: map[string][]vote{}}
	for i, s := range subjects {
		t.at[s.ID] = i
	}
	for i, s := range subjects {
		if _, ok := t.at[s.Parent]; !ok || t.circles(s.ID) {
			subjects[i].Parent = ""
		}
		t.under[subjects[i].Parent] = append(t.under[subjects[i].Parent], i)
	}
	for _, i := range t.under[""] {
		t.profile(i)
	}
	return t
}

// circles tells whether a subject is above itself.
func (t *Tree) circles(id string) bool {
	up := t.Subjects[t.at[id]].Parent
	for range t.Subjects {
		i, ok := t.at[up]
		if !ok || up == id {
			return ok
		}
		up = t.Subjects[i].Parent
	}
	return false
}

// profile works out what speaks for a subject, which is also what speaks for the subjects under it.
func (t *Tree) profile(i int) Profile {
	s := t.Subjects[i]
	own := s.Words
	if len(own) == 0 {
		own = ProfileOfName(s.Label, s.Others, s.Definition, t.Common)
	}
	ps := []Profile{own}
	var below []Profile
	for _, k := range t.under[s.ID] {
		below = append(below, t.profile(k))
	}
	if len(below) > 0 {
		ps = append(ps, together(below))
	}
	p := maps.Clone(together(ps))
	for _, w := range s.Without {
		delete(p, w)
	}
	for w, v := range p {
		t.speaks[w] = append(t.speaks[w], vote{i, v})
	}
	return p
}

// Get is a subject by its id, false when there is none.
func (t *Tree) Get(id string) (Subject, bool) {
	i, ok := t.at[id]
	if !ok {
		return Subject{}, false
	}
	return t.Subjects[i], true
}

// Under are the subjects right under one, or at the top for an empty id.
func (t *Tree) Under(id string) []Subject {
	out := make([]Subject, 0, len(t.under[id]))
	for _, i := range t.under[id] {
		out = append(out, t.Subjects[i])
	}
	return out
}

// Path are the labels from the top down to a subject.
func (t *Tree) Path(id string) []string {
	var out []string
	for s, ok := t.Get(id); ok; s, ok = t.Get(s.Parent) {
		out = append(out, s.Label)
	}
	slices.Reverse(out)
	return out
}

// Level is how deep a subject is, 1 at the top.
func (t *Tree) Level(id string) int { return len(t.Path(id)) }

// Below are the ids of a subject and of all under it.
func (t *Tree) Below(id string) []string {
	out := []string{id}
	for _, i := range t.under[id] {
		out = append(out, t.Below(t.Subjects[i].ID)...)
	}
	return out
}

// Scores are how well a text fits each subject, by the place of the subject.
func (t *Tree) Scores(b Bag) []float64 {
	out := make([]float64, len(t.Subjects))
	if b.Long == 0 {
		return out
	}
	for w, v := range b.Of {
		for _, x := range t.speaks[w] {
			out[x.subject] += v * x.by
		}
	}
	for i := range out {
		out[i] /= b.Long * scale
	}
	return out
}

// WordFiling files by words.
type WordFiling struct {
	Close float64 `json:"close"` // a second subject counts when it fits at least this well, compared with the best one
	Most  int     `json:"most"`  // the most subjects of a document
}

// standardFiling are the parameters when none are set.
var standardFiling = WordFiling{Close: 0.9, Most: 3}

// Check refuses values that cannot work.
func (f WordFiling) Check() error {
	return errors.Join(share("close", f.Close), atLeast("most", f.Most, 1))
}

// File files texts.
func (f WordFiling) File(_ context.Context, t *Tree, ts []Text) ([][]Place, error) {
	out := make([][]Place, len(ts))
	for i, x := range ts {
		b := BagOf(x)
		found := f.down(t, t.Scores(b), "")
		slices.SortStableFunc(found, func(a, b Place) int { return cmp.Compare(b.Score, a.Score) })
		out[i] = found[:min(len(found), f.Most)]
		for j := range out[i] {
			out[i][j].quote(t, x.Body)
		}
	}
	return out, nil
}

// down goes from a subject to those under it that fit, as deep as they do.
func (f WordFiling) down(t *Tree, scores []float64, from string) []Place {
	best := 0.0
	for _, i := range t.under[from] {
		best = max(best, scores[i])
	}
	if best < t.Floor {
		return nil
	}
	var out []Place
	for _, i := range t.under[from] {
		if scores[i] < t.Floor || scores[i] < f.Close*best {
			continue
		}
		if deeper := f.down(t, scores, t.Subjects[i].ID); len(deeper) > 0 {
			out = append(out, deeper...)
			continue
		}
		out = append(out, Place{Subject: t.Subjects[i].ID, Score: math.Round(scores[i]*1e4) / 1e4})
	}
	return out
}

const (
	quoteLong = 300 // the characters of a quote
	quoteFrom = 400 // the sentences of a text that are looked at
)

// quote finds the sentence of a text that says the most about the subject of a place. A greeting or a name alone counts
// for less than a sentence.
func (p *Place) quote(t *Tree, body string) {
	i := t.at[p.Subject]
	best, from, to := 0.0, 0, 0
	for _, s := range sentences(body, quoteFrom) {
		sum, n := 0.0, 0
		for w := range BagOf(Text{Body: body[s[0]:s[1]]}).Of {
			n++
			for _, v := range t.speaks[w] {
				if v.subject == i {
					sum += v.by
				}
			}
		}
		if score := sum / math.Sqrt(float64(n+4)) * min(1, float64(n)/saysMuch); n > 0 && score > best {
			best, from, to = score, s[0], s[1]
		}
	}
	if best == 0 {
		o := Opening(Text{Body: body})
		p.Start, p.End, p.Quote = o.Start, o.End, o.Quote
		return
	}
	p.cut(body, from, to)
}

// cut takes a part of a text, given in bytes, as the quote.
func (p *Place) cut(body string, from, to int) {
	q := []rune(body[from:to])
	q = q[:min(len(q), quoteLong)]
	p.Start = utf8.RuneCountInString(body[:from])
	p.End, p.Quote = p.Start+len(q), string(q)
}

// sentences are the places of the sentences of a text, in bytes, at most a number of them.
func sentences(s string, most int) [][2]int {
	var out [][2]int
	from := 0
	end := func(to int) {
		part := s[from:to]
		lead := len(part) - len(strings.TrimLeftFunc(part, unicode.IsSpace))
		if text := strings.TrimSpace(part); text != "" {
			out = append(out, [2]int{from + lead, from + lead + len(text)})
		}
		from = to
	}
	for i, r := range s {
		if len(out) == most {
			return out
		}
		next := i + utf8.RuneLen(max(r, 0))
		if r == '\n' || strings.ContainsRune(".!?。", r) && (next >= len(s) || s[next] == ' ' || r == '。') {
			end(min(next, len(s)))
		}
	}
	end(len(s))
	return out[:min(len(out), most)]
}

// PlaceIn is a place under a subject that somebody chose, with the part of the text that says the most about it.
func PlaceIn(t *Tree, subject string, x Text) Place {
	p := Place{Subject: subject, Score: 1}
	if _, ok := t.at[subject]; ok {
		p.quote(t, x.Body)
	}
	return p
}

// saysMuch is how many telling words make a sentence worth quoting.
const saysMuch = 3

// Opening is the place of a text that fits no subject. Its quote is the first sentence that says much, or the one that
// says the most.
func Opening(x Text) Place {
	p, most := Place{}, -1
	for _, s := range sentences(x.Body, quoteFrom) {
		n := len(BagOf(Text{Body: x.Body[s[0]:s[1]]}).Of)
		if n > most {
			most = n
			p.cut(x.Body, s[0], s[1])
		}
		if n >= saysMuch {
			break
		}
	}
	return p
}

// FloorOf is the floor of a drafted tree: what nearly all of its texts score on the subject at the top that they are
// in.
func FloorOf(c *Corpus, top []*Node) float64 {
	var all []float64
	for _, n := range top {
		if len(n.Texts) == 0 {
			continue
		}
		all = append(all, c.fits(n.Texts)...)
	}
	if len(all) == 0 {
		return LeastFloor
	}
	slices.Sort(all)
	return min(0.06, max(LeastFloor, 0.7*all[len(all)/50]))
}

// ProfileIn is the profile of some of the texts of a corpus.
func ProfileIn(c *Corpus, of []int) Profile { return c.profile(of) }
