// Package llmgateway is the LLM Gateway: the argus.llmgateway.v1.LLMGatewayService handler that every other domain
// calls, on top of the port's service (ports/llm) with its routes, hooks, retries and fallback. It registers the
// typed provider adapters the settings configure (anthropic, openai-compatible, the offline hash embedder,
// the generic JSON-over- HTTP example) and any out-of-process plug-ins, keeps the spend ledger, and helps write
// plug-ins in Go (providerServer). Every call's model settings are resolved with llmgateway.Resolve: built-in
// defaults per step, then the deployment's, the tenant's and the request's.
package llmgateway

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Handler serves LLMGatewayService.
type Handler struct {
	Gateway *port.Gateway
	Ledger  Ledger
	Limiter *Limiter
	Cap     float64
}

var _ llmgatewayv1connect.LLMGatewayServiceHandler = (*Handler)(nil)

// Generate answers a chat request.
func (h *Handler) Generate(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest]) (
	*connect.Response[gatewayv1.GenerateResponse], error) {
	req := proto.Clone(r.Msg).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Generate(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Stream answers a chat request as a stream of events.
func (h *Handler) Stream(ctx context.Context, r *connect.Request[gatewayv1.GenerateRequest],
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	req := proto.Clone(r.Msg).(*gatewayv1.GenerateRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	return codeOf(h.Gateway.Stream(ctx, req, st.Send))
}

// Embed turns texts into vectors.
func (h *Handler) Embed(ctx context.Context, r *connect.Request[gatewayv1.EmbedRequest]) (
	*connect.Response[gatewayv1.EmbedResponse], error) {
	req := proto.Clone(r.Msg).(*gatewayv1.EmbedRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Embed(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Decide picks one of a closed set of options.
func (h *Handler) Decide(ctx context.Context, r *connect.Request[gatewayv1.DecideRequest]) (
	*connect.Response[gatewayv1.DecideResponse], error) {
	if len(r.Msg.GetOptions()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("decide needs at least one option"))
	}
	req := proto.Clone(r.Msg).(*gatewayv1.DecideRequest)
	ctx, req.Context = withScope(ctx, req.GetContext())
	out, err := h.Gateway.Decide(ctx, req)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// Providers lists the registered providers and the static routes.
func (h *Handler) Providers(context.Context, *connect.Request[gatewayv1.ProvidersRequest]) (
	*connect.Response[gatewayv1.ProvidersResponse], error) {
	return connect.NewResponse(h.Gateway.Providers()), nil
}

// Spend reports the spend of a run, or of the caller's scope when no run is named.
func (h *Handler) Spend(ctx context.Context, r *connect.Request[gatewayv1.SpendRequest]) (
	*connect.Response[gatewayv1.SpendResponse], error) {
	ctx, _ = withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	if h.Ledger == nil {
		return connect.NewResponse(&gatewayv1.SpendResponse{CapUsd: h.Cap}), nil
	}
	out, err := h.Ledger.Spend(ctx, r.Msg.GetRunId())
	if err != nil {
		return nil, codeOf(err)
	}
	out.CapUsd = h.Cap
	return connect.NewResponse(out), nil
}

// withScope puts the call's scope on both the context and the call context: the context's scope (set by the
// interceptor) wins, else the request's.
func withScope(ctx context.Context, cc *gatewayv1.CallContext) (context.Context, *gatewayv1.CallContext) {
	s := scopeOf(ctx, cc)
	if cc == nil {
		cc = &gatewayv1.CallContext{}
	}
	cc.Scope = &commonv1.Scope{Tenant: s.Tenant, Namespace: s.Namespace}
	return scope.With(ctx, s), cc
}

// codeOf gives an error its Connect code: no provider is unavailable, a budget cap and a rate limit are
// resource exhausted, and a transient upstream error is unavailable.
func codeOf(err error) error {
	var ce *connect.Error
	var tr *port.Transient
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, port.ErrNoProvider):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, port.ErrBudget), errors.Is(err, port.ErrLimited):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.As(err, &tr):
		return connect.NewError(connect.CodeUnavailable, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeUnknown, err)
}
