// A port of the part of Python's difflib that reading a misspelt name needs: SequenceMatcher.ratio() over runes
// (the autojunk rule for long sequences included) and get_close_matches, so a typo is read as Python reads it.

package ask

import (
	"sort"
)

type matcher struct {
	a, b    []rune
	b2j     map[rune][]int
	popular map[rune]bool
}

// newMatcher indexes b the way SequenceMatcher(None, a, b) does.
func newMatcher(a, b string) *matcher {
	m := &matcher{a: []rune(a), b: []rune(b), b2j: map[rune][]int{}, popular: map[rune]bool{}}
	for i, r := range m.b {
		m.b2j[r] = append(m.b2j[r], i)
	}
	if n := len(m.b); n >= 200 {
		ntest := n/100 + 1
		for r, idx := range m.b2j {
			if len(idx) > ntest {
				m.popular[r] = true
				delete(m.b2j, r)
			}
		}
	}
	return m
}

// longest finds the longest matching block in a[alo:ahi] and b[blo:bhi].
func (m *matcher) longest(alo, ahi, blo, bhi int) (int, int, int) {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		next := map[int]int{}
		for _, j := range m.b2j[m.a[i]] {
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
	var blocks [][3]int
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		i, j, k := m.longest(s.alo, s.ahi, s.blo, s.bhi)
		if k == 0 {
			continue
		}
		blocks = append(blocks, [3]int{i, j, k})
		if s.alo < i && s.blo < j {
			queue = append(queue, span{s.alo, i, s.blo, j})
		}
		if i+k < s.ahi && j+k < s.bhi {
			queue = append(queue, span{i + k, s.ahi, j + k, s.bhi})
		}
	}
	sort.Slice(blocks, func(x, y int) bool { return blocks[x][0] < blocks[y][0] })
	n := 0
	for _, b := range blocks {
		n += b[2]
	}
	return n
}

// seqRatio is SequenceMatcher(None, a, b).ratio().
func seqRatio(a, b string) float64 {
	m := newMatcher(a, b)
	total := len(m.a) + len(m.b)
	if total == 0 {
		return 1
	}
	return 2 * float64(m.matches()) / float64(total)
}

// closeMatch is difflib.get_close_matches(word, options, n=1, cutoff): the option with the highest ratio at or
// above the cutoff, the greater string on a tie, false when none reaches it.
func closeMatch(word string, options []string, cutoff float64) (string, bool) {
	best, bestR, found := "", 0.0, false
	for _, x := range options {
		r := seqRatio(x, word)
		if r < cutoff {
			continue
		}
		if !found || r > bestR || (r == bestR && x > best) {
			best, bestR, found = x, r, true
		}
	}
	return best, found
}
