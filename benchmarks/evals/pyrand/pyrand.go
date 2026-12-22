// Package pyrand is CPython's random.Random over the kit's MT19937: seeds from integers and strings, random(),
// getrandbits, randrange, randint, choice, shuffle and sample, drawing exactly what Python draws, so a seeded
// evaluation in Go picks the same documents, names and resamples as the Python reference.
package pyrand

import (
	"crypto/sha512"
	"math"
	"math/big"
	"math/bits"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
)

// Rand is one generator.
type Rand struct {
	mt *textutil.MT19937
}

// New seeds a generator as random.Random(n) does for a non-negative integer.
func New(n uint64) *Rand {
	return &Rand{mt: textutil.NewMT19937(n)}
}

// NewString seeds a generator as random.Random(s) does for a string (seed version 2).
func NewString(s string) *Rand {
	b := []byte(s)
	h := sha512.Sum512(b)
	n := new(big.Int).SetBytes(append(append([]byte{}, b...), h[:]...))
	return &Rand{mt: textutil.NewMT19937Key(words(n))}
}

// words splits a non-negative integer into 32-bit words, lowest first.
func words(n *big.Int) []uint32 {
	var out []uint32
	mask := big.NewInt(0xffffffff)
	x := new(big.Int).Set(n)
	for x.Sign() > 0 {
		out = append(out, uint32(new(big.Int).And(x, mask).Uint64()))
		x.Rsh(x, 32)
	}
	return out
}

// Random is random(): a float in [0, 1) with 53 random bits.
func (r *Rand) Random() float64 {
	a := r.mt.Uint32() >> 5
	b := r.mt.Uint32() >> 6
	return (float64(a)*67108864.0 + float64(b)) * (1.0 / 9007199254740992.0)
}

// GetRandBits is getrandbits(k) for k up to 64.
func (r *Rand) GetRandBits(k int) uint64 {
	if k <= 32 {
		return uint64(r.mt.Uint32() >> (32 - k))
	}
	lo := uint64(r.mt.Uint32())
	hi := uint64(r.mt.Uint32() >> (64 - k))
	return hi<<32 | lo
}

// below is _randbelow(n): a uniform integer in [0, n) by rejection. It panics where Python raises, on an empty range.
func (r *Rand) below(n int) int {
	if n <= 0 {
		panic("pyrand: a draw from an empty range")
	}
	k := bits.Len64(uint64(n))
	x := r.GetRandBits(k)
	for x >= uint64(n) {
		x = r.GetRandBits(k)
	}
	return int(x)
}

// Below is _randbelow(n), for n > 0.
func (r *Rand) Below(n int) int {
	return r.below(n)
}

// RandRange is randrange(start, stop).
func (r *Rand) RandRange(start, stop int) int {
	return start + r.below(stop-start)
}

// RandInt is randint(a, b), both ends included.
func (r *Rand) RandInt(a, b int) int {
	return r.RandRange(a, b+1)
}

// Choice is choice(seq).
func Choice[T any](r *Rand, seq []T) T {
	return seq[r.below(len(seq))]
}

// Shuffle is shuffle(x), in place.
func Shuffle[T any](r *Rand, x []T) {
	for i := len(x) - 1; i > 0; i-- {
		j := r.below(i + 1)
		x[i], x[j] = x[j], x[i]
	}
}

// Sample is sample(population, k) as CPython 3.11 and later draw it. It panics where Python raises, on a k below zero
// or above the size of the population.
func Sample[T any](r *Rand, pop []T, k int) []T {
	n := len(pop)
	if k < 0 || k > n {
		panic("pyrand: a sample larger than the population, or negative")
	}
	out := make([]T, k)
	setsize := 21
	if k > 5 {
		setsize += int(math.Pow(4, math.Ceil(math.Log(float64(k*3))/math.Log(4))))
	}
	if n <= setsize {
		pool := append([]T{}, pop...)
		for i := range k {
			j := r.below(n - i)
			out[i] = pool[j]
			pool[j] = pool[n-i-1]
		}
		return out
	}
	selected := map[int]bool{}
	for i := range k {
		j := r.below(n)
		for selected[j] {
			j = r.below(n)
		}
		selected[j] = true
		out[i] = pop[j]
	}
	return out
}
