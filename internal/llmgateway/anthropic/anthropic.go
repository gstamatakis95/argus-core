// Package anthropic is the provider adapter for the Anthropic Messages API: system prompt with prompt caching,
// messages, tools, structured output (output_config.format), effort (output_config.effort), a thinking budget,
// server-sent event streaming, usage with cache tokens, cost from the price table, and the server-side refusal
// fallback on the models the Python backend enables it for. It decides through structured generate.
package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Name is the provider's name in routes.
const Name = "anthropic"

// fallbackBeta is the beta that turns on the server-side refusal fallback.
const fallbackBeta = "server-side-fallback-2026-07-01"

// fallbackModels are the models a refusal is re-run for on a fallback model inside the same request.
var fallbackModels = []string{"claude-opus-5-5", "claude-fable-5-2"}

// Config is the adapter's settings.
type Config struct {
	BaseURL   string
	APIKey    string
	AuthToken string
	Version   string
	Headers   map[string]string
	Models    adapter.ModelMap
	Prices    adapter.Prices
	Fallbacks bool
	Client    *http.Client
}

// ConfigFromEnv reads the settings: ARGUS_ANTHROPIC_API_KEY (else ANTHROPIC_API_KEY), ARGUS_ANTHROPIC_AUTH_TOKEN
// (else ANTHROPIC_AUTH_TOKEN), ARGUS_ANTHROPIC_BASE_URL (else ARGUS_LLM_BASE_URL, else ANTHROPIC_BASE_URL),
// ARGUS_ANTHROPIC_VERSION, ARGUS_ANTHROPIC_MODELS, ARGUS_ANTHROPIC_FALLBACKS and ARGUS_PRICES. ANTHROPIC_BASE_URL is
// often set on a machine for other tools, so without a credential it does not count.
func ConfigFromEnv() Config {
	c := Config{
		BaseURL:   config.Get("ANTHROPIC_BASE_URL", config.Get("LLM_BASE_URL", "")),
		APIKey:    adapter.Secret("ANTHROPIC_API_KEY", "ANTHROPIC_API_KEY"),
		AuthToken: adapter.Secret("ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN"),
		Version:   config.Get("ANTHROPIC_VERSION", "2023-06-01"),
		Models:    adapter.ParseModelMap(config.Get("ANTHROPIC_MODELS", "")),
		Prices:    adapter.PricesFromEnv(adapter.ClaudePrices),
		Fallbacks: config.Bool("ANTHROPIC_FALLBACKS", true),
	}
	if c.BaseURL == "" && (c.APIKey != "" || c.AuthToken != "") {
		c.BaseURL = os.Getenv("ANTHROPIC_BASE_URL")
	}
	return c
}

// Configured tells whether the settings name a credential or an endpoint, so the provider is worth registering.
func (c Config) Configured() bool {
	return c.APIKey != "" || c.AuthToken != "" || c.BaseURL != ""
}

// Provider calls the Messages API.
type Provider struct {
	cfg  Config
	http llmgateway.HTTP
}

// New makes the provider.
func New(cfg Config) *Provider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.anthropic.com"
	}
	if cfg.Version == "" {
		cfg.Version = "2023-06-01"
	}
	if cfg.Prices == nil {
		cfg.Prices = adapter.ClaudePrices
	}
	if cfg.Client == nil {
		cfg.Client = adapter.HTTPClient()
	}
	cfg.Models = adapter.ClaudeAliases.With(cfg.Models)
	p := &Provider{cfg: cfg}
	p.http = llmgateway.HTTP{BaseURL: strings.TrimRight(cfg.BaseURL, "/"), Client: cfg.Client, Headers: p.headers}
	return p
}

// Info describes the provider.
func (p *Provider) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: Name, Version: p.cfg.Version, Models: adapter.SortedKeys(p.cfg.Prices),
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// Price fills in the cost of a usage at the price of the model a request names.
func (p *Provider) Price(_ gatewayv1.Capability, model string, u *gatewayv1.Usage) {
	p.cfg.Prices.Cost(p.cfg.Models.Lookup(model), u, true)
}

