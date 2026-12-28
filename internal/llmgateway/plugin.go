// Writing out-of-process plug-ins in Go: providerServer serves any provider value (the same capability interfaces
// the typed adapters implement) as argus.llmgateway.v1.ProviderService, so a plug-in is its provider plus
// ServeProvider.

package llmgateway

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// providerServer serves one provider as ProviderService.
type providerServer struct {
	Provider port.Provider
}

var _ llmgatewayv1connect.ProviderServiceHandler = providerServer{}

// errNotServed is returned for a capability the provider does not implement.
var errNotServed = connect.NewError(connect.CodeUnimplemented, errors.New("the provider does not offer this"))

// Describe says what the provider is and which capabilities it serves.
func (s providerServer) Describe(context.Context, *connect.Request[gatewayv1.DescribeRequest]) (
	*connect.Response[gatewayv1.ProviderInfo], error) {
	info := s.Provider.Info()
	out := &gatewayv1.ProviderInfo{Name: info.GetName(), Models: info.GetModels(), Version: info.GetVersion()}
	for _, c := range []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
		gatewayv1.Capability_CAPABILITY_EMBED,
		gatewayv1.Capability_CAPABILITY_DECIDE} {
		if port.Supports(s.Provider, c) {
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	return connect.NewResponse(out), nil
}

// Generate answers a chat request.
func (s providerServer) Generate(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest]) (
	*connect.Response[gatewayv1.GenerateResponse], error) {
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

// Stream answers a chat request as events. A provider that cannot stream answers once.
func (s providerServer) Stream(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest],
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	if sp, ok := s.Provider.(port.Streamer); ok {
		return withUsage(sp.Stream(ctx, r.Msg, st.Send))
	}
	g, ok := s.Provider.(port.Generator)
	if !ok {
		return errNotServed
	}
	out, err := g.Generate(ctx, r.Msg)
	if err != nil {
		return codeOf(err)
	}
	return st.Send(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: out}})
}

// withUsage gives the error of a stream its code. What a broken stream has used goes with it as a detail, where Plugin
// finds it.
func withUsage(err error) error {
	out := codeOf(err)
	var broken *port.BrokenStream
	if !errors.As(err, &broken) || broken.Usage == nil {
		return out
	}
	var coded *connect.Error
	if !errors.As(out, &coded) {
		return out
	}
	if d, err := connect.NewErrorDetail(broken.Usage); err == nil {
		coded.AddDetail(d)
	}
	return coded
}

// Embed turns texts into vectors.
func (s providerServer) Embed(ctx context.Context, r *connect.Request[gatewayv1.EmbedRequest]) (
	*connect.Response[gatewayv1.EmbedResponse], error) {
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
func (s providerServer) Decide(ctx context.Context, r *connect.Request[gatewayv1.DecideRequest]) (
	*connect.Response[gatewayv1.DecideResponse], error) {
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
	return llmgatewayv1connect.NewProviderServiceHandler(providerServer{Provider: p}, opts...)
}

// ServeProvider serves a provider as a plug-in on addr (gRPC, gRPC-Web and Connect, HTTP/1.1 and cleartext HTTP/2)
// until ctx ends.
func ServeProvider(ctx context.Context, addr string, p port.Provider) error {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) { return ProviderHandler(p, opts...) })
	return srv.Serve(ctx, addr)
}
