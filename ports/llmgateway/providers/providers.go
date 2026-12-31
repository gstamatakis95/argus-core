// Package providers has the kinds of model provider that Argus brings: Anthropic, OpenAI and every server that speaks
// as it does, OpenRouter, plain JSON over HTTP, a plug-in, and a hash of words that needs no model. Open makes a
// provider of a registration: its kind, name, address and key, its limits and the models it may use. There can be any
// number of one kind. Each is an implementation of the interfaces of ports/llmgateway, like one that a host adds.
package providers

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Kinds are the kinds of provider that can be registered.
var Kinds = []string{config.Anthropic, config.OpenAI, config.OpenRouter, config.HTTP, config.Plugin}

// Key gives the key of a provider right before a call. It is empty for an address that needs none.
type Key func(ctx context.Context) (string, error)

// Fixed is a key that is known already.
func Fixed(key string) Key { return func(context.Context) (string, error) { return key, nil } }

// Config is what a provider is made of.
type Config struct {
	*gatewayv1.ProviderInfo              // how it is registered
	Key                     Key          // none when nil
	Bearer                  bool         // sends the key of Anthropic as a bearer token, as gateways in between want it
	Client                  *http.Client // the usual one when nil
}

// key reads the key.
func (c Config) key(ctx context.Context) (string, error) {
	if c.Key == nil {
		return "", nil
	}
	return c.Key(ctx)
}

// bearer are the headers of an upstream that takes its key as a bearer token.
func (c Config) bearer(ctx context.Context) (map[string]string, error) {
	key, err := c.key(ctx)
	if err != nil || key == "" {
		return nil, err
	}
	return map[string]string{"Authorization": "Bearer " + key}, nil
}

// with returns the config for a kind of provider, with what a registration may leave out. It changes no registration.
func (c Config) with(kind, url string, can ...gatewayv1.Capability) Config {
	info := &gatewayv1.ProviderInfo{}
	if c.ProviderInfo != nil {
		info = proto.CloneOf(c.ProviderInfo)
	}
	info.Kind, info.Name = kind, cmp.Or(info.Name, kind)
	info.Url = cmp.Or(info.Url, url)
	info.Capabilities, c.ProviderInfo = can, info
	return c
}

// http is how the upstream is called.
func (c Config) http(headers func(ctx context.Context) (map[string]string, error)) llmgateway.HTTP {
	return llmgateway.HTTP{BaseURL: strings.TrimRight(c.GetUrl(), "/"), Client: c.Client, Headers: headers}
}

// What the kinds can do.
var (
	writes    = []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE, gatewayv1.Capability_CAPABILITY_DECIDE}
	writesAll = append([]gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_EMBED}, writes...)
)

// Configured makes the providers that the settings name, before the hash of words, which is always there.
func Configured(ctx context.Context, m config.Models) ([]llmgateway.Provider, error) {
	out := []llmgateway.Provider{NewHash(0)}
	for _, c := range m.Providers {
		info := proto.CloneOf(c.ProviderInfo)
		info.HasKey = c.Key != ""
		p, err := Open(ctx, Config{ProviderInfo: info, Key: Fixed(c.Key), Bearer: c.Bearer})
		if err != nil {
			return nil, fmt.Errorf("models.providers: %w", err)
		}
		out = append(out, p)
	}
	return out, nil
}

// Open checks a registration and makes its provider. Only a plug-in is asked for something: what it can do, and its
// models when none are registered for it.
func Open(ctx context.Context, c Config) (llmgateway.Provider, error) {
	if err := Check(c.ProviderInfo); err != nil {
		return nil, err
	}
	c.ProviderInfo = Known(c.ProviderInfo)
	switch c.GetKind() {
	case config.Anthropic:
		return NewAnthropic(c), nil
	case config.OpenAI:
		return NewOpenAI(c), nil
	case config.OpenRouter:
		return NewOpenRouter(c), nil
	case config.HTTP:
		return NewHTTPJSON(c), nil
	}
	p := newPlugin(c)
	if len(c.GetCapabilities()) > 0 {
		return p, nil
	}
	if err := p.Describe(ctx); err != nil {
		return nil, fmt.Errorf("%s: the plug-in does not say what it can do: %w", c.GetName(), err)
	}
	return p, Check(p.Info())
}

// newPlugin makes the provider that another process serves. It is asked over gRPC, or over Connect by a client that
// speaks no HTTP/2 without encryption.
func newPlugin(c Config) *llmgateway.Plugin {
	client, how := cmp.Or(c.Client, rpc.HTTPClient()), rpc.ClientOptions()
	if c.Client != nil && !strings.HasPrefix(c.GetUrl(), "https:") {
		how = nil
	}
	if c.Key != nil {
		own := *client
		own.Transport = signed{c, cmp.Or[http.RoundTripper](client.Transport, http.DefaultTransport)}
		client = &own
	}
	return llmgateway.NewPlugin(client, strings.TrimRight(c.GetUrl(), "/"), c.ProviderInfo, how...)
}

// signed sends the key of a plug-in with every request.
type signed struct {
	c    Config
	next http.RoundTripper
}

