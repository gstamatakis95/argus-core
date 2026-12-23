// How alike two texts are spelled, over runes: twice the runes of the blocks they share, by the runes of both.

package textutil

import "maps"

// common is the longest text two texts may count before a rune is too usual to match by.
const common = 200

// matcher compares a text with one whose runes are indexed.
type matcher struct {
	a, b []rune
	at   map[rune][]int
}

// newMatcher indexes the places of every rune of b. In a long text the runes that make up more than one in a hundred
// are left out: they match everywhere and say nothing.
func newMatcher(a, b string) *matcher {
	m := &matcher{a: []rune(a), b: []rune(b), at: map[rune][]int{}}
	for i, r := range m.b {
		m.at[r] = append(m.at[r], i)
	}
	if n := len(m.b); n >= common {
		maps.DeleteFunc(m.at, func(_ rune, places []int) bool { return len(places) > n/100+1 })
	}
	return m
}

// longest finds the longest matching block in a[alo:ahi] and b[blo:bhi].
func (m *matcher) longest(alo, ahi, blo, bhi int) (int, int, int) {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		next := map[int]int{}
		for _, j := range m.at[m.a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			next[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = next
	}
	for besti > alo && bestj > blo && m.a[besti-1] == m.b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && m.a[besti+bestsize] == m.b[bestj+bestsize] {
		bestsize++
	}
	return besti, bestj, bestsize
}

// matches is the total size of the matching blocks.
func (m *matcher) matches() int {
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(m.a), 0, len(m.b)}}
	n := 0
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		i, j, k := m.longest(s.alo, s.ahi, s.blo, s.bhi)
		if k == 0 {
			continue
		}
		n += k
		if s.alo < i && s.blo < j {
			queue = append(queue, span{s.alo, i, s.blo, j})
		}
		if i+k < s.ahi && j+k < s.bhi {
			queue = append(queue, span{i + k, s.ahi, j + k, s.bhi})
		}
	}
	return n
}

// Similarity is how alike two texts are spelled, from 0 to 1.
func Similarity(a, b string) float64 {
	m := newMatcher(a, b)
	total := len(m.a) + len(m.b)
	if total == 0 {
		return 1
	}
	return 2 * float64(m.matches()) / float64(total)
}

// Closest is the option spelled most like a word, at least as alike as the cutoff says, and false when none is. Of two
// that are equally alike it is the greater one.
func Closest(word string, options []string, cutoff float64) (string, bool) {
	best, top, found := "", cutoff, false
	for _, x := range options {
		if r := Similarity(x, word); r > top || r == top && (!found || x > best) {
			best, top, found = x, r, true
		}
	}
	return best, found
}
