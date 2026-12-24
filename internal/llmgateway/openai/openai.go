// Package openai is the provider adapter for any server that speaks the OpenAI chat completions and embeddings
// API: messages, tools (function calling), structured output (response_format json_schema), reasoning effort,
// streaming with usage, and embeddings. Base URL, key and model ids come from settings, so the same adapter serves
// hosted APIs, gateways and local servers. It decides through structured generate.
package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Name is the provider's default name in routes.
const Name = "openai"

// Config is the adapter's settings.
type Config struct {
	Name           string
	BaseURL        string
	APIKey         string
	Models         adapter.ModelMap
	EmbedModel     string
	MaxTokensField string
	SendEffort     bool
	Prices         adapter.Prices
	Client         *http.Client
}

// ConfigFromEnv reads ARGUS_OPENAI_BASE_URL (else OPENAI_BASE_URL), ARGUS_OPENAI_API_KEY (else OPENAI_API_KEY),
// ARGUS_OPENAI_MODELS, ARGUS_OPENAI_EMBED_MODEL, ARGUS_OPENAI_MAX_TOKENS_FIELD, ARGUS_OPENAI_SEND_EFFORT and
// ARGUS_PRICES.
func ConfigFromEnv() Config {
	return Config{
		Name:           Name,
		BaseURL:        adapter.Secret("OPENAI_BASE_URL", "OPENAI_BASE_URL"),
		APIKey:         adapter.Secret("OPENAI_API_KEY", "OPENAI_API_KEY"),
		Models:         adapter.ParseModelMap(config.Get("OPENAI_MODELS", "")),
		EmbedModel:     config.Get("OPENAI_EMBED_MODEL", "text-embedding-3-small"),
		MaxTokensField: config.Get("OPENAI_MAX_TOKENS_FIELD", "max_tokens"),
		SendEffort:     config.Bool("OPENAI_SEND_EFFORT", true),
		Prices:         adapter.PricesFromEnv(nil),
	}
}

// Configured tells whether the settings name a server or a key.
func (c Config) Configured() bool {
	return c.BaseURL != "" || c.APIKey != ""
}

// Provider calls an OpenAI-compatible server.
type Provider struct {
	cfg  Config
	http llmgateway.HTTP
}

// New makes the provider.
func New(cfg Config) *Provider {
	if cfg.Name == "" {
		cfg.Name = Name
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	if cfg.MaxTokensField == "" {
		cfg.MaxTokensField = "max_tokens"
	}
	if cfg.EmbedModel == "" {
		cfg.EmbedModel = "text-embedding-3-small"
	}
	if cfg.Client == nil {
		cfg.Client = adapter.HTTPClient()
	}
	p := &Provider{cfg: cfg}
	p.http = llmgateway.HTTP{BaseURL: strings.TrimRight(cfg.BaseURL, "/"), Client: cfg.Client, Headers: p.headers}
	return p
}

// Info describes the provider.
func (p *Provider) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: p.cfg.Name, Models: adapter.SortedKeys(p.cfg.Models),
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_EMBED,
			gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// Price fills in the cost of a usage at the price of the model a request names.
func (p *Provider) Price(c gatewayv1.Capability, model string, u *gatewayv1.Usage) {
	id := p.cfg.Models.Lookup(model)
	if c == gatewayv1.Capability_CAPABILITY_EMBED {
		id = adapter.EmbedModel(model, p.cfg.EmbedModel, p.cfg.Models)
	}
	p.cfg.Prices.Cost(id, u, false)
}

// headers carry the key.
func (p *Provider) headers(context.Context) (map[string]string, error) {
	if p.cfg.APIKey == "" {
		return nil, nil
	}
	return map[string]string{"Authorization": "Bearer " + p.cfg.APIKey}, nil
}

// Generate answers a chat request.
func (p *Provider) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	var out completion
	if err := p.http.PostJSON(ctx, "/chat/completions", p.request(req, false), &out); err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, &llmgateway.Transient{Err: errNoChoice}
	}
	c := out.Choices[0]
	return p.response(req, out.Model, c.Message.Content, c.Message.ToolCalls, c.FinishReason, out.Usage), nil
}

// Decide picks one option through a structured generate call.
func (p *Provider) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return adapter.DecideVia(ctx, p, req)
}

// request builds the chat completions body.
func (p *Provider) request(req *gatewayv1.GenerateRequest, stream bool) map[string]any {
	spec := req.GetModel()
	opts := adapter.Options(spec, req.GetOptions())
	body := map[string]any{"model": p.cfg.Models.Lookup(spec.GetModel()), "messages": messages(req)}
	if n := adapter.MaxTokens(req, 0); n > 0 {
		body[p.cfg.MaxTokensField] = n
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.GetTools()) > 0 {
		body["tools"] = tools(req.GetTools())
	}
	if s := req.GetOutputSchema(); s != nil {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "output", "schema": s.AsMap(), "strict": opts["strict"] != "false"}}
	}
	if p.cfg.SendEffort && spec.GetEffort() != "" && opts["reasoning_effort"] != "off" {
		body["reasoning_effort"] = spec.GetEffort()
	}
	if t, ok := adapter.Temperature(req); ok {
		body["temperature"] = t
	}
	if len(req.GetStop()) > 0 {
		body["stop"] = req.GetStop()
	}
	return body
}

