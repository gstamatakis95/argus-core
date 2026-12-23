// Package hash is the offline embedding provider: the pinned hashing embedder of internal/kit/textutil, served as
// provider "hash" so that core embeds with no model, no network and no key. It captures lexical similarity only.
package hash

import (
	"context"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Name is the provider's name in routes.
const Name = llmgateway.HashProvider

// Provider embeds with the hashing embedder.
type Provider struct {
	emb *textutil.HashEmbedder
}

// New makes the provider with dim dimensions.
func New(dim int) *Provider {
	if dim <= 0 {
		dim = 1024
	}
	return &Provider{emb: textutil.NewHashEmbedder(dim)}
}

// FromEnv makes the provider with ARGUS_HASH_DIM dimensions (1024, the Python default).
func FromEnv() *Provider {
	return New(config.Int("HASH_DIM", 1024))
}

// Info describes the provider.
func (p *Provider) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: Name, Version: p.emb.Version(), Models: []string{p.emb.Version()},
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_EMBED}}
}

// Embed returns the unit vector of every text. It costs nothing.
func (p *Provider) Embed(_ context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{Model: p.emb.Version(), Provider: Name, Usage: &gatewayv1.Usage{}}
	for _, t := range req.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: p.emb.Embed(t)})
	}
	return out, nil
}
