// Text embedders for the vector half of hybrid search (the port of Python's search/embed.py). The default needs no
// model and no network: words, character n-grams and word pairs hashed into a fixed number of dimensions, which
// ranks spelling variants and shared vocabulary close together. "llm" embeds through the LLM domain's embed call.

package search

import (
	"context"
	"fmt"
	"hash/crc32"
	"math"
	"regexp"
	"strconv"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Embedder turns texts into unit vectors.
type Embedder interface {
	Name() string
	Dims() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

var (
	camelRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	wordRe  = regexp.MustCompile(`[a-z0-9]+`)
)

// HashEmbedder is the hashing embedder of the Python service.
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

// One embeds one text; an empty text gets the first unit vector, never the zero vector.
func (h *HashEmbedder) One(text string) []float32 {
	v := make([]float32, h.dims)
	words := wordRe.FindAllString(strings.ToLower(camelRe.ReplaceAllString(text, "$1 $2")), -1)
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

// LLMEmbedder embeds through the LLM domain, with the model the request's Models give the embed step.
type LLMEmbedder struct {
	E      llmgateway.Embedder
	Models *commonv1.Models
	dims   int
}

// Name is llm.
func (l *LLMEmbedder) Name() string {
	return "llm"
}

// Dims is the size of the last vectors returned (0 before the first call).
func (l *LLMEmbedder) Dims() int {
	return l.dims
}

// Embed asks the LLM domain.
func (l *LLMEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	resp, err := l.E.Embed(ctx, &gatewayv1.EmbedRequest{Context: &gatewayv1.CallContext{Step: "embed"},
		Model: llmgateway.Resolve(ctx, "embed", l.Models), Texts: texts})
	if err != nil {
		return nil, err
	}
	out := make([][]float32, len(resp.GetVectors()))
	for i, v := range resp.GetVectors() {
		out[i] = v.GetValues()
		l.dims = len(out[i])
	}
	return out, nil
}

// MakeEmbedder makes the embedder a spec names: hash, hash-<dims>, or llm (which falls back to hash when model
// calls are off for the embed step or no LLM is wired).
func MakeEmbedder(ctx context.Context, spec string, e llmgateway.Embedder, models *commonv1.Models) (Embedder, error) {
	switch {
	case spec == "" || spec == "hash":
		return NewHashEmbedder(256), nil
	case strings.HasPrefix(spec, "hash-"):
		n, err := strconv.Atoi(spec[5:])
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
		}
		return NewHashEmbedder(n), nil
	case spec == "llm":
		if e == nil || !kset.LLMOn(ctx, "embed") {
			return NewHashEmbedder(256), nil
		}
		return &LLMEmbedder{E: e, Models: models}, nil
	}
	return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
}

// dot is the dot product of two vectors (their cosine when both are unit vectors).
func dot(a, b []float32) float64 {
	var s float64
	for i := 0; i < len(a) && i < len(b); i++ {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
