// Finding the wordings that may be alike without comparing every pair. Each gets a short signature (MinHash) of its
// pieces, runs of a few words. Only wordings whose signatures agree in a part are looked at.

package grouping

import (
	"cmp"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
)

const (
	bands  = 16 // the parts of a signature that wordings are looked up by
	rows   = 2  // values in a part
	values = 64 // of a signature
)

// signature is the MinHash of a text. The share of equal values estimates the share of pieces two texts have in common.
type signature [values]uint32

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

// shareOf is the share of the pieces of two wordings that both have.
func shareOf(a, b []uint64) float64 {
	both := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch cmp.Compare(a[i], b[j]) {
		case -1:
			i++
		case 1:
			j++
		default:
			both++
			i++
			j++
		}
	}
	return float64(both) / float64(max(1, len(a)+len(b)-both))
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

// chunk is how many small pieces of work a processor takes at a time.
const chunk = 32

// each runs a piece of work for 0 to n-1 on all processors.
func each(n int, do func(i int)) {
	var wg sync.WaitGroup
	var next atomic.Int64
	size := 1
	if n > 100*chunk {
		size = chunk
	}
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for {
				end := int(next.Add(int64(size)))
				for i := end - size; i < min(end, n); i++ {
					do(i)
				}
				if end >= n {
					return
				}
			}
		})
	}
	wg.Wait()
}

const (
	looked  = 64   // the newest families of one band that are looked at
	related = 16   // the families that one is related to at most
	little  = 0.08 // the least share in common that makes two families related
)

// lookup finds the families whose first wording may be like another one.
type lookup struct {
	sigs []signature
	last map[uint64]int32 // the newest family with a part of a signature
	prev [][bands]int32   // the one before it, for each part, -1 for none
}

// newLookup starts empty.
func newLookup() *lookup { return &lookup{last: map[uint64]int32{}} }

// partOf is a part of a signature as a key.
func partOf(s *signature, band int) uint64 {
	h := uint64(band)
	for _, v := range s[band*rows : (band+1)*rows] {
		h = mix(h<<32 ^ h>>32 ^ uint64(v))
	}
	return h
}

// add takes in the first wording of the next family.
func (l *lookup) add(s signature) {
	at := int32(len(l.sigs)) //nolint:gosec // few
	var before [bands]int32
	for b := range bands {
		k := partOf(&s, b)
		was, ok := l.last[k]
		if !ok {
			was = -1
		}
		before[b], l.last[k] = was, at
	}
	l.sigs, l.prev = append(l.sigs, s), append(l.prev, before)
}

// likeness is a family and the share it has in common.
type likeness struct {
	family int
	share  float64
}

// like finds the families that have something in common with a wording, the most alike first, and of equal ones the
// oldest.
func (l *lookup) like(s *signature) []likeness {
	seen := map[int32]bool{}
	var out []likeness
	for b := range bands {
		at, ok := l.last[partOf(s, b)]
		for n := 0; ok && at >= 0 && n < looked; n++ {
			if !seen[at] {
				seen[at] = true
				if v := agree(&l.sigs[at], s); v >= little {
					out = append(out, likeness{int(at), v})
				}
			}
			at = l.prev[at][b]
		}
	}
	slices.SortFunc(out, func(a, b likeness) int {
		return cmp.Or(cmp.Compare(b.share, a.share), cmp.Compare(a.family, b.family))
	})
	return out[:min(len(out), related)]
}
