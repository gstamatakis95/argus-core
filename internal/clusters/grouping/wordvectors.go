// Vectors from words alone, for when no embedding model is set up, and the words that tell a topic from the others.

package grouping

import (
	"cmp"
	"math"
	"slices"
	"unicode/utf8"
)

// wordPlaces is how many places a vector of words has. A word has its place by its letters, whatever other words there
// are, so that vectors made today and next month can be compared. Two words may share a place.
const wordPlaces = 1 << 14

// WordVectors makes a vector of each wording from its words, and tells how many places the vectors have. texts says how
// many texts have each wording. A word counts for more the more often the text has it and the fewer texts do. A word of
// one text only says nothing about others and is left out.
func WordVectors(wordings [][]int32, texts []int, words *Words) ([]Vector, int) {
	df, all := frequencies(wordings, texts, words)
	place := make([]int32, len(df))
	for w, n := range df {
		place[w] = -1
		if n > 1 && telling(words.list[w]) {
			place[w] = placeOf(words.list[w])
		}
	}
	out := make([]Vector, len(wordings))
	each(len(wordings), func(i int) {
		v := Vector{At: []int32{}}
		ws := slices.Sorted(slices.Values(wordings[i]))
		for len(ws) > 0 {
			w, n := ws[0], 1
			for n < len(ws) && ws[n] == w {
				n++
			}
			ws = ws[n:]
			if place[w] >= 0 {
				v.At = append(v.At, place[w])
				v.Val = append(v.Val, float32((1+math.Log(float64(n)))*math.Log(all/df[w])))
			}
		}
		out[i] = v.unit()
	})
	return out, wordPlaces
}

// placeOf is the place of a word.
func placeOf(word string) int32 {
	h := uint64(len(word))
	for _, r := range word {
		h = mix(h ^ uint64(r)) //nolint:gosec // letters have positive numbers
	}
	return int32(h % wordPlaces) //nolint:gosec // it is below the number of places
}

// pull is how much a wording counts: one that a thousand texts have more than one of a single text, but not a thousand
// times.
func pull(texts int) float64 { return 1 + math.Log(float64(texts)) }

// frequencies count how many wordings have each word, by what they count, and what all of them count together.
func frequencies(wordings [][]int32, texts []int, words *Words) ([]float64, float64) {
	df, seen, all := make([]float64, words.Len()), make([]int, words.Len()), 0.0
	for i, ws := range wordings {
		n := pull(texts[i])
		all += n
		for _, w := range ws {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				df[w] += n
			}
		}
	}
	return df, all
}

// counts counts the words of a text.
func counts(words []int32) map[int32]int {
	out := make(map[int32]int, len(words))
	for _, w := range words {
		if w != Blank {
			out[w]++
		}
	}
	return out
}

// telling tells whether a word can say what a text is about. Latin words of one or two letters rarely do.
func telling(w string) bool {
	return utf8.RuneCountInString(w) > 2 || len(w) > utf8.RuneCountInString(w)
}

// TellingWords are up to most words for each group of wordings, those that its texts have and the others do not.
func TellingWords(wordings [][]int32, texts, of []int, groups, most int, words *Words) [][]string {
	df, all := frequencies(wordings, texts, words)
	in, size := make([]map[int32]float64, groups), make([]float64, groups)
	for g := range in {
		in[g] = map[int32]float64{}
	}
	seen := make([]int, words.Len())
	for i, ws := range wordings {
		if of[i] < 0 {
			continue
		}
		n := pull(texts[i])
		size[of[i]] += n
		for _, w := range ws {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				in[of[i]][w] += n
			}
		}
	}
	out := make([][]string, groups)
	for g := range out {
		for _, w := range best(in[g], df, size[g], all, most, words) {
			out[g] = append(out[g], w.Text)
		}
	}
	return out
}

// Word is a word that tells a group from the others, with the weight of the texts that have it, here and in all.
type Word struct {
	Text    string
	In, All float64
}

// Telling are the words that tell some leaves of a forest from the others, counted in texts. df is in how many texts
// each word is, and all how many texts there are.
func (f *Forest) Telling(leaves []int, df []int, all, most int) []Word {
	in, size, seen := map[int32]float64{}, 0.0, make([]int, f.Words.Len())
	for i, l := range leaves {
		n := float64(f.Leaves[l].Texts)
		size += n
		for _, w := range f.Leaves[l].Words {
			if w != Blank && seen[w] != i+1 {
				seen[w] = i + 1
				in[w] += n
			}
		}
	}
	everywhere := make([]float64, len(df))
	for w, n := range df {
		everywhere[w] = float64(n)
	}
	return best(in, everywhere, size, float64(all), most, f.Words)
}

// best are the words with the highest share in a group, set against their share in all wordings.
func best(in map[int32]float64, df []float64, size, all float64, most int, words *Words) []Word {
	type scored struct {
		Word
		score float64
	}
	var ws []scored
	for w, n := range in {
		if n < min(size, 2) || !telling(words.Word(w)) {
			continue
		}
		here, there := n/size, df[w]/all
		ws = append(ws, scored{Word{words.Word(w), n, df[w]}, here * (math.Log(here/there) + 0.1*math.Log(1/there))})
	}
	slices.SortFunc(ws, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.Text, b.Text))
	})
	out := make([]Word, 0, most)
	for _, w := range ws[:min(len(ws), most)] {
		out = append(out, w.Word)
	}
	return out
}
