// Package form reads texts of the same wording like a form that was filled in. The words that all of them have are the
// form, and the places where they differ are its gaps. Learn finds the form of some texts that are set side by side.
// Read finds what another text has in the gaps, with the place of each value, and tells whether it follows the form.
//
// The package knows nothing of clusters or records. The clusters learn a form from the documents of a pattern, and the
// records read every document of it.
package form

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	comparedWords = 600  // the words of a text that are set side by side
	nearby        = 3    // the shared words shown on each side of a gap
	nearlyAll     = 0.9  // the share of the texts that must have a word in its place for it to be part of the form
	follows       = 0.8  // the share of the words of a form that a text must have to follow it
	shownLong     = 80   // characters of a value or of shared words that are shown
	quoteLong     = 300  // characters of a quote around a value
	valueLong     = 2000 // characters of a value
)

// Form is what texts of the same wording share.
type Form struct {
	Words []string `json:"words"` // as they are compared, in their order
	Gaps  []Gap    `json:"gaps"`  // in the order of the text
}

// Gap is a place where the texts differ. It stands before the word with the number At, or behind the last one.
type Gap struct {
	Name string `json:"name"`
	At   int    `json:"at"`
}

// Difference is what some texts have in a gap.
type Difference struct {
	At            int
	Before, After string // the words around it that they share
	Values        []Value
	Different     int // how many different values there are
}

// Value is what stands in a place, and in how many texts.
type Value struct {
	Text  string
	Texts int
}

// Found is what a text has in a gap, with its place in characters. The quote is the line around it.
type Found struct {
	Name                 string
	Text                 string
	Start, End           int
	Quote                string
	QuoteStart, QuoteEnd int // where the quote starts and ends in the text
}

// Learn sets texts side by side with the first one. It returns their form with gaps that have no names yet, and what
// the texts have in each gap. Two texts are the least.
func Learn(texts []string) (Form, []Difference) {
	if len(texts) < 2 {
		return Form{}, nil
	}
	s := side(texts)
	var out Form
	for _, w := range s.anchors {
		out.Words = append(out.Words, s.all[0][w].Key)
	}
	var ds []Difference
	for i := 0; i <= len(s.anchors); i++ {
		d := s.values(i)
		if d.Different < 2 {
			continue
		}
		d.Before, d.After = s.around(i)
		out.Gaps, ds = append(out.Gaps, Gap{At: i}), append(ds, d)
	}
	return out, ds
}

// Differences lists the places where texts differ, the ones with the most different values first, at most `most` places
// and values.
func Differences(texts []string, most int) []Difference {
	_, out := Learn(texts)
	slices.SortStableFunc(out, func(a, b Difference) int { return cmp.Compare(b.Different, a.Different) })
	out = out[:min(len(out), most)]
	for i := range out {
		out[i].Values = out[i].Values[:min(len(out[i].Values), most)]
	}
	return out
}

// sides are texts set side by side with the first one.
type sides struct {
	texts   []string
	all     [][]Token
	match   [][]int // for each text, where it has the words of the first one, -1 for none
	anchors []int   // the words of the first text that are part of the form
}

// side sets texts side by side.
func side(texts []string) sides {
	s := sides{texts: texts, all: make([][]Token, len(texts)), match: make([][]int, len(texts))}
	for i, t := range texts {
		s.all[i] = Tokens(t, comparedWords)
		s.match[i] = aligned(s.all[0], s.all[i])
	}
	fixed := make([]bool, len(s.all[0]))
	for w := range fixed {
		n := 0
		for _, m := range s.match {
			if m[w] >= 0 {
				n++
			}
		}
		fixed[w] = !s.all[0][w].Varies && float64(n) >= nearlyAll*float64(len(texts))
	}
	s.loosen(fixed)
	for w, ok := range fixed {
		if ok {
			s.anchors = append(s.anchors, w)
		}
	}
	return s
}

// loosen takes words out of the form that are written together with something that varies, so that a gap holds web-12
// and not only 12, and a whole address or path.
func (s sides) loosen(fixed []bool) {
	text, ts := s.texts[0], s.all[0]
	joined := func(i int) bool { return joins(text[ts[i].End:ts[i+1].Start]) }
	for i := 1; i < len(ts); i++ {
		if !fixed[i-1] && joined(i-1) {
			fixed[i] = false
		}
	}
	for i := len(ts) - 2; i >= 0; i-- {
		if !fixed[i+1] && joined(i) {
			fixed[i] = false
		}
	}
}

// joins tells whether what stands between two words makes one of them.
func joins(between string) bool {
	if between == "" || between == "://" {
		return true
	}
	return !strings.ContainsFunc(between, func(r rune) bool { return !strings.ContainsRune(`@./\-_+~&#%`, r) })
}