// headers are the auth and version headers of every request, betas travel in the request context.
func (p *Provider) headers(ctx context.Context) (map[string]string, error) {
	h := map[string]string{"anthropic-version": p.cfg.Version}
	for k, v := range p.cfg.Headers {
		h[k] = v
	}
	if p.cfg.APIKey != "" {
		h["x-api-key"] = p.cfg.APIKey
	} else if p.cfg.AuthToken != "" {
		h["Authorization"] = "Bearer " + p.cfg.AuthToken
	}
	if betas, ok := ctx.Value(betaKey{}).([]string); ok && len(betas) > 0 {
		h["anthropic-beta"] = strings.Join(betas, ",")
	}
	return h, nil
}

type betaKey struct{}

// Generate answers a chat request.
func (p *Provider) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	body, betas := p.request(req, false)
	var msg message
	if err := p.http.PostJSON(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body, &msg); err != nil {
		return nil, err
	}
	return p.response(req, &msg), nil
}

// Decide picks one option through a structured generate call.
func (p *Provider) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return adapter.DecideVia(ctx, p, req)
}

// request builds the Messages API body of a chat request, and the betas it needs.
func (p *Provider) request(req *gatewayv1.GenerateRequest, stream bool) (map[string]any, []string) {
	spec := req.GetModel()
	model := p.cfg.Models.Lookup(spec.GetModel())
	opts := adapter.Options(spec, req.GetOptions())
	body := map[string]any{"model": model, "max_tokens": adapter.MaxTokens(req, 4096),
		"messages": messages(req.GetMessages())}
	if stream {
		body["stream"] = true
	}
	if req.GetSystem() != "" {
		body["system"] = []any{map[string]any{"type": "text", "text": req.GetSystem(),
			"cache_control": map[string]any{"type": "ephemeral"}}}
	}
	if len(req.GetTools()) > 0 {
		body["tools"] = tools(req.GetTools())
	}
	if oc := outputConfig(spec, req); len(oc) > 0 {
		body["output_config"] = oc
	}
	if th := thinking(spec, opts); th != nil {
		body["thinking"] = th
	}
	if t, ok := adapter.Temperature(req); ok {
		body["temperature"] = t
	}
	if len(req.GetStop()) > 0 {
		body["stop_sequences"] = req.GetStop()
	}
	for _, k := range []string{"speed", "inference_geo"} {
		if v := opts[k]; v != "" {
			body[k] = v
		}
	}
	var betas []string
	if p.fallback(model, opts) {
		body["fallbacks"] = "default"
		betas = append(betas, fallbackBeta)
	}
	if b := opts["anthropic_beta"]; b != "" {
		betas = append(betas, strings.Split(b, ",")...)
	}
	return body, betas
}

// fallback tells whether a request opts into the server-side refusal fallback: on by default for the models the
// Python backend enables it for, off with the option fallbacks=off.
func (p *Provider) fallback(model string, opts map[string]string) bool {
	if !p.cfg.Fallbacks || opts["fallbacks"] == "off" {
		return false
	}
	for _, m := range fallbackModels {
		if strings.Contains(model, m) {
			return true
		}
	}
	return false
}

// outputConfig carries the effort and the structured output format.
func outputConfig(spec *commonv1.ModelSpec, req *gatewayv1.GenerateRequest) map[string]any {
	oc := map[string]any{}
	if spec.GetEffort() != "" {
		oc["effort"] = spec.GetEffort()
	}
	if s := req.GetOutputSchema(); s != nil {
		oc["format"] = map[string]any{"type": "json_schema", "schema": s.AsMap()}
	}
	return oc
}

// thinking is the thinking setting: a fixed budget when the spec gives one (older models), adaptive when the
// options ask for it, else left to the model's default.
func thinking(spec *commonv1.ModelSpec, opts map[string]string) map[string]any {
	var out map[string]any
	switch {
	case spec.GetThinkingBudgetTokens() > 0:
		out = map[string]any{"type": "enabled", "budget_tokens": spec.GetThinkingBudgetTokens()}
	case opts["thinking"] != "":
		out = map[string]any{"type": opts["thinking"]}
	default:
		return nil
	}
	if d := opts["thinking_display"]; d != "" {
		out["display"] = d
	}
	return out
}

