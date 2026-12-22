// Package httpjson is the example of a provider that speaks plain JSON over HTTP, written on the shared helper in
// about a hundred lines: POST /chat, /embed and /decide on one base URL with a bearer token. Copy it to add an
// upstream, the helper already marks 429 and 5xx answers transient with their Retry-After.
package httpjson

import (
	"context"
	"strings"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Provider calls a JSON-over-HTTP upstream.
type Provider struct {
	name string
	http llmgateway.HTTP
}

// New makes the provider under a name, for a base URL and an optional bearer token.
func New(name, baseURL, token string) *Provider {
	h := llmgateway.HTTP{BaseURL: strings.TrimRight(baseURL, "/"), Client: adapter.HTTPClient(),
		Headers: func(context.Context) (map[string]string, error) {
			if token == "" {
				return nil, nil
			}
			return map[string]string{"Authorization": "Bearer " + token}, nil
		}}
	return &Provider{name: name, http: h}
}

// FromEnv makes the provider from ARGUS_HTTP_LLM_URL, ARGUS_HTTP_LLM_TOKEN and ARGUS_HTTP_LLM_NAME, nil when no URL
// is set.
func FromEnv() *Provider {
	u := config.Get("HTTP_LLM_URL", "")
	if u == "" {
		return nil
	}
	return New(config.Get("HTTP_LLM_NAME", "http"), u, config.Get("HTTP_LLM_TOKEN", ""))
}

// Info describes the provider.
func (p *Provider) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: p.name,
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_EMBED, gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// wireUsage is the upstream's token counts and cost.
type wireUsage struct {
	InputTokens  int32   `json:"input_tokens"`
	OutputTokens int32   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// usage converts the upstream's usage.
func (u wireUsage) usage() *gatewayv1.Usage {
	return &gatewayv1.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CostUsd: u.CostUSD}
}

// wireMessage is one turn as the upstream reads it.
type wireMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Generate posts {model, effort, system, messages, max_tokens, schema} to /chat.
func (p *Provider) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	msgs := make([]wireMessage, 0, len(req.GetMessages()))
	for _, m := range req.GetMessages() {
		msgs = append(msgs, wireMessage{Role: m.GetRole(), Text: adapter.Text(m.GetContent())})
	}
	in := map[string]any{"model": req.GetModel().GetModel(), "effort": req.GetModel().GetEffort(),
		"system": req.GetSystem(), "messages": msgs, "max_tokens": adapter.MaxTokens(req, 0),
		"schema": adapter.StructMap(req.GetOutputSchema())}
	var out struct {
		Text       string         `json:"text"`
		Structured map[string]any `json:"structured"`
		StopReason string         `json:"stop_reason"`
		Model      string         `json:"model"`
		Usage      wireUsage      `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/chat", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{adapter.TextPart(out.Text)}, Model: out.Model,
		StopReason: out.StopReason, Provider: p.name, Usage: out.Usage.usage()}
	if out.Structured != nil {
		resp.Structured = adapter.MapStruct(out.Structured)
	}
	return resp, nil
}

// Embed posts {model, texts, purpose} to /embed.
func (p *Provider) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "texts": req.GetTexts(), "purpose": req.GetPurpose()}
	var out struct {
		Vectors [][]float32 `json:"vectors"`
		Model   string      `json:"model"`
		Usage   wireUsage   `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/embed", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.EmbedResponse{Model: out.Model, Provider: p.name, Usage: out.Usage.usage()}
	for _, v := range out.Vectors {
		resp.Vectors = append(resp.Vectors, &gatewayv1.Vector{Values: v})
	}
	return resp, nil
}

// Decide posts {model, question, options, options_help, input} to /decide.
func (p *Provider) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "question": req.GetQuestion(),
		"options": req.GetOptions(), "options_help": req.GetOptionsHelp(), "input": req.GetInput()}
	var out struct {
		Choice    string             `json:"choice"`
		Scores    map[string]float64 `json:"scores"`
		Rationale string             `json:"rationale"`
		Usage     wireUsage          `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/decide", in, &out); err != nil {
		return nil, err
	}
	return &gatewayv1.DecideResponse{Choice: out.Choice, Scores: out.Scores, Rationale: out.Rationale,
		Provider: p.name, Usage: out.Usage.usage()}, nil
}