// RoundTrip adds the key.
func (s signed) RoundTrip(r *http.Request) (*http.Response, error) {
	h, err := s.c.bearer(r.Context())
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return s.next.RoundTrip(r)
}

// The rules of a registration.

// providerName is what a provider may be called.
var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

const (
	// mostModels is how many models one provider can have.
	mostModels = 100
	// longText is how long a name, an id, an address or a description may be.
	longText = 500
)

// Efforts are what a model can be registered with.
var Efforts = []string{"", llmgateway.NoEffort, "low", "medium", "high", "xhigh", "max"}

// Sizes are what a registered model can stand for.
var Sizes = []string{"fast", "strong", "judge"}

// Check refuses a registration that cannot work, in words for whoever wrote it.
func Check(p *gatewayv1.ProviderInfo) error {
	switch {
	case !slices.Contains(Kinds, p.GetKind()):
		return fmt.Errorf("%q is no kind of provider: use %s", p.GetKind(), strings.Join(Kinds, ", "))
	case !providerName.MatchString(p.GetName()):
		return fmt.Errorf("the name %q is not made of small letters, digits, dots and dashes, 40 at most", p.GetName())
	case p.GetName() == HashName:
		return fmt.Errorf("the name %s is taken, choose another", HashName)
	case p.GetUrl() == "" && slices.Contains([]string{config.HTTP, config.Plugin}, p.GetKind()):
		return fmt.Errorf("%s needs a url", p.GetName())
	case len(p.GetUrl()) > longText:
		return fmt.Errorf("the url of %s is too long", p.GetName())
	case p.GetRequestsPerMinute() < 0 || p.GetTokensPerMinute() < 0:
		return fmt.Errorf("a limit of %s is negative", p.GetName())
	case len(p.GetModels()) == 0 && !slices.Contains([]string{config.Anthropic, config.Plugin}, p.GetKind()):
		return fmt.Errorf("%s needs the models it may use, under models", p.GetName())
	}
	return checkModels(p)
}

// checkModels refuses a list of models that is too long, or in which one cannot work or has the name of another.
func checkModels(p *gatewayv1.ProviderInfo) error {
	if len(p.GetModels()) > mostModels {
		return fmt.Errorf("%s has more than %d models", p.GetName(), mostModels)
	}
	seen := map[string]bool{}
	for _, m := range p.GetModels() {
		called := llmgateway.NameOf(m)
		if err := checkModel(m); err != nil {
			return fmt.Errorf("%s: the model %q %w", p.GetName(), called, err)
		}
		if seen[called] {
			return fmt.Errorf("%s: two models are called %q, give one another name", p.GetName(), called)
		}
		seen[called] = true
	}
	return nil
}

// checkModel refuses a model that cannot work.
func checkModel(m *gatewayv1.Model) error {
	numbers := []float64{float64(m.GetAnswerTokens()), float64(m.GetContextTokens()), float64(m.GetTokensPerMinute()),
		float64(m.GetRequestsPerMinute()), m.GetInputUsd(), m.GetOutputUsd(), m.GetCachedUsd(), m.GetLongPromptTimes(),
		m.GetTemperature()}
	called := llmgateway.NameOf(m)
	switch {
	case m.GetId() == "":
		return errors.New("needs an id, which is what the provider calls it")
	case slices.Contains(Sizes, called):
		return errors.New("cannot be called like a size, say stands_for instead")
	case len(m.GetId()) > longText || len(m.GetName()) > longText || len(m.GetDescription()) > longText:
		return fmt.Errorf("has a text of more than %d characters", longText)
	case !slices.Contains(Efforts, m.GetEffort()):
		return fmt.Errorf("has the effort %q: use %s", m.GetEffort(), strings.Join(Efforts[1:], ", "))
	case slices.ContainsFunc(numbers, func(n float64) bool { return !(n >= 0) || math.IsInf(n, 0) }):
		return errors.New("has a number below 0")
	}
	for _, s := range m.GetStandsFor() {
		if !slices.Contains(Sizes, s) {
			return fmt.Errorf("cannot stand for %q: use %s", s, strings.Join(Sizes, ", "))
		}
	}
	return nil
}

// claude are the models of Anthropic, with their list prices of 2026-12. A registration of kind anthropic without
// models has all of them, and one that names some may leave out what is said here.
var claude = []*gatewayv1.Model{
	claudeModel("claude-haiku-5-5", "Small and quick, for the many short calls of reading and answering",
		"fast", 0.10, 0.50, 0.01, 5),
	claudeModel("claude-opus-5-5", "Strong, for schemas, merging and hard decisions", "strong", 4, 20, 0.20, 0),
	claudeModel("claude-fable-5-2", "The most capable, for judging the work of others", "judge", 8, 40, 0.20, 0),
	claudeModel("claude-opus-5-6", "Strong, the newest of its size", "", 4, 20, 0.20, 0),
	claudeModel("claude-sonnet-5-6", "Between small and strong, the newest of its size", "", 2, 10, 0.10, 0),
	claudeModel("claude-sonnet-5-5", "Between small and strong", "", 2, 10, 0.10, 0),
}

