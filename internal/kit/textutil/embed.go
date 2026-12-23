// The hashing embedder: character 3- and 4-grams plus tokens hashed into a fixed number of dimensions. It needs no
// model, so scores are the same everywhere, it captures lexical similarity only.

package textutil

import (
	"hash/crc32"
	"math"
	"strconv"
	"strings"
)

// LabelEmbedder embeds the labels and names of an ontology. Its features are pinned, so scores that depend on them stay
// the same from one release to the next.
type LabelEmbedder struct {
	dims int
}

// NewLabelEmbedder makes an embedder of dims dimensions.
func NewLabelEmbedder(dims int) *LabelEmbedder {
	return &LabelEmbedder{dims: dims}
}

// Version names the embedder and its size.
func (h *LabelEmbedder) Version() string {
	return "hash-ngram-v1-" + strconv.Itoa(h.dims)
}

// Embed returns the unit vector of a text's normalised label.
func (h *LabelEmbedder) Embed(text string) []float32 {
	key := NormLabel(text)
	v := make([]float32, h.dims)
	toks := strings.Fields(key)
	for _, t := range toks {
		h.add(v, "w:"+t, 2)
	}
	joined := []rune(" " + strings.Join(toks, " ") + " ")
	for _, n := range []int{3, 4} {
		for i := 0; i+n <= len(joined); i++ {
			h.add(v, "c"+strconv.Itoa(n)+":"+string(joined[i:i+n]), 1)
		}
	}
	normalise(v)
	return v
}

// add hashes one feature into the vector with a sign taken from bit 16 of its hash.
func (h *LabelEmbedder) add(v []float32, feature string, w float32) {
	x := crc32.ChecksumIEEE([]byte(feature))
	if (x>>16)&1 == 1 {
		v[int(x)%h.dims] += w
	} else {
		v[int(x)%h.dims] -= w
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
