// Finding the texts that may be alike without comparing every pair. Each text gets a short signature (MinHash) of its
// pieces, runs of a few words. Texts whose signatures agree in a part go into one neighbourhood, and only texts of one
// neighbourhood are compared.

package grouping

import (
	"runtime"
	"slices"
	"sync"
)

const (
	bands = 32 // parts of a signature
	rows  = 2  // values in a part
)

// signature is the MinHash of a text. The share of equal values estimates the share of pieces two texts have in common.
type signature [bands * rows]uint32

// mix scrambles a number so that every bit of it matters (the finaliser of SplitMix64).
func mix(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

// piecesOf are the runs of n words of a text, as sorted numbers without repeats. A shorter text is one piece.
func piecesOf(words []int32, n int) []uint64 {
	if len(words) == 0 {
		return nil
	}
	n = min(n, len(words))
	out := make([]uint64, 0, len(words)-n+1)
	for i := 0; i+n <= len(words); i++ {
		h := uint64(n)
		for _, w := range words[i : i+n] {
			h = mix(h ^ uint64(uint32(w))) //nolint:gosec // numbers of words are not negative
		}
		out = append(out, h)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sign makes the signature of a text from its pieces.
func sign(pieces []uint64) signature {
	var s signature
	for i := range s {
		s[i] = ^uint32(0)
	}
	for _, p := range pieces {
		a, b := mix(p), mix(p^0x9e3779b97f4a7c15)|1
		for i := range s {
			s[i] = min(s[i], uint32(a>>32)) //nolint:gosec // the upper half fits
			a += b
		}
	}
	return s
}

// agree is the share of equal values of two signatures.
func agree(a, b *signature) float64 {
	n := 0
	for i := range a {
		if a[i] == b[i] {
			n++
		}
	}
	return float64(n) / float64(len(a))
}

// sets joins things into sets.
type sets []int

// newSets starts with every thing on its own.
func newSets(n int) sets {
	s := make(sets, n)
	for i := range s {
		s[i] = i
	}
	return s
}

// of is the thing that stands for the set of another.
func (s sets) of(i int) int {
	for s[i] != i {
		s[i] = s[s[i]]
		i = s[i]
	}
	return i
}

// join makes one set of two. The earliest thing stands for it.
func (s sets) join(a, b int) {
	a, b = s.of(a), s.of(b)
	s[max(a, b)] = min(a, b)
}

// neighbourhoods puts texts with a part of their signatures in common together, the earliest text first.
func neighbourhoods(sigs []signature) [][]int {
	s := newSets(len(sigs))
	for b := range bands {
		first := map[[rows]uint32]int{}
		for i := range sigs {
			k := [rows]uint32(sigs[i][b*rows:])
			if j, ok := first[k]; ok {
				s.join(i, j)
			} else {
				first[k] = i
			}
		}
	}
	return s.groups()
}

// groups lists the sets, ordered by their earliest thing.
func (s sets) groups() [][]int {
	var out [][]int
	at := map[int]int{}
	for i := range s {
		r := s.of(i)
		g, ok := at[r]
		if !ok {
			g = len(out)
			at[r], out = g, append(out, nil)
		}
		out[g] = append(out[g], i)
	}
	return out
}

// each runs a piece of work for 0 to n-1 on all processors.
func each(n int, do func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}
