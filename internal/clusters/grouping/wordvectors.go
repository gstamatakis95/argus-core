// Vectors from words alone, for when no embedding model is set up, and the words that tell a topic from the others.

package grouping

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"unicode/utf8"
)

// WordVectors makes a vector of each wording from its words, and tells how many places the vectors have. texts says how
// many texts have each wording. A word counts for more the more often the text has it and the fewer texts do. A word of
// one text only says nothing about others and is left out.
func WordVectors(wordings [][]int32, texts []int, words *Words) ([]Vector, int) {
	df, all := frequencies(wordings, texts, words)
	place, dims := make([]int32, len(df)), int32(0)
	for w, n := range df {
		place[w] = -1
		if n > 1 && telling(words.Word(int32(w))) { //nolint:gosec // it is the number of a word
			place[w], dims = dims, dims+1
		}
	}
	out := make([]Vector, len(wordings))
	each(len(wordings), func(i int) {
		v := Vector{At: []int32{}}
		n := counts(wordings[i])
		for _, w := range slices.Sorted(maps.Keys(n)) {
			if place[w] >= 0 {
				v.At = append(v.At, place[w])
				rare := math.Log(all / df[w])
				v.Val = append(v.Val, float32((1+math.Log(float64(n[w])))*rare))
			}
		}
		out[i] = v.unit()
	})
	return out, int(dims)
}

// pull is how much a wording counts: one that a thousand texts have more than one of a single text, but not a thousand
// times.
func pull(texts int) float64 { return 1 + math.Log(float64(texts)) }

// frequencies count how many wordings have each word, by what they count, and what all of them count together.
func frequencies(wordings [][]int32, texts []int, words *Words) ([]float64, float64) {
	df, all := make([]float64, words.Len()), 0.0
	for i, ws := range wordings {
		all += pull(texts[i])
		for w := range counts(ws) {
			df[w] += pull(texts[i])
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
	for i, ws := range wordings {
		size[of[i]] += pull(texts[i])
		for w := range counts(ws) {
			in[of[i]][w] += pull(texts[i])
		}
	}
	out := make([][]string, groups)
	for g := range out {
		out[g] = best(in[g], df, size[g], all, most, words)
	}
	return out
}

// best are the words with the highest share in a group, set against their share in all wordings.
func best(in map[int32]float64, df []float64, size, all float64, most int, words *Words) []string {
	type scored struct {
		word  string
		score float64
	}
	var ws []scored
	for w, n := range in {
		if n < min(size, 2) || !telling(words.Word(w)) {
			continue
		}
		here, there := n/size, df[w]/all
		ws = append(ws, scored{words.Word(w), here * (math.Log(here/there) + 0.1*math.Log(1/there))})
	}
	slices.SortFunc(ws, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.word, b.word))
	})
	out := make([]string, 0, most)
	for _, w := range ws[:min(len(ws), most)] {
		out = append(out, w.word)
	}
	return out
}
