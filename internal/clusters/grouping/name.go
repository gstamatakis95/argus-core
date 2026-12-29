// What a pattern is called and where its texts differ. The name is the line of its central text that says the most
// about it, with a mark in the place of everything that varies.

package grouping

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// Gap is the mark in the place of what varies.
	Gap = "[…]"

	common   = 0.8 // the share of the texts that must have a word for it to be part of the wording
	lineLong = 18  // the words of a name at most
	nameLong = 120 // the characters of a name at most
)

// Fixed are the words that most texts of a group have.
func (f *Forest) Fixed(g Group) map[int32]bool {
	n := map[int32]int{}
	for _, l := range g.Leaves {
		for w := range counts(f.Leaves[l].Words) {
			n[w] += f.Leaves[l].Texts
		}
	}
	out := map[int32]bool{}
	for w, k := range n {
		if float64(k) >= common*float64(g.Texts) {
			out[w] = true
		}
	}
	return out
}

// Frequencies count in how many texts each word is.
func (f *Forest) Frequencies() []int {
	df, seen := make([]int, f.Words.Len()), make([]int, f.Words.Len())
	for i, l := range f.Leaves {
		for _, w := range l.Words {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				df[w] += l.Texts
			}
		}
	}
	return df
}

// Line is a part of a text, in bytes, and the name made of it.
type Line struct {
	Start, End int
	Name       string
}

// Tell finds the line of a text that says the most about its group. fixed are the words of the wording, df in how
// many texts each word is.
func (f *Forest) Tell(text string, fixed map[int32]bool, df []int) Line {
	ts := Tokens(text, 2000)
	if len(ts) == 0 {
		return Line{Name: Gap}
	}
	var most Line
	best := math.Inf(-1)
	for i, l := range linesOf(text, ts) {
		score := f.score(l, fixed, df) / (1 + 0.1*float64(i))
		if score > best {
			best = score
			most = Line{l[0].Start, l[len(l)-1].End, f.write(text, l, fixed)}
		}
	}
	return most
}

// linesOf cuts the words of a text into lines, and long lines into pieces.
func linesOf(text string, ts []Token) [][]Token {
	var out [][]Token
	from := 0
	for i := 1; i <= len(ts); i++ {
		if i == len(ts) || i-from == lineLong || strings.ContainsAny(text[ts[i-1].End:ts[i].Start], "\r\n") {
			out = append(out, ts[from:i])
			from = i
		}
	}
	return out
}

