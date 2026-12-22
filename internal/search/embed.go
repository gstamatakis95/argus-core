// Text embedders for the vector half of hybrid search. The default hashes words and needs no model
// (internal/kit/index), "llm" embeds through the LLM Gateway.

package search

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/index"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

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
		return &LLMEmbedder{E: e, Models: models}, nil
	}
	return nil, fmt.Errorf("unknown embedder %q (hash, hash-<dims>, llm)", spec)
}