// messages turns the system prompt and the conversation into chat messages, tool results become tool messages.
func messages(req *gatewayv1.GenerateRequest) []any {
	var out []any
	if req.GetSystem() != "" {
		out = append(out, map[string]any{"role": "system", "content": req.GetSystem()})
	}
	for _, m := range req.GetMessages() {
		var parts, calls []any
		for _, part := range m.GetContent() {
			switch x := part.GetPart().(type) {
			case *gatewayv1.ContentPart_Text:
				parts = append(parts, map[string]any{"type": "text", "text": x.Text})
			case *gatewayv1.ContentPart_ImagePng:
				url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(x.ImagePng)
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
			case *gatewayv1.ContentPart_ToolUse:
				calls = append(calls, toolCall(x.ToolUse))
			case *gatewayv1.ContentPart_ToolResult:
				out = append(out, map[string]any{"role": "tool", "tool_call_id": x.ToolResult.GetToolUseId(),
					"content": x.ToolResult.GetContent()})
			}
		}
		if len(parts) == 0 && len(calls) == 0 {
			continue
		}
		msg := map[string]any{"role": m.GetRole(), "content": content(parts)}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		out = append(out, msg)
	}
	return out
}

// content sends text-only content as a plain string, which every compatible server reads.
func content(parts []any) any {
	var b strings.Builder
	for _, p := range parts {
		m := p.(map[string]any)
		if m["type"] != "text" {
			return parts
		}
		b.WriteString(m["text"].(string))
	}
	return b.String()
}

// toolCall turns a tool use of an earlier turn into a tool call.
func toolCall(u *gatewayv1.ToolUse) map[string]any {
	args, _ := json.Marshal(adapter.StructMap(u.GetInput()))
	if u.GetInput() == nil {
		args = []byte("{}")
	}
	return map[string]any{"id": u.GetId(), "type": "function",
		"function": map[string]any{"name": u.GetName(), "arguments": string(args)}}
}

// tools turns tool definitions into functions.
func tools(in []*gatewayv1.Tool) []any {
	out := make([]any, 0, len(in))
	for _, t := range in {
		params := adapter.StructMap(t.GetInputSchema())
		if params == nil {
			params = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.GetName(), "description": t.GetDescription(), "parameters": params}})
	}
	return out
}

// completion is a chat completions answer.
type completion struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []wireCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
}

// wireCall is a tool call as the API sends it.
type wireCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// wireUsage is the API's token counts, cached prompt tokens are part of the prompt tokens. Cost is what the call was
// charged in dollars, which some servers (OpenRouter) add.
type wireUsage struct {
	Cost                float64 `json:"cost"`
	PromptTokens        int32   `json:"prompt_tokens"`
	CompletionTokens    int32   `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int32 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// stopReasons maps finish reasons onto the contract's stop reasons.
var stopReasons = map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use",
	"function_call": "tool_use", "content_filter": "refusal"}

// response builds a GenerateResponse.
func (p *Provider) response(req *gatewayv1.GenerateRequest, model, text string, calls []wireCall, finish string,
	u *wireUsage) *gatewayv1.GenerateResponse {
	if model == "" {
		model = p.cfg.Models.Lookup(req.GetModel().GetModel())
	}
	out := &gatewayv1.GenerateResponse{Model: model, Provider: p.cfg.Name, StopReason: finish,
		Usage: &gatewayv1.Usage{}}
	if r, ok := stopReasons[finish]; ok {
		out.StopReason = r
	}
	if u != nil {
		cached := u.PromptTokensDetails.CachedTokens
		out.Usage = &gatewayv1.Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached,
			OutputTokens: u.CompletionTokens}
	}
	p.cfg.Prices.Cost(model, out.Usage, false)
	if u != nil && u.Cost > 0 {
		out.Usage.CostUsd = u.Cost
	}
	if text != "" {
		out.Content = append(out.Content, adapter.TextPart(text))
	}
	for _, c := range calls {
		out.Content = append(out.Content, adapter.ToolUsePart(c.ID, c.Function.Name, args(c.Function.Arguments)))
	}
	if req.GetOutputSchema() != nil && out.StopReason == "end_turn" {
		out.Structured = adapter.JSONStruct([]byte(text))
	}
	return out
}

// args parses a tool call's arguments.
func args(s string) *structpb.Struct {
	if st := adapter.JSONStruct([]byte(s)); st != nil {
		return st
	}
	return &structpb.Struct{}
}
