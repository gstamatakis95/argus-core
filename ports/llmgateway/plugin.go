// Out-of-process providers. A plug-in is any server, in any language, that serves argus.llmgateway.v1.ProviderService
// (gRPC, gRPC-Web or Connect JSON). Plugin wraps its client so the router treats it like a provider in the binary.

package llmgateway

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Plugin is a provider served by another process.
type Plugin struct {
	client llmgatewayv1connect.ProviderServiceClient
	info   *gatewayv1.ProviderInfo
}

// DialPlugin connects to a plug-in at baseURL and asks what it offers. Without a client it uses one that follows no
// redirect.
func DialPlugin(ctx context.Context, httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) (
	*Plugin, error) {
	if httpClient == nil {
		httpClient = telemetry.Client("model-plugin", &http.Client{CheckRedirect: stay})
	}
	c := llmgatewayv1connect.NewProviderServiceClient(httpClient, baseURL, opts...)
	info, err := c.Describe(ctx, connect.NewRequest(&gatewayv1.DescribeRequest{}))
	if err != nil {
		return nil, err
	}
	return &Plugin{client: c, info: info.Msg}, nil
}

// Info describes the plug-in as it described itself.
func (p *Plugin) Info() *gatewayv1.ProviderInfo { return p.info }

// Offers tells whether the plug-in said it serves a capability.
func (p *Plugin) Offers(c gatewayv1.Capability) bool {
	return slices.Contains(p.info.GetCapabilities(), c)
}

// errNotOffered is returned for a capability the plug-in did not declare.
var errNotOffered = errors.New("llm: the plug-in does not offer this capability")

// Generate forwards a chat request.
func (p *Plugin) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) {
		return nil, errNotOffered
	}
	r, err := p.client.Generate(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Stream forwards a chat request as a stream. A plug-in that does not implement Stream answers once, through
// Generate, as a single done event.
func (p *Plugin) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_GENERATE) {
		return errNotOffered
	}
	st, err := p.client.Stream(ctx, connect.NewRequest(req))
	if err != nil {
		return transientIf(err)
	}
	defer func() { _ = st.Close() }()
	sent := false
	for st.Receive() {
		sent = true
		if err := emit(st.Msg()); err != nil {
			return err
		}
	}
	err = st.Err()
	if !sent && connect.CodeOf(err) == connect.CodeUnimplemented {
		r, gerr := p.Generate(ctx, req)
		if gerr != nil {
			return gerr
		}
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	return broken(err)
}

// broken is the error of a stream with the usage the plug-in sent with it, as an argus.llmgateway.v1.Usage detail.
func broken(err error) error {
	var coded *connect.Error
	if !errors.As(err, &coded) {
		return err
	}
	for _, d := range coded.Details() {
		if v, bad := d.Value(); bad == nil {
			if u, ok := v.(*gatewayv1.Usage); ok {
				return &BrokenStream{Err: transientIf(err), Usage: u}
			}
		}
	}
	return transientIf(err)
}

// Embed forwards an embedding request.
func (p *Plugin) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_EMBED) {
		return nil, errNotOffered
	}
	r, err := p.client.Embed(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Decide forwards a decision request.
func (p *Plugin) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	if !p.Offers(gatewayv1.Capability_CAPABILITY_DECIDE) {
		return nil, errNotOffered
	}
	r, err := p.client.Decide(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// transientIf marks unavailable and rate-limited plug-in errors as transient.
func transientIf(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeResourceExhausted:
		return &Transient{Err: err, Limited: true}
	case connect.CodeUnavailable:
		return &Transient{Err: err}
	case connect.CodeDeadlineExceeded:
		return &Transient{Err: err, Lost: true}
	}
	return err
}
