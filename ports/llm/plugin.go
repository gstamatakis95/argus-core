// Out-of-process providers. A plug-in is any server, in any language, that serves argus.llm.v1.ProviderService
// (gRPC, gRPC-Web or Connect JSON). Plugin wraps its client so the router treats it like a provider in the binary.

package llm

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1/llmv1connect"
)

// Plugin is a provider served by another process.
type Plugin struct {
	client llmv1connect.ProviderServiceClient
	info   *llmv1.ProviderInfo
}

// DialPlugin connects to a plug-in at baseURL and asks what it offers.
func DialPlugin(ctx context.Context, httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) (
	*Plugin, error) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := llmv1connect.NewProviderServiceClient(httpClient, baseURL, opts...)
	info, err := c.Describe(ctx, connect.NewRequest(&llmv1.DescribeRequest{}))
	if err != nil {
		return nil, err
	}
	return &Plugin{client: c, info: info.Msg}, nil
}

// Info describes the plug-in as it described itself.
func (p *Plugin) Info() *llmv1.ProviderInfo { return p.info }

// Offers tells whether the plug-in said it serves a capability.
func (p *Plugin) Offers(c llmv1.Capability) bool {
	for _, x := range p.info.GetCapabilities() {
		if x == c {
			return true
		}
	}
	return false
}

// errNotOffered is returned for a capability the plug-in did not declare.
var errNotOffered = errors.New("llm: the plug-in does not offer this capability")

// Generate forwards a chat request.
func (p *Plugin) Generate(ctx context.Context, req *llmv1.GenerateRequest) (*llmv1.GenerateResponse, error) {
	if !p.Offers(llmv1.Capability_CAPABILITY_GENERATE) {
		return nil, errNotOffered
	}
	r, err := p.client.Generate(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Embed forwards an embedding request.
func (p *Plugin) Embed(ctx context.Context, req *llmv1.EmbedRequest) (*llmv1.EmbedResponse, error) {
	if !p.Offers(llmv1.Capability_CAPABILITY_EMBED) {
		return nil, errNotOffered
	}
	r, err := p.client.Embed(ctx, connect.NewRequest(req))
	if err != nil {
		return nil, transientIf(err)
	}
	return r.Msg, nil
}

// Decide forwards a decision request.
func (p *Plugin) Decide(ctx context.Context, req *llmv1.DecideRequest) (*llmv1.DecideResponse, error) {
	if !p.Offers(llmv1.Capability_CAPABILITY_DECIDE) {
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
	case connect.CodeUnavailable, connect.CodeResourceExhausted, connect.CodeDeadlineExceeded:
		return &Transient{Err: err}
	}
	return err
}
