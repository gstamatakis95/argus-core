// MT19937, seeded and read as CPython's random module does it, so that a seed gives the ids and gold sets it always
// gave.

package textutil

const (
	mtN       = 624
	mtM       = 397
	mtMatrix  = 0x9908b0df
	mtUpper   = 0x80000000
	mtLower   = 0x7fffffff
	initSeed  = 19650218
	initMult1 = 1664525
	initMult2 = 1566083941
)

// MT19937 is the Mersenne Twister generator.
type MT19937 struct {
	mt  [mtN]uint32
	idx int
}

// NewMT19937 seeds a generator as random.Random(seed) does for a non-negative integer seed.
func NewMT19937(seed uint64) *MT19937 {
	key := []uint32{uint32(seed)}
	if hi := uint32(seed >> 32); hi != 0 {
		key = append(key, hi)
	}
	g := &MT19937{}
	g.initGenrand(initSeed)
	g.initByArray(key)
	return g
}

// NewMT19937Key seeds a generator from an init_by_array key, the 32-bit words of the seed lowest first, as
// CPython does for a large integer or a string seed.
func NewMT19937Key(key []uint32) *MT19937 {
	if len(key) == 0 {
		key = []uint32{0}
	}
	g := &MT19937{}
	g.initGenrand(initSeed)
	g.initByArray(key)
	return g
}

// initGenrand fills the state from one 32-bit seed.
func (g *MT19937) initGenrand(s uint32) {
	g.mt[0] = s
	for i := 1; i < mtN; i++ {
		g.mt[i] = 1812433253*(g.mt[i-1]^(g.mt[i-1]>>30)) + uint32(i)
	}
	g.idx = mtN
}

// initByArray mixes a key into the state (init_by_array of the reference implementation).
func (g *MT19937) initByArray(key []uint32) {
	i, j := 1, 0
	for k := max(mtN, len(key)); k > 0; k-- {
		g.mt[i] = (g.mt[i] ^ ((g.mt[i-1] ^ (g.mt[i-1] >> 30)) * initMult1)) + key[j] + uint32(j)
		i, j = i+1, j+1
		if i >= mtN {
			g.mt[0], i = g.mt[mtN-1], 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k := mtN - 1; k > 0; k-- {
		g.mt[i] = (g.mt[i] ^ ((g.mt[i-1] ^ (g.mt[i-1] >> 30)) * initMult2)) - uint32(i)
		i++
		if i >= mtN {
			g.mt[0], i = g.mt[mtN-1], 1
		}
	}
	g.mt[0] = 0x80000000
}

// twist regenerates the state once all 624 words were used.
func (g *MT19937) twist() {
	for k := range mtN {
		y := (g.mt[k] & mtUpper) | (g.mt[(k+1)%mtN] & mtLower)
		v := g.mt[(k+mtM)%mtN] ^ (y >> 1)
		if y&1 != 0 {
			v ^= mtMatrix
		}
		g.mt[k] = v
	}
	g.idx = 0
}

// Uint32 is the next tempered 32-bit output.
func (g *MT19937) Uint32() uint32 {
	if g.idx >= mtN {
		g.twist()
	}
	y := g.mt[g.idx]
	g.idx++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// Bits64 is getrandbits(64): two outputs, the first one the low word.
func (g *MT19937) Bits64() uint64 {
	lo := uint64(g.Uint32())
	return uint64(g.Uint32())<<32 | lo
}