// claudeModel describes one of them. All of them read a million tokens, call tools and take an effort.
func claudeModel(id, about, size string, in, out, cached, long float64) *gatewayv1.Model {
	m := &gatewayv1.Model{Id: id, Description: about, ContextTokens: 1_000_000, AnswerTokens: 128_000, InputUsd: in,
		OutputUsd: out, CachedUsd: cached, LongPromptTimes: long, Features: []gatewayv1.Feature{
			gatewayv1.Feature_FEATURE_TOOLS, gatewayv1.Feature_FEATURE_IMAGES,
			gatewayv1.Feature_FEATURE_STRUCTURED_OUTPUT, gatewayv1.Feature_FEATURE_REASONING}}
	if size != "" {
		m.StandsFor = []string{size}
	}
	return m
}

// Claude are the models of Anthropic with what is known of them, for a host that serves them from another place.
func Claude() []*gatewayv1.Model {
	out := make([]*gatewayv1.Model, len(claude))
	for i, m := range claude {
		out[i] = proto.CloneOf(m)
	}
	return out
}

// Known adds to the Claude models of a registration what it leaves out and everybody knows, such as the price. Which
// model stands for a size is only taken over when the registration says so of none. A gateway or a cloud in between may
// put something before the id, such as company/claude-opus-5-6 or eu.anthropic.claude-opus-5-6.
func Known(p *gatewayv1.ProviderInfo) *gatewayv1.ProviderInfo {
	p = proto.CloneOf(p)
	if p.GetKind() == config.Anthropic && len(p.Models) == 0 {
		p.Models = Claude()
	}
	sized := slices.ContainsFunc(p.Models, func(m *gatewayv1.Model) bool { return len(m.GetStandsFor()) > 0 })
	for i, m := range p.Models {
		for _, k := range Claude() {
			if p.GetKind() == config.Anthropic && strings.HasPrefix(bareID(m.GetId()), k.GetId()) {
				if sized {
					k.StandsFor = nil
				}
				if len(m.GetFeatures()) > 0 {
					k.Features = nil
				}
				proto.Merge(k, m)
				p.Models[i] = k
				break
			}
		}
	}
	return p
}

// bareID is the id of a Claude model without what a gateway or a cloud puts before it.
func bareID(id string) string {
	id = id[strings.LastIndex(id, "/")+1:]
	_, bare, found := strings.Cut(id, "anthropic.")
	if found {
		return bare
	}
	return id
}

// Writing out-of-process plug-ins in Go: providerServer serves any provider value (the same capability interfaces
// the typed adapters implement) as argus.llmgateway.v1.ProviderService, so a plug-in is its provider plus
// Serve.

// providerServer serves one provider as ProviderService.
type providerServer struct {
	Provider llmgateway.Provider
}

// errNotServed is returned for a capability the provider does not implement.
var errNotServed = connect.NewError(connect.CodeUnimplemented, errors.New("the provider does not offer this"))

// Describe says what the provider is and which capabilities it serves.
func (s providerServer) Describe(context.Context, *gatewayv1.DescribeRequest) (*gatewayv1.ProviderInfo, error) {
	out := proto.CloneOf(s.Provider.Info())
	out.Capabilities = nil
	for _, c := range []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
		gatewayv1.Capability_CAPABILITY_EMBED,
		gatewayv1.Capability_CAPABILITY_DECIDE} {
		if llmgateway.Supports(s.Provider, c) {
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	return out, nil
}

// Generate answers a chat request.
func (s providerServer) Generate(ctx context.Context, m *gatewayv1.GenerateRequest) (
	*gatewayv1.GenerateResponse, error) {
	g, ok := s.Provider.(llmgateway.Generator)
	if !ok {
		return nil, errNotServed
	}
	out, err := g.Generate(ctx, m)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Stream answers a chat request as events. A provider that cannot stream answers once.
func (s providerServer) Stream(ctx context.Context, m *gatewayv1.GenerateRequest,
	st *connect.ServerStream[gatewayv1.StreamEvent]) error {
	if sp, ok := s.Provider.(llmgateway.Streamer); ok {
		return withUsage(sp.Stream(ctx, m, st.Send))
	}
	g, ok := s.Provider.(llmgateway.Generator)
	if !ok {
		return errNotServed
	}
	out, err := g.Generate(ctx, m)
	if err != nil {
		return llmgateway.CodeOf(err)
	}
	return st.Send(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: out}})
}

