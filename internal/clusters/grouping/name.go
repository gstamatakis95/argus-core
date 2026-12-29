// What a pattern is called. The name is the line of its central text that says the most
// about it, with a mark in the place of everything that varies.

package grouping

import (
	"math"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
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
	ts := form.Tokens(text, 2000)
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
func Short(s string, most int) string { return form.Short(s, most) }
