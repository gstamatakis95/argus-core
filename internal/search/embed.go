// Text embedders for the vector half of hybrid search. The default hashes words and needs no model
// (internal/kit/index), "llm" embeds through the LLM Gateway.

package search

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// LLMEmbedder embeds through the LLM domain with one model. NewLLMEmbedder makes it.
type LLMEmbedder struct {
	e     llmgateway.Embedder
	model *commonv1.ModelSpec
	dims  atomic.Int64
}

// NewLLMEmbedder settles which model embeds: the one that the request, else the scope and the settings of the process,
// give the embed step.
func NewLLMEmbedder(ctx context.Context, e llmgateway.Embedder, models *commonv1.Models) *LLMEmbedder {
	return &LLMEmbedder{e: e, model: llmgateway.Resolve(ctx, "embed", models)}
}

// Name is llm with the provider and the model, as far as they are settled. Vectors of two models cannot be compared,
// so an index of vectors under another name is built again.
func (l *LLMEmbedder) Name() string {
	var name strings.Builder
	name.WriteString("llm")
	for _, part := range []string{l.model.GetProvider(), l.model.GetModel()} {
		if part != "" {
			name.WriteString(":" + part)
		}
	}
	return name.String()
}

// Dims is the size of the last vectors returned (0 before the first call).
func (l *LLMEmbedder) Dims() int {
	return int(l.dims.Load())
}

// Embed asks the LLM domain. It gives one vector for each text or an error.
func (l *LLMEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	resp, err := l.e.Embed(ctx, &gatewayv1.EmbedRequest{Context: &gatewayv1.CallContext{Step: "embed"},
		Model: l.model, Texts: texts})
	if err != nil {
		return nil, err
	}
	if n := len(resp.GetVectors()); n != len(texts) {
		return nil, fmt.Errorf("the model gave %d vectors for %d texts", n, len(texts))
	}
	out := make([][]float32, len(resp.GetVectors()))
	for i, v := range resp.GetVectors() {
		out[i] = v.GetValues()
		l.dims.Store(int64(len(out[i])))
	}
	return out, nil
}

// MakeEmbedder makes the embedder a spec names: hash, hash-<dims>, or llm (which falls back to hash when model
// calls are off for the embed step or no LLM is wired).
func MakeEmbedder(ctx context.Context, spec string, e llmgateway.Embedder, models *commonv1.Models) (Embedder, error) {
	switch {
	case spec == "" || spec == "hash":
		return index.NewHashEmbedder(256), nil
	case strings.HasPrefix(spec, "hash-"):
		n, err := strconv.Atoi(spec[5:])
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
		}
		return index.NewHashEmbedder(n), nil
	case spec == "llm":
		if e == nil || !kset.LLMOn(ctx, "embed") {
			return index.NewHashEmbedder(256), nil
		}
		return NewLLMEmbedder(ctx, e, models), nil
	}
	return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
}