// withUsage gives the error of a stream its code. What a broken stream has used goes with it as a detail, where Plugin
// finds it.
func withUsage(err error) error {
	out := llmgateway.CodeOf(err)
	var broken *llmgateway.BrokenStream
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
func (s providerServer) Embed(ctx context.Context, m *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	e, ok := s.Provider.(llmgateway.Embedder)
	if !ok {
		return nil, errNotServed
	}
	out, err := e.Embed(ctx, m)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Decide picks one of a closed set of options.
func (s providerServer) Decide(ctx context.Context, m *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	d, ok := s.Provider.(llmgateway.Decider)
	if !ok {
		return nil, errNotServed
	}
	out, err := d.Decide(ctx, m)
	if err != nil {
		return nil, llmgateway.CodeOf(err)
	}
	return out, nil
}

// Calls are the procedures that serve a provider as ProviderService. The gateway is the one that calls them.
func Calls(p llmgateway.Provider) []rpc.Mount {
	s, manage := providerServer{Provider: p}, access.SettingsManage
	return []rpc.Mount{
		rpc.Call(llmgatewayv1connect.ProviderServiceDescribeProcedure, manage, s.Describe),
		rpc.Call(llmgatewayv1connect.ProviderServiceGenerateProcedure, manage, s.Generate),
		rpc.Stream(llmgatewayv1connect.ProviderServiceStreamProcedure, manage, s.Stream),
		rpc.Call(llmgatewayv1connect.ProviderServiceEmbedProcedure, manage, s.Embed),
		rpc.Call(llmgatewayv1connect.ProviderServiceDecideProcedure, manage, s.Decide),
	}
}

// Serve serves a provider as a plug-in on addr (gRPC, gRPC-Web and Connect, HTTP/1.1 and cleartext HTTP/2)
// until ctx ends.
func Serve(ctx context.Context, addr string, p llmgateway.Provider) error {
	srv := rpc.NewServer(nil)
	srv.Mount(Calls(p)...)
	return srv.Serve(ctx, addr)
}

// Anthropic is the provider adapter for the Anthropic Messages API: system prompt with prompt caching,
// messages, tools, structured output (output_config.format), effort (output_config.effort), a thinking budget,
// server-sent event streaming, usage with cache tokens, and the server-side refusal fallback
// on the models that support it. It decides through structured generate.

// fallbackBeta is the beta that turns on the server-side refusal fallback.
const fallbackBeta = "server-side-fallback-2026-07-01"

// fallbackModels are the models a refusal is re-run for on a fallback model inside the same request.
var fallbackModels = []string{"claude-opus-5-", "claude-fable-5-2", "claude-sonnet-5-"}

// Anthropic calls the Messages API.
type Anthropic struct {
	cfg  Config
	http llmgateway.HTTP
}

// NewAnthropic makes the provider.
func NewAnthropic(cfg Config) *Anthropic {
	p := &Anthropic{cfg: cfg.with(config.Anthropic, "https://api.anthropic.com", writes...)}
	p.http = p.cfg.http(p.headers)
	return p
}

// Info describes the provider.
func (p *Anthropic) Info() *gatewayv1.ProviderInfo { return p.cfg.ProviderInfo }

// anthropicVersion is the version of the API that is spoken.
const anthropicVersion = "2023-06-01"

// headers are the auth and version headers of every request, betas travel in the request context.
func (p *Anthropic) headers(ctx context.Context) (map[string]string, error) {
	h := map[string]string{"anthropic-version": anthropicVersion}
	key, err := p.cfg.key(ctx)
	switch {
	case err != nil:
		return nil, err
	case key != "" && p.cfg.Bearer:
		h["Authorization"] = "Bearer " + key
	case key != "":
		h["x-api-key"] = key
	}
	if betas, ok := ctx.Value(betaKey{}).([]string); ok && len(betas) > 0 {
		h["anthropic-beta"] = strings.Join(betas, ",")
	}
	return h, nil
}

type betaKey struct{}

// Generate answers a chat request.
func (p *Anthropic) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	body, betas := p.request(req, false)
	var msg message
	if err := p.http.PostJSON(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body, &msg); err != nil {
		return nil, err
	}
	return p.response(req, &msg), nil
}

// Decide picks one option through a structured generate call.
func (p *Anthropic) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return llmgateway.DecideVia(ctx, p, req)
}

