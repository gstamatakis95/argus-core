// The embedder both layers use when nothing else is asked for. It needs no model and no network: words, character
// n-grams and word pairs hashed into a fixed number of dimensions, which ranks spelling variants and shared vocabulary
// close together.

package index

import (
	"context"
	"hash/crc32"
	"math"
	"regexp"
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Embedder turns texts into unit vectors.
type Embedder interface {
	Name() string
	Dims() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// camelRe finds where a word written in one piece starts anew.
var camelRe = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)

// HashEmbedder hashes the words of a passage into a vector.
type HashEmbedder struct {
	dims int
}

// NewHashEmbedder makes a hashing embedder of dims dimensions (256 when not positive).
func NewHashEmbedder(dims int) *HashEmbedder {
	if dims <= 0 {
		dims = 256
	}
	return &HashEmbedder{dims: dims}
}

// Name is hash-<dims>.
func (h *HashEmbedder) Name() string {
	return "hash-" + strconv.Itoa(h.dims)
}

// Dims is the vector size.
func (h *HashEmbedder) Dims() int {
	return h.dims
}

// Embed embeds every text.
func (h *HashEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = h.One(t)
	}
	return out, nil
}

// feature is one hashed feature and its weight.
type feature struct {
	f string
	w float32
}

// One embeds one text. An empty text gets the first unit vector, never the zero vector.
func (h *HashEmbedder) One(text string) []float32 {
	v := make([]float32, h.dims)
	words := textutil.Words(camelRe.ReplaceAllString(text, "$1 $2"))
	if len(words) > 400 {
		words = words[:400]
	}
	var feats []feature
	for _, w := range words {
		feats = append(feats, feature{"w:" + w, 1.0})
	}
	for _, w := range words {
		p := []rune("^" + w + "$")
		for _, n := range []int{3, 4} {
			for i := 0; i+n <= len(p); i++ {
				feats = append(feats, feature{"g:" + string(p[i:i+n]), 0.5})
			}
		}
	}
	for i := 0; i+1 < len(words); i++ {
		feats = append(feats, feature{"b:" + words[i] + " " + words[i+1], 0.7})
	}
	for _, f := range feats {
		x := crc32.ChecksumIEEE([]byte(f.f))
		if (x>>16)&1 == 1 {
			v[int(x%uint32(h.dims))] += f.w
		} else {
			v[int(x%uint32(h.dims))] -= f.w
		}
	}
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	n := float32(math.Sqrt(s))
	if n == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] = float32(math.RoundToEven(float64(v[i]/n)*1e5) / 1e5)
	}
	return v
}