// messages turns the conversation into Messages API messages.
func messages(in []*gatewayv1.Message) []any {
	out := make([]any, 0, len(in))
	for _, m := range in {
		blocks := make([]any, 0, len(m.GetContent()))
		for _, part := range m.GetContent() {
			if b := block(part); b != nil {
				blocks = append(blocks, b)
			}
		}
		out = append(out, map[string]any{"role": m.GetRole(), "content": blocks})
	}
	return out
}

// block turns one content part into a content block.
func block(part *gatewayv1.ContentPart) map[string]any {
	var b map[string]any
	switch x := part.GetPart().(type) {
	case *gatewayv1.ContentPart_Text:
		b = map[string]any{"type": "text", "text": x.Text}
	case *gatewayv1.ContentPart_ToolUse:
		input := adapter.StructMap(x.ToolUse.GetInput())
		if input == nil {
			input = map[string]any{}
		}
		b = map[string]any{"type": "tool_use", "id": x.ToolUse.GetId(), "name": x.ToolUse.GetName(), "input": input}
	case *gatewayv1.ContentPart_ToolResult:
		b = map[string]any{"type": "tool_result", "tool_use_id": x.ToolResult.GetToolUseId(),
			"content": x.ToolResult.GetContent(), "is_error": x.ToolResult.GetIsError()}
	case *gatewayv1.ContentPart_ImagePng:
		b = map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png",
			"data": base64.StdEncoding.EncodeToString(x.ImagePng)}}
	default:
		return nil
	}
	if part.GetCache() {
		b["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	return b
}

// tools turns tool definitions into the API's.
func tools(in []*gatewayv1.Tool) []any {
	out := make([]any, 0, len(in))
	for _, t := range in {
		schema := adapter.StructMap(t.GetInputSchema())
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{"name": t.GetName(), "description": t.GetDescription(),
			"input_schema": schema})
	}
	return out
}

// message is the API's answer.
type message struct {
	Model      string         `json:"model"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      usage          `json:"usage"`
}

// contentBlock is one block of an answer.
type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

// usage is the API's token counts.
type usage struct {
	InputTokens              int32 `json:"input_tokens"`
	OutputTokens             int32 `json:"output_tokens"`
	CacheReadInputTokens     int32 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int32 `json:"cache_creation_input_tokens"`
}

// response turns an answer into a GenerateResponse with its cost.
func (p *Provider) response(req *gatewayv1.GenerateRequest, m *message) *gatewayv1.GenerateResponse {
	out := &gatewayv1.GenerateResponse{Model: m.Model, Provider: Name, StopReason: m.StopReason,
		Usage: &gatewayv1.Usage{InputTokens: m.Usage.InputTokens, OutputTokens: m.Usage.OutputTokens,
			CacheReadTokens: m.Usage.CacheReadInputTokens, CacheWriteTokens: m.Usage.CacheCreationInputTokens}}
	if out.Model == "" {
		out.Model = p.cfg.Models.Lookup(req.GetModel().GetModel())
	}
	p.cfg.Prices.Cost(out.GetModel(), out.Usage, true)
	for _, b := range m.Content {
		switch b.Type {
		case "text":
			out.Content = append(out.Content, adapter.TextPart(b.Text))
		case "tool_use":
			out.Content = append(out.Content, adapter.ToolUsePart(b.ID, b.Name, inputStruct(b.Input)))
		}
	}
	if req.GetOutputSchema() != nil && m.StopReason != "refusal" && m.StopReason != "max_tokens" {
		out.Structured = firstJSON(m.Content)
	}
	return out
}

// inputStruct parses a tool use's input.
func inputStruct(raw json.RawMessage) *structpb.Struct {
	return adapter.JSONStruct(raw)
}

// firstJSON parses the first text block as the structured answer. An answer that is not JSON gives nil.
func firstJSON(blocks []contentBlock) *structpb.Struct {
	for _, b := range blocks {
		if b.Type == "text" {
			return adapter.JSONStruct([]byte(b.Text))
		}
	}
	return nil
}