// request builds the Messages API body of a chat request, and the betas it needs.
func (p *Anthropic) request(req *gatewayv1.GenerateRequest, stream bool) (map[string]any, []string) {
	spec := req.GetModel()
	model := spec.GetModel()
	opts := llmgateway.OptionsOf(spec, req.GetOptions())
	body := map[string]any{"model": model, "max_tokens": llmgateway.MaxTokens(req, 4096),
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
	if t, ok := llmgateway.Temperature(req); ok {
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
	if fallback(model, opts) {
		body["fallbacks"] = "default"
		betas = append(betas, fallbackBeta)
	}
	if b := opts["anthropic_beta"]; b != "" {
		betas = append(betas, strings.Split(b, ",")...)
	}
	return body, betas
}

// fallback tells whether a request opts into the server-side refusal fallback: on by default for the models that
// support it, off with the option fallbacks=off.
func fallback(model string, opts map[string]string) bool {
	if opts["fallbacks"] == "off" {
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
		input := llmgateway.StructMap(x.ToolUse.GetInput())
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
		schema := llmgateway.StructMap(t.GetInputSchema())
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
func (p *Anthropic) response(req *gatewayv1.GenerateRequest, m *message) *gatewayv1.GenerateResponse {
	out := &gatewayv1.GenerateResponse{Model: m.Model, Provider: p.cfg.GetName(), StopReason: m.StopReason,
		Usage: &gatewayv1.Usage{InputTokens: m.Usage.InputTokens, OutputTokens: m.Usage.OutputTokens,
			CacheReadTokens: m.Usage.CacheReadInputTokens, CacheWriteTokens: m.Usage.CacheCreationInputTokens}}
	if out.Model == "" {
		out.Model = req.GetModel().GetModel()
	}
	for _, b := range m.Content {
		switch b.Type {
		case "text":
			out.Content = append(out.Content, llmgateway.TextPart(b.Text))
		case "tool_use":
			out.Content = append(out.Content, llmgateway.ToolUsePart(b.ID, b.Name, llmgateway.JSONStruct(b.Input)))
		}
	}
	if req.GetOutputSchema() != nil && m.StopReason != "refusal" && m.StopReason != "max_tokens" {
		out.Structured = firstJSON(m.Content)
	}
	return out
}

// firstJSON parses the first text block as the structured answer. An answer that is not JSON gives nil.
func firstJSON(blocks []contentBlock) *structpb.Struct {
	for _, b := range blocks {
		if b.Type == "text" {
			return llmgateway.JSONStruct([]byte(b.Text))
		}
	}
	return nil
}

// Streaming: the Messages API's server-sent events are folded into the same answer Generate returns, and text
// deltas and finished tool uses are passed on as they arrive.

// Stream answers a chat request as a stream of events. The last carries the whole answer.
func (p *Anthropic) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	body, betas := p.request(req, true)
	r, err := p.http.PostStream(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	f := &folder{emit: emit}
	err = llmgateway.ReadSSE(r, f.event)
	if err == nil && !f.done {
		err = &llmgateway.Transient{Err: errors.New("the stream ended before message_stop")}
	}
	f.msg.Content = f.blocks
	resp := p.response(req, &f.msg)
	if err != nil {
		return llmgateway.Broken(req, resp.GetUsage(), f.uncounted(), err)
	}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: resp}})
}

// folder builds the answer from the events of a stream.
type folder struct {
	emit   func(*gatewayv1.StreamEvent) error
	msg    message
	blocks []contentBlock
	inputs map[int][]byte
	done   bool
}

// uncounted is the generated text that the API has not counted. The count of message_start is a first guess, the one of
// message_delta, which comes with the stop reason, covers everything.
func (f *folder) uncounted() string {
	if f.msg.StopReason != "" {
		return ""
	}
	var out strings.Builder
	for i, b := range f.blocks {
		out.WriteString(b.Text + b.Name + string(f.inputs[i]))
	}
	return out.String()
}

// streamEvent is one event's data.
type streamEvent struct {
	Type         string       `json:"type"`
	Index        int          `json:"index"`
	Message      message      `json:"message"`
	ContentBlock contentBlock `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage usage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// event folds one event in.
func (f *folder) event(ev llmgateway.Event) (bool, error) {
	var e streamEvent
	if err := json.Unmarshal([]byte(ev.Data), &e); err != nil {
		return false, fmt.Errorf("anthropic: unreadable stream event: %w", err)
	}
	switch e.Type {
	case "message_start":
		f.msg = e.Message
	case "content_block_start":
		f.start(e)
	case "content_block_delta":
		return false, f.delta(e)
	case "content_block_stop":
		return false, f.stop(e.Index)
	case "message_delta":
		f.msg.StopReason = e.Delta.StopReason
		mergeUsage(&f.msg.Usage, e.Usage)
	case "message_stop":
		f.done = true
		return true, nil
	case "error":
		return false, streamError(e.Error.Type, e.Error.Message)
	}
	return false, nil
}

// start opens a content block.
func (f *folder) start(e streamEvent) {
	for len(f.blocks) <= e.Index {
		f.blocks = append(f.blocks, contentBlock{})
	}
	f.blocks[e.Index] = e.ContentBlock
}

// delta adds to an open block and passes text on.
func (f *folder) delta(e streamEvent) error {
	if e.Index >= len(f.blocks) {
		return nil
	}
	switch e.Delta.Type {
	case "text_delta":
		f.blocks[e.Index].Text += e.Delta.Text
		return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: e.Delta.Text}})
	case "input_json_delta":
		if f.inputs == nil {
			f.inputs = map[int][]byte{}
		}
		f.inputs[e.Index] = append(f.inputs[e.Index], e.Delta.PartialJSON...)
	}
	return nil
}

// stop closes a block. A finished tool use is passed on.
func (f *folder) stop(i int) error {
	if i >= len(f.blocks) || f.blocks[i].Type != "tool_use" {
		return nil
	}
	b := &f.blocks[i]
	if raw := f.inputs[i]; len(raw) > 0 {
		b.Input = raw
	}
	use := &gatewayv1.ToolUse{Id: b.ID, Name: b.Name, Input: llmgateway.JSONStruct(b.Input)}
	return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_ToolUse{ToolUse: use}})
}

// mergeUsage takes the counts a message_delta reports over those of message_start.
func mergeUsage(dst *usage, src usage) {
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
}

// streamError turns an error event into an error, overload and rate limits are transient.
func streamError(kind, msg string) error {
	err := fmt.Errorf("anthropic: %s: %s", kind, msg)
	switch kind {
	case "overloaded_error", "rate_limit_error", "api_error":
		return &llmgateway.Transient{Err: err, Limited: kind == "rate_limit_error"}
	}
	return err
}

// Openai is the provider adapter for any server that speaks the OpenAI chat completions and embeddings
// API: messages, tools (function calling), structured output (response_format json_schema), reasoning effort,
// streaming with usage, and embeddings. Base URL, key and model ids come from settings, so the same adapter serves
// hosted APIs, gateways and local servers. It decides through structured generate.

// OpenAI calls an OpenAI-compatible server.
type OpenAI struct {
	cfg  Config
	http llmgateway.HTTP
}

// NewOpenAI makes the provider.
func NewOpenAI(cfg Config) *OpenAI {
	return open(cfg.with(config.OpenAI, "https://api.openai.com/v1", writesAll...))
}

// NewOpenRouter makes the provider for OpenRouter, which serves the models of many companies with one key. It speaks as
// OpenAI does and reports what each call cost.
func NewOpenRouter(cfg Config) *OpenAI {
	return open(cfg.with(config.OpenRouter, "https://openrouter.ai/api/v1", writesAll...))
}

// open makes a provider that speaks as OpenAI does.
func open(cfg Config) *OpenAI {
	cfg.MaxTokensField = cmp.Or(cfg.MaxTokensField, "max_tokens")
	return &OpenAI{cfg: cfg, http: cfg.http(cfg.bearer)}
}

// Info describes the provider.
func (p *OpenAI) Info() *gatewayv1.ProviderInfo { return p.cfg.ProviderInfo }

// Generate answers a chat request.
func (p *OpenAI) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	var out completion
	if err := p.http.PostJSON(ctx, "/chat/completions", p.request(req, false), &out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, bodyError(out.Error)
	}
	if len(out.Choices) == 0 {
		return nil, &llmgateway.Transient{Err: errNoChoice}
	}
	c := out.Choices[0]
	return p.response(req, out.Model, c.Message.Content, c.Message.ToolCalls, c.FinishReason, out.Usage), nil
}

// Decide picks one option through a structured generate call.
func (p *OpenAI) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return llmgateway.DecideVia(ctx, p, req)
}

// request builds the chat completions body.
func (p *OpenAI) request(req *gatewayv1.GenerateRequest, stream bool) map[string]any {
	spec := req.GetModel()
	opts := llmgateway.OptionsOf(spec, req.GetOptions())
	body := map[string]any{"model": spec.GetModel(), "messages": openaiMessages(req)}
	if n := llmgateway.MaxTokens(req, 0); n > 0 {
		body[p.cfg.MaxTokensField] = n
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.GetTools()) > 0 {
		body["tools"] = openaiTools(req.GetTools())
	}
	if s := req.GetOutputSchema(); s != nil {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "output", "schema": s.AsMap(), "strict": opts["strict"] != "false"}}
	}
	if spec.GetEffort() != "" {
		body["reasoning_effort"] = spec.GetEffort()
	}
	if t, ok := llmgateway.Temperature(req); ok {
		body["temperature"] = t
	}
	if len(req.GetStop()) > 0 {
		body["stop"] = req.GetStop()
	}
	return body
}

// openaiMessages turns the system prompt and the conversation into chat messages, tool results become tool messages.
func openaiMessages(req *gatewayv1.GenerateRequest) []any {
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
	args, _ := json.Marshal(llmgateway.StructMap(u.GetInput()))
	if u.GetInput() == nil {
		args = []byte("{}")
	}
	return map[string]any{"id": u.GetId(), "type": "function",
		"function": map[string]any{"name": u.GetName(), "arguments": string(args)}}
}

// openaiTools turns tool definitions into functions.
func openaiTools(in []*gatewayv1.Tool) []any {
	out := make([]any, 0, len(in))
	for _, t := range in {
		params := llmgateway.StructMap(t.GetInputSchema())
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
	Error any        `json:"error"`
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
func (p *OpenAI) response(req *gatewayv1.GenerateRequest, model, text string, calls []wireCall, finish string,
	u *wireUsage) *gatewayv1.GenerateResponse {
	if model == "" {
		model = req.GetModel().GetModel()
	}
	out := &gatewayv1.GenerateResponse{Model: model, Provider: p.cfg.GetName(), StopReason: finish,
		Usage: &gatewayv1.Usage{}}
	if r, ok := stopReasons[finish]; ok {
		out.StopReason = r
	}
	if u != nil {
		cached := u.PromptTokensDetails.CachedTokens
		out.Usage = &gatewayv1.Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached,
			OutputTokens: u.CompletionTokens, CostUsd: u.Cost}
	}
	if text != "" {
		out.Content = append(out.Content, llmgateway.TextPart(text))
	}
	for _, c := range calls {
		out.Content = append(out.Content, llmgateway.ToolUsePart(c.ID, c.Function.Name, args(c.Function.Arguments)))
	}
	if req.GetOutputSchema() != nil && out.StopReason == "end_turn" {
		out.Structured = llmgateway.JSONStruct([]byte(text))
	}
	return out
}

// args parses a tool call's arguments.
func args(s string) *structpb.Struct {
	if st := llmgateway.JSONStruct([]byte(s)); st != nil {
		return st
	}
	return &structpb.Struct{}
}

// Embeddings and streaming for the OpenAI-compatible adapter.

// errNoChoice is returned for an answer without choices.
var errNoChoice = errors.New("openai: the answer has no choices")

// errCut is returned for a stream that ended before the answer was finished.
var errCut = errors.New("openai: the stream ended before the answer was finished")

// Embed turns texts into vectors with the embeddings endpoint.
func (p *OpenAI) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	model := req.GetModel().GetModel()
	body := map[string]any{"model": model, "input": req.GetTexts(), "encoding_format": "float"}
	var out struct {
		Model string `json:"model"`
		Data  []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int32 `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/embeddings", body, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(req.GetTexts()) {
		return nil, fmt.Errorf("openai: %d vectors for %d texts", len(out.Data), len(req.GetTexts()))
	}
	vecs := make([]*gatewayv1.Vector, len(out.Data))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, fmt.Errorf("openai: vector index %d out of range", d.Index)
		}
		vecs[d.Index] = &gatewayv1.Vector{Values: d.Embedding}
	}
	if out.Model == "" {
		out.Model = model
	}
	u := &gatewayv1.Usage{InputTokens: out.Usage.PromptTokens}
	return &gatewayv1.EmbedResponse{Vectors: vecs, Model: out.Model, Provider: p.cfg.GetName(), Usage: u}, nil
}

