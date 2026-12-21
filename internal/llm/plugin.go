// Writing out-of-process plug-ins in Go: ProviderServer serves any provider value (the same capability interfaces
// the typed adapters implement) as argus.llm.v1.ProviderService, so a plug-in is its provider plus ServeProvider.

package llm

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1/llmv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	port "github.com/gstamatakis95/argus-core/ports/llm"
)

// ProviderServer serves one provider as ProviderService.
type ProviderServer struct {
	Provider port.Provider
}

var _ llmv1connect.ProviderServiceHandler = ProviderServer{}

// errNotServed is returned for a capability the provider does not implement.
var errNotServed = connect.NewError(connect.CodeUnimplemented, errors.New("the provider does not offer this"))

// Describe says what the provider is and which capabilities it serves.
func (s ProviderServer) Describe(context.Context, *connect.Request[llmv1.DescribeRequest]) (
	*connect.Response[llmv1.ProviderInfo], error) {
	info := s.Provider.Info()
	out := &llmv1.ProviderInfo{Name: info.GetName(), Models: info.GetModels(), Version: info.GetVersion()}
	for _, c := range []llmv1.Capability{llmv1.Capability_CAPABILITY_GENERATE, llmv1.Capability_CAPABILITY_EMBED,
		llmv1.Capability_CAPABILITY_DECIDE} {
		if port.Supports(s.Provider, c) {
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	return connect.NewResponse(out), nil
}

// Generate answers a chat request.
func (s ProviderServer) Generate(ctx context.Context, r *connect.Request[llmv1.GenerateRequest]) (
	*connect.Response[llmv1.GenerateResponse], error) {
	g, ok := s.Provider.(port.Generator)
	if !ok {
		return nil, errNotServed
	}
	out, err := g.Generate(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Stream answers a chat request as events; a provider that cannot stream answers once.
func (s ProviderServer) Stream(ctx context.Context, r *connect.Request[llmv1.GenerateRequest],
	st *connect.ServerStream[llmv1.StreamEvent]) error {
	if sp, ok := s.Provider.(port.Streamer); ok {
		return codeOf(sp.Stream(ctx, r.Msg, st.Send))
	}
	g, ok := s.Provider.(port.Generator)
	if !ok {
		return errNotServed
	}
	out, err := g.Generate(ctx, r.Msg)
	if err != nil {
		return codeOf(err)
	}
	return st.Send(&llmv1.StreamEvent{Event: &llmv1.StreamEvent_Done{Done: out}})
}

// Embed turns texts into vectors.
func (s ProviderServer) Embed(ctx context.Context, r *connect.Request[llmv1.EmbedRequest]) (
	*connect.Response[llmv1.EmbedResponse], error) {
	e, ok := s.Provider.(port.Embedder)
	if !ok {
		return nil, errNotServed
	}
	out, err := e.Embed(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Decide picks one of a closed set of options.
func (s ProviderServer) Decide(ctx context.Context, r *connect.Request[llmv1.DecideRequest]) (
	*connect.Response[llmv1.DecideResponse], error) {
	d, ok := s.Provider.(port.Decider)
	if !ok {
		return nil, errNotServed
	}
	out, err := d.Decide(ctx, r.Msg)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// ProviderHandler returns the path and HTTP handler that serve a provider as ProviderService.
func ProviderHandler(p port.Provider, opts ...connect.HandlerOption) (string, http.Handler) {
	return llmv1connect.NewProviderServiceHandler(ProviderServer{Provider: p}, opts...)
}

// ServeProvider serves a provider as a plug-in on addr (gRPC, gRPC-Web and Connect, HTTP/1.1 and cleartext HTTP/2)
// until ctx ends.
func ServeProvider(ctx context.Context, addr string, p port.Provider) error {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) { return ProviderHandler(p, opts...) })
	return srv.Serve(ctx, addr)
}
