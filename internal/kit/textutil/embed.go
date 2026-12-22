// The hashing embedder: character 3- and 4-grams plus tokens hashed into a fixed number of dimensions. It needs no
// model, so scores are the same everywhere; it captures lexical similarity only.

package textutil

import (
	"hash/crc32"
	"math"
	"strings"
	"sync"
)

// Embedder turns text into a unit vector.
type Embedder interface {
	Version() string
	Embed(text string) []float32
}

// HashEmbedder is the pinned hashing embedder.
type HashEmbedder struct {
	dim   int
	mu    sync.Mutex
	cache map[string][]float32
}

// NewHashEmbedder makes a hashing embedder of dim dimensions (the Python default is 1024).
func NewHashEmbedder(dim int) *HashEmbedder {
	return &HashEmbedder{dim: dim, cache: map[string][]float32{}}
}

// Version names the embedder and its size, as the Python port does.
func (h *HashEmbedder) Version() string {
	return "hash-ngram-v1-" + itoa(h.dim)
}

// Embed returns the unit vector of a text's normalised label.
func (h *HashEmbedder) Embed(text string) []float32 {
	key := NormLabel(text)
	h.mu.Lock()
	hit, ok := h.cache[key]
	h.mu.Unlock()
	if ok {
		return hit
	}
	v := make([]float32, h.dim)
	toks := strings.Fields(key)
	for _, t := range toks {
		h.add(v, "w:"+t, 2)
	}
	joined := []rune(" " + strings.Join(toks, " ") + " ")
	for _, n := range []int{3, 4} {
		for i := 0; i+n <= len(joined); i++ {
			h.add(v, "c"+itoa(n)+":"+string(joined[i:i+n]), 1)
		}
	}
	normalise(v)
	h.mu.Lock()
	h.cache[key] = v
	h.mu.Unlock()
	return v
}

// add hashes one feature into the vector with a sign taken from bit 16 of its hash.
func (h *HashEmbedder) add(v []float32, feature string, w float32) {
	x := crc32.ChecksumIEEE([]byte(feature))
	if (x>>16)&1 == 1 {
		v[int(x)%h.dim] += w
	} else {
		v[int(x)%h.dim] -= w
	}
}

// normalise scales a vector to unit length in place.
func normalise(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if n := float32(math.Sqrt(s)); n > 0 {
		for i := range v {
			v[i] /= n
		}
	}
}

// Cosine is the dot product of two unit vectors, clipped to [-1, 1].
func Cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return math.Max(-1, math.Min(1, s))
}

// itoa formats a small non-negative number.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for ; v > 0; v /= 10 {
		i--
		b[i] = byte('0' + v%10)
	}
	return string(b[i:])
}