// chunk is one streamed chat completion chunk.
type chunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content   string     `json:"content"`
			ToolCalls []wireCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error any        `json:"error"`
}

// Stream answers a chat request as events: text deltas as they come, tool uses and the whole answer at the end.
func (p *OpenAI) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	r, err := p.http.PostStream(ctx, "/chat/completions", p.request(req, true))
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	acc := &accumulator{emit: emit}
	err = llmgateway.ReadSSE(r, acc.event)
	if err == nil && !acc.done && acc.finish == "" {
		err = &llmgateway.Transient{Err: errCut}
	}
	resp := p.response(req, acc.model, acc.text, acc.calls, acc.finish, acc.usage)
	if err == nil {
		err = emitToolUses(resp, emit)
	}
	if err != nil {
		return llmgateway.Broken(req, resp.GetUsage(), acc.uncounted(), err)
	}
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: resp}})
}

// emitToolUses passes on the tool uses of an answer.
func emitToolUses(resp *gatewayv1.GenerateResponse, emit func(*gatewayv1.StreamEvent) error) error {
	for _, part := range resp.GetContent() {
		if use := part.GetToolUse(); use != nil {
			if err := emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_ToolUse{ToolUse: use}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// accumulator folds stream chunks into one answer.
type accumulator struct {
	emit   func(*gatewayv1.StreamEvent) error
	model  string
	text   string
	finish string
	calls  []wireCall
	usage  *wireUsage
	done   bool
}

// uncounted is the generated text that the server has not counted, none once it has sent the usage.
func (a *accumulator) uncounted() string {
	if a.usage != nil {
		return ""
	}
	var out strings.Builder
	out.WriteString(a.text)
	for _, c := range a.calls {
		out.WriteString(c.Function.Name + c.Function.Arguments)
	}
	return out.String()
}

// bodyError turns the error that a server sends inside an answer or a stream into a Go error. The server had accepted
// the request by then, so it is transient unless the server blames the request. OpenRouter says there too that a
// provider behind it gets too many calls.
func bodyError(e any) error {
	msg, kind, code := fmt.Sprint(e), "", ""
	if m, ok := e.(map[string]any); ok {
		kind, _ = m["type"].(string)
		code = fmt.Sprint(m["code"])
		if s, ok := m["message"].(string); ok {
			msg = s
		}
	}
	err := fmt.Errorf("openai: the server failed: %s", msg)
	if kind == "invalid_request_error" {
		return err
	}
	return &llmgateway.Transient{Err: err, Limited: code == "429" || code == "rate_limit_exceeded"}
}

// event folds one chunk in.
func (a *accumulator) event(ev llmgateway.Event) (bool, error) {
	if ev.Data == "[DONE]" {
		a.done = true
		return true, nil
	}
	var c chunk
	if err := json.Unmarshal([]byte(ev.Data), &c); err != nil {
		return false, fmt.Errorf("openai: unreadable stream chunk: %w", err)
	}
	if c.Error != nil {
		return false, bodyError(c.Error)
	}
	if c.Model != "" {
		a.model = c.Model
	}
	if c.Usage != nil {
		a.usage = c.Usage
	}
	for _, ch := range c.Choices {
		if ch.FinishReason != "" {
			a.finish = ch.FinishReason
		}
		a.addCalls(ch.Delta.ToolCalls)
		if ch.Delta.Content == "" {
			continue
		}
		a.text += ch.Delta.Content
		delta := &gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: ch.Delta.Content}}
		if err := a.emit(delta); err != nil {
			return false, err
		}
	}
	return false, nil
}

// addCalls merges tool call fragments by their index.
func (a *accumulator) addCalls(parts []wireCall) {
	for _, d := range parts {
		for len(a.calls) <= d.Index {
			a.calls = append(a.calls, wireCall{Index: len(a.calls)})
		}
		c := &a.calls[d.Index]
		if d.ID != "" {
			c.ID = d.ID
		}
		c.Function.Name += d.Function.Name
		c.Function.Arguments += d.Function.Arguments
	}
}

// Httpjson is the example of a provider that speaks plain JSON over HTTP, written on the shared helper in
// about a hundred lines: POST /chat, /embed and /decide on one base URL with a bearer token. Copy it to add an
// upstream, the helper already marks 429 and 5xx answers transient with their Retry-After.

// HTTPJSON calls a JSON-over-HTTP upstream.
type HTTPJSON struct {
	cfg  Config
	http llmgateway.HTTP
}

// NewHTTPJSON makes the provider.
func NewHTTPJSON(cfg Config) *HTTPJSON {
	cfg = cfg.with(config.HTTP, "", writesAll...)
	return &HTTPJSON{cfg: cfg, http: cfg.http(cfg.bearer)}
}

// Info describes the provider.
func (p *HTTPJSON) Info() *gatewayv1.ProviderInfo { return p.cfg.ProviderInfo }

// httpjsonWireUsage is the upstream's token counts and cost.
type httpjsonWireUsage struct {
	InputTokens  int32   `json:"input_tokens"`
	OutputTokens int32   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// usage converts the upstream's usage.
func (u httpjsonWireUsage) usage() *gatewayv1.Usage {
	return &gatewayv1.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CostUsd: u.CostUSD}
}

// wireMessage is one turn as the upstream reads it.
type wireMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Generate posts {model, effort, system, messages, max_tokens, schema} to /chat.
func (p *HTTPJSON) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	msgs := make([]wireMessage, 0, len(req.GetMessages()))
	for _, m := range req.GetMessages() {
		msgs = append(msgs, wireMessage{Role: m.GetRole(), Text: llmgateway.TextOf(m.GetContent())})
	}
	in := map[string]any{"model": req.GetModel().GetModel(), "effort": req.GetModel().GetEffort(),
		"system": req.GetSystem(), "messages": msgs, "max_tokens": llmgateway.MaxTokens(req, 0),
		"schema": llmgateway.StructMap(req.GetOutputSchema())}
	var out struct {
		Text       string            `json:"text"`
		Structured map[string]any    `json:"structured"`
		StopReason string            `json:"stop_reason"`
		Model      string            `json:"model"`
		Usage      httpjsonWireUsage `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/chat", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.GenerateResponse{Content: []*gatewayv1.ContentPart{llmgateway.TextPart(out.Text)},
		Model:      out.Model,
		StopReason: out.StopReason, Provider: p.cfg.GetName(), Usage: out.Usage.usage()}
	if out.Structured != nil {
		resp.Structured = llmgateway.MapStruct(out.Structured)
	}
	return resp, nil
}

// Embed posts {model, texts, purpose} to /embed.
func (p *HTTPJSON) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "texts": req.GetTexts(), "purpose": req.GetPurpose()}
	var out struct {
		Vectors [][]float32       `json:"vectors"`
		Model   string            `json:"model"`
		Usage   httpjsonWireUsage `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/embed", in, &out); err != nil {
		return nil, err
	}
	resp := &gatewayv1.EmbedResponse{Model: out.Model, Provider: p.cfg.GetName(), Usage: out.Usage.usage()}
	for _, v := range out.Vectors {
		resp.Vectors = append(resp.Vectors, &gatewayv1.Vector{Values: v})
	}
	return resp, nil
}