// score is how much a line tells: how rare its fixed words are, less when it has only a few or varies a lot.
func (f *Forest) score(line []Token, fixed map[int32]bool, df []int) float64 {
	sum, n := 0.0, 0.0
	for _, t := range line {
		if id, ok := f.fixedWord(t, fixed); ok {
			sum += math.Log(1 + float64(f.Texts)/float64(max(1, df[id])))
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n * min(1, n/6) * (0.75 + 0.25*n/float64(len(line)))
}

// fixedWord is the number of a word that is part of the wording.
func (f *Forest) fixedWord(t Token, fixed map[int32]bool) (int32, bool) {
	id, ok := f.Words.ID(t.Key)
	return id, ok && !t.Varies && fixed[id]
}

// write writes a line with a mark for what varies.
func (f *Forest) write(text string, line []Token, fixed map[int32]bool) string {
	var b strings.Builder
	gap, end := false, line[0].Start
	for _, t := range line {
		if _, ok := f.fixedWord(t, fixed); !ok {
			if !gap {
				b.WriteString(text[end:t.Start])
				b.WriteString(Gap)
			}
			gap, end = true, t.End
			continue
		}
		b.WriteString(text[end:t.Start])
		b.WriteString(text[t.Start:t.End])
		gap, end = false, t.End
	}
	rest := text[end:]
	if i := strings.IndexFunc(rest, func(r rune) bool { return !unicode.IsPunct(r) }); i > 0 && i <= 2 {
		b.WriteString(rest[:i])
	}
	return strings.Trim(Short(b.String(), nameLong), ",;:- ")
}

// Short puts a text on one line and cuts it after a word when it is longer than most characters.
func Short(s string, most int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	cut := string([]rune(s)[:most-1])
	if i := strings.LastIndexFunc(cut, unicode.IsSpace); i > len(cut)/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// Difference is a place where the texts of a pattern differ.
type Difference struct {
	Before, After string // the words around it that they share
	Values        []Value
	Different     int // how many different values there are
}

// Value is what stands in a place, and in how many texts.
type Value struct {
	Text  string
	Texts int
}

const (
	comparedWords = 600 // the words of a text that are set side by side
	nearby        = 3   // the shared words shown on each side of a place
)

// Differences sets texts side by side with the first one and lists the places where they differ, the ones with the
// most different values first, at most `most` places and values.
func Differences(texts []string, most int) []Difference {
	if len(texts) < 2 {
		return nil
	}
	all := make([][]Token, len(texts))
	for i, s := range texts {
		all[i] = Tokens(s, comparedWords)
	}
	match := make([][]int, len(texts))
	each(len(texts), func(i int) { match[i] = aligned(all[0], all[i]) })
	var anchors []int
	for w := range all[0] {
		n := 0
		for _, m := range match {
			if m[w] >= 0 {
				n++
			}
		}
		if float64(n) >= 0.9*float64(len(texts)) {
			anchors = append(anchors, w)
		}
	}
	var out []Difference
	for i := 0; i <= len(anchors); i++ {
		p := place{texts: texts, all: all, match: match, from: -1, to: len(all[0])}
		if i > 0 {
			p.from = anchors[i-1]
		}
		if i < len(anchors) {
			p.to = anchors[i]
		}
		d := p.values()
		if d.Different < 2 {
			continue
		}
		d.Before, d.After = p.around(anchors, i)
		d.Values = d.Values[:min(len(d.Values), most)]
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(a, b Difference) int { return cmp.Compare(b.Different, a.Different) })
	return out[:min(len(out), most)]
}

// aligned finds for each word of a text its place in another one, -1 for none, so that as many words as possible stand
// side by side (longest common subsequence).
func aligned(a, b []Token) []int {
	n, m := len(a), len(b)
	long := make([]int16, (n+1)*(m+1))
	at := func(i, j int) *int16 { return &long[i*(m+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i].Key == b[j].Key {
				*at(i, j) = *at(i+1, j+1) + 1
			} else {
				*at(i, j) = max(*at(i+1, j), *at(i, j+1))
			}
		}
	}
	out := make([]int, n)
	for i, j := 0, 0; i < n; i++ {
		out[i] = -1
		for j < m && a[i].Key != b[j].Key && *at(i, j+1) >= *at(i+1, j) {
			j++
		}
		if j < m && a[i].Key == b[j].Key {
			out[i] = j
			j++
		}
	}
	return out
}

// place is what lies between two shared words of the first text, or before the first and after the last one.
type place struct {
	texts    []string
	all      [][]Token
	match    [][]int
	from, to int
}

// values lists what the texts have there, the most frequent first. A text without one of the shared words says nothing.
func (p place) values() Difference {
	n := map[string]int{}
	for t, ts := range p.all {
		from, to := 0, len(ts)
		if p.from >= 0 {
			from = p.match[t][p.from] + 1
		}
		if p.to < len(p.all[0]) {
			to = p.match[t][p.to]
		}
		if p.from >= 0 && from == 0 || to < from {
			continue
		}
		v := ""
		if to > from {
			v = Short(p.texts[t][ts[from].Start:ts[to-1].End], 80)
		}
		n[v]++
	}
	d := Difference{Different: len(n)}
	for v, k := range n {
		d.Values = append(d.Values, Value{v, k})
	}
	slices.SortFunc(d.Values, func(a, b Value) int {
		return cmp.Or(cmp.Compare(b.Texts, a.Texts), cmp.Compare(a.Text, b.Text))
	})
	return d
}

// around are the shared words on both sides of the place before anchor i.
func (p place) around(anchors []int, i int) (string, string) {
	first, ts := p.texts[0], p.all[0]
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
	return Short(before, 80), Short(after, 80)
}
