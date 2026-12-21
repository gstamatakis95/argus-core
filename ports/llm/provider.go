// Package llm is the LLM port: providers, hooks and the router that every model call goes through.
//
// A provider is a typed Go value registered in code. It implements the capability interfaces it supports
// (Generator, Streamer, Embedder, Decider); an out-of-process plug-in that serves argus.llm.v1.ProviderService is
// wrapped by Plugin and works the same way. Each call passes the hook chain: BeforeRequest may change the request
// or answer it (a cache); AfterResponse sees the answer (ledger, telemetry); OnToolCall sees each tool use the
// model asks for; OnError decides whether to retry or fall back to the next provider of the route.
package llm

import (
	"context"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
)

// Provider is an upstream model service.
type Provider interface {
	Info() *llmv1.ProviderInfo
}

// Generator answers chat requests, with tools and structured output.
type Generator interface {
	Generate(ctx context.Context, req *llmv1.GenerateRequest) (*llmv1.GenerateResponse, error)
}

// Streamer answers chat requests as a stream of events; the last event carries the full response.
type Streamer interface {
	Stream(ctx context.Context, req *llmv1.GenerateRequest, emit func(*llmv1.StreamEvent) error) error
}

// Embedder turns texts into vectors.
type Embedder interface {
	Embed(ctx context.Context, req *llmv1.EmbedRequest) (*llmv1.EmbedResponse, error)
}

// Decider picks one of a closed set of options.
type Decider interface {
	Decide(ctx context.Context, req *llmv1.DecideRequest) (*llmv1.DecideResponse, error)
}

// Offerer is a provider that says itself which capabilities it serves (plug-ins do).
type Offerer interface {
	Offers(c llmv1.Capability) bool
}

// Supports tells whether a provider offers a capability.
func Supports(p Provider, c llmv1.Capability) bool {
	if o, ok := p.(Offerer); ok {
		return o.Offers(c)
	}
	switch c {
	case llmv1.Capability_CAPABILITY_GENERATE:
		_, ok := p.(Generator)
		return ok
	case llmv1.Capability_CAPABILITY_EMBED:
		_, ok := p.(Embedder)
		return ok
	case llmv1.Capability_CAPABILITY_DECIDE:
		_, ok := p.(Decider)
		return ok
	}
	return false
}