// aligned finds for each word of a text its place in another one, -1 for none, so that as many words as possible stand
// side by side (longest common subsequence).
func aligned(a, b []Token) []int {
	n, m := len(a), len(b)
	out := make([]int, n)
	from := 0
	for from < min(n, m) && a[from].Key == b[from].Key {
		out[from] = from
		from++
	}
	n, m = n-from, m-from
	long := make([]int16, (n+1)*(m+1))
	at := func(i, j int) *int16 { return &long[i*(m+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[from+i].Key == b[from+j].Key {
				*at(i, j) = *at(i+1, j+1) + 1
			} else {
				*at(i, j) = max(*at(i+1, j), *at(i, j+1))
			}
		}
	}
	for i, j := 0, 0; i < n; i++ {
		out[from+i] = -1
		for j < m && a[from+i].Key != b[from+j].Key && *at(i, j+1) >= *at(i+1, j) {
			j++
		}
		if j < m && a[from+i].Key == b[from+j].Key {
			out[from+i] = from + j
			j++
		}
	}
	return out
}

// between are the words of a text that lie before a word of the form and behind the one before it. ok is false for a
// text without one of the two.
func between(match []int, at, words int) (from, to int, ok bool) {
	to = words
	if at > 0 {
		if match[at-1] < 0 {
			return 0, 0, false
		}
		from = match[at-1] + 1
	}
	if at < len(match) {
		if match[at] < 0 {
			return 0, 0, false
		}
		to = match[at]
	}
	return from, to, to >= from
}

// values lists what the texts have before the anchor i, the most frequent first.
func (s sides) values(i int) Difference {
	n := map[string]int{}
	for t, ts := range s.all {
		match := make([]int, len(s.anchors))
		for k, w := range s.anchors {
			match[k] = s.match[t][w]
		}
		from, to, ok := between(match, i, len(ts))
		if !ok {
			continue
		}
		v := ""
		if to > from {
			start, end := whole(s.texts[t], ts, from, to)
			v = Short(s.texts[t][start:end], shownLong)
		}
		n[v]++
	}
	d := Difference{At: i, Different: len(n)}
	for v, k := range n {
		d.Values = append(d.Values, Value{v, k})
	}
	slices.SortFunc(d.Values, func(a, b Value) int {
		return cmp.Or(cmp.Compare(b.Texts, a.Texts), cmp.Compare(a.Text, b.Text))
	})
	return d
}

// around are the shared words on both sides of the gap before the anchor i.
func (s sides) around(i int) (string, string) {
	first, ts, anchors := s.texts[0], s.all[0], s.anchors
	before, after := "", ""
	if j := i - 1; j >= 0 {
		k := j
		for k > 0 && j-k < nearby-1 && anchors[k-1] == anchors[k]-1 {
			k--
		}
		before = first[ts[anchors[k]].Start:ts[anchors[j]].End]
	}
	if i < len(anchors) {
		k := i
		for k+1 < len(anchors) && k-i < nearby-1 && anchors[k+1] == anchors[k]+1 {
			k++
		}
		after = first[ts[anchors[i]].Start:ts[anchors[k]].End]
	}
	return Short(before, shownLong), Short(after, shownLong)
}

// whole is the part of a text from one word up to another, in bytes, with the marks that belong to it: the slash that a
// path starts with, a sign, a percent sign behind.
func whole(text string, ts []Token, from, to int) (int, int) {
	start, end := ts[from].Start, ts[to-1].End
	lead := strings.TrimRight(text[:start], `/\~+-.#$@`)
	r, _ := utf8.DecodeLastRuneInString(lead)
	if lead == "" || unicode.IsSpace(r) || strings.ContainsRune(`=:("'[<{`, r) {
		start = len(lead)
	}
	if end < len(text) && strings.IndexByte("%/", text[end]) >= 0 {
		r, _ := utf8.DecodeRuneInString(text[end+1:])
		if end+1 == len(text) || !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			end++
		}
	}
	return start, end
}

// Read finds what a text has in the gaps of the form, in the order of the text. A gap that the text leaves empty is not
// among them. ok is false when the text does not follow the form.
func (f Form) Read(text string) (out []Found, ok bool) {
	ts := Tokens(text, comparedWords)
	words := make([]Token, len(f.Words))
	for i, w := range f.Words {
		words[i].Key = w
	}
	match := aligned(words, ts)
	n := 0
	for _, m := range match {
		if m >= 0 {
			n++
		}
	}
	if len(ts) == 0 || float64(n) < follows*float64(len(match)) {
		return nil, false
	}
	p := places{text: text}
	for _, g := range f.Gaps {
		from, to, ok := between(match, min(g.At, len(match)), len(ts))
		if !ok || from == to {
			continue
		}
		start, end := whole(text, ts, from, to)
		out = append(out, p.found(g.Name, start, end))
	}
	return out, true
}

// places counts characters up to places in a text that come one after the other.
type places struct {
	text        string
	bytes, runs int
}

// at is a place in characters.
func (p *places) at(to int) int {
	if to < p.bytes {
		p.bytes, p.runs = 0, 0
	}
	p.runs += utf8.RuneCountInString(p.text[p.bytes:to])
	p.bytes = to
	return p.runs
}

// found is a value with the line around it, or a part of that when it is long.
func (p *places) found(name string, start, end int) Found {
	end = start + cut(p.text[start:end], valueLong)
	from, to := strings.LastIndexAny(p.text[:start], "\r\n")+1, len(p.text)
	if i := strings.IndexAny(p.text[end:], "\r\n"); i >= 0 {
		to = end + i
	}
	if room := (quoteLong - utf8.RuneCountInString(p.text[start:end])) / 2; utf8.RuneCountInString(
		p.text[from:to]) > quoteLong {
		room = max(room, 0)
		to = end + cut(p.text[end:to], room)
		before := []rune(p.text[from:start])
		from = start - len(string(before[max(0, len(before)-room):]))
	}
	f := Found{Name: name, Text: p.text[start:end], Quote: p.text[from:to]}
	f.QuoteStart, f.Start, f.End, f.QuoteEnd = p.at(from), p.at(start), p.at(end), p.at(to)
	return f
}

// cut is how many bytes the first characters of a text have.
func cut(s string, most int) int {
	n := 0
	for i := range s {
		if n == most {
			return i
		}
		n++
	}
	return len(s)
}