// Decide posts {model, question, options, options_help, input} to /decide.
func (p *HTTPJSON) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	in := map[string]any{"model": req.GetModel().GetModel(), "question": req.GetQuestion(),
		"options": req.GetOptions(), "options_help": req.GetOptionsHelp(), "input": req.GetInput()}
	var out struct {
		Choice    string             `json:"choice"`
		Scores    map[string]float64 `json:"scores"`
		Rationale string             `json:"rationale"`
		Usage     httpjsonWireUsage  `json:"usage"`
	}
	if err := p.http.PostJSON(ctx, "/decide", in, &out); err != nil {
		return nil, err
	}
	return &gatewayv1.DecideResponse{Choice: out.Choice, Scores: out.Scores, Rationale: out.Rationale,
		Provider: p.cfg.GetName(), Usage: out.Usage.usage()}, nil
}

// Hash is the offline embedding provider: the pinned hashing embedder of internal/kit/textutil, served as
// provider "hash" so that core embeds with no model, no network and no key. It captures lexical similarity only.

// HashName is the provider's name in routes.
const HashName = llmgateway.HashProvider

// Hash embeds with the hashing embedder.
type Hash struct {
	emb *textutil.LabelEmbedder
}

// NewHash makes the provider with dim dimensions.
func NewHash(dim int) *Hash {
	if dim <= 0 {
		dim = 1024
	}
	return &Hash{emb: textutil.NewLabelEmbedder(dim)}
}

// Info describes the provider.
func (p *Hash) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: HashName, Version: p.emb.Version(),
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_EMBED}}
}

// Embed returns the unit vector of every text. It costs nothing.
func (p *Hash) Embed(_ context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	out := &gatewayv1.EmbedResponse{Model: p.emb.Version(), Provider: HashName, Usage: &gatewayv1.Usage{}}
	for _, t := range req.GetTexts() {
		out.Vectors = append(out.Vectors, &gatewayv1.Vector{Values: p.emb.Embed(t)})
	}
	return out, nil
}
