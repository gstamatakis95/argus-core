// Package llmgateway is the LLM port: providers, hooks and the router that every model call goes through.
//
// A provider is a typed Go value registered in code. It implements the capability interfaces it supports
// (Generator, Streamer, Embedder, Decider). An out-of-process plug-in that serves argus.llmgateway.v1.ProviderService
// is wrapped by Plugin and works the same way. Each call passes the hook chain: BeforeRequest may change the request
// or answer it (a cache), AfterResponse sees the answer (telemetry) and AfterBrokenStream what a stream that broke off
// has used. OnToolCall sees each tool use the model asks for. AfterAttempt ends every attempt (the budget). OnError
// decides whether to retry or fall back to the next provider of the route.
package llmgateway

import (
	"context"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// Provider is an upstream model service.
type Provider interface {
	Info() *gatewayv1.ProviderInfo
}

// Generator answers chat requests, with tools and structured output.
type Generator interface {
	Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error)
}

// Streamer answers chat requests as a stream of events. The last event carries the full response. A stream that breaks
// off ends with an error instead, a *BrokenStream when the provider knows what it has used.
type Streamer interface {
	Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(*gatewayv1.StreamEvent) error) error
}

// Embedder turns texts into vectors.
type Embedder interface {
	Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error)
}

// Decider picks one of a closed set of options.
type Decider interface {
	Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error)
}

// Pricer is a provider that knows what its models cost. The gateway asks it before a call, for the most that call can
// cost, and for a stream that broke off without saying what it used.
type Pricer interface {
	// Price fills in the cost of a usage at the price of the model a request names. It leaves a cost of 0 when the
	// price is not known.
	Price(c gatewayv1.Capability, model string, u *gatewayv1.Usage)
}

// Namer is a provider that knows some models by other names than requests do. Limits count by the name it gives, so
// that two names for one model share their limit.
type Namer interface {
	// ModelID is the provider's own name for the model a request names.
	ModelID(c gatewayv1.Capability, model string) string
}

// Offerer is a provider that says itself which capabilities it serves (plug-ins do).
type Offerer interface {
	Offers(c gatewayv1.Capability) bool
}

// Supports tells whether a provider offers a capability.
func Supports(p Provider, c gatewayv1.Capability) bool {
	if o, ok := p.(Offerer); ok {
		return o.Offers(c)
	}
	switch c {
	case gatewayv1.Capability_CAPABILITY_GENERATE:
		_, ok := p.(Generator)
		return ok
	case gatewayv1.Capability_CAPABILITY_EMBED:
		_, ok := p.(Embedder)
		return ok
	case gatewayv1.Capability_CAPABILITY_DECIDE:
		_, ok := p.(Decider)
		return ok
	}
	return false
}
