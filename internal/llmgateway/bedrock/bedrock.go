// Package bedrock is the provider adapter for Amazon Bedrock: chat through Converse and ConverseStream (system
// prompt with a cache point, messages, tools, structured output and effort through outputConfig, a thinking budget
// for Anthropic models), embeddings through InvokeModel (Titan Text Embeddings v2 and Cohere Embed), requests
// signed with SigV4 from the AWS default credential chain. It decides through structured generate.
package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Name is the provider's name in routes.
const Name = "bedrock"

// Config is the adapter's settings.
type Config struct {
	Region      string
	Endpoint    string
	Models      adapter.ModelMap
	ModelPrefix string
	EmbedModel  string
	EmbedDim    int
	Prices      adapter.Prices
}

// ConfigFromEnv reads ARGUS_BEDROCK_REGION (else ARGUS_LLM_REGION when ARGUS_LLM_PROVIDER is bedrock),
// ARGUS_BEDROCK_ENDPOINT, ARGUS_BEDROCK_MODELS, ARGUS_BEDROCK_MODEL_PREFIX, ARGUS_BEDROCK_EMBED_MODEL,
// ARGUS_BEDROCK_EMBED_DIM and ARGUS_PRICES.
func ConfigFromEnv() Config {
	region := config.Get("BEDROCK_REGION", "")
	if region == "" && config.Get("LLM_PROVIDER", "") == Name {
		region = config.Get("LLM_REGION", "")
	}
	return Config{
		Region:      region,
		Endpoint:    config.Get("BEDROCK_ENDPOINT", ""),
		Models:      adapter.ParseModelMap(config.Get("BEDROCK_MODELS", "")),
		ModelPrefix: config.Get("BEDROCK_MODEL_PREFIX", "global.anthropic."),
		EmbedModel:  config.Get("BEDROCK_EMBED_MODEL", "amazon.titan-embed-text-v2:0"),
		EmbedDim:    config.Int("BEDROCK_EMBED_DIM", 1024),
		Prices:      adapter.PricesFromEnv(adapter.ClaudePrices),
	}
}

// Configured tells whether a region is set, so the provider is worth registering.
func (c Config) Configured() bool {
	return c.Region != ""
}

// Client is the part of the Bedrock runtime client the adapter uses.
type Client interface {
	Converse(ctx context.Context, in *bedrockruntime.ConverseInput, opts ...func(*bedrockruntime.Options)) (
		*bedrockruntime.ConverseOutput, error)
	ConverseStream(ctx context.Context, in *bedrockruntime.ConverseStreamInput,
		opts ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error)
	InvokeModel(ctx context.Context, in *bedrockruntime.InvokeModelInput, opts ...func(*bedrockruntime.Options)) (
		*bedrockruntime.InvokeModelOutput, error)
}

// Provider calls Bedrock.
type Provider struct {
	cfg    Config
	client Client
}

// New loads the AWS default credential chain for the region and makes the provider. The SDK does not retry: the
// service's hooks do, so that a retry is counted and can fall back to another provider.
func New(ctx context.Context, cfg Config, opts ...func(*awsconfig.LoadOptions) error) (*Provider, error) {
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	aws, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	c := bedrockruntime.NewFromConfig(aws, func(o *bedrockruntime.Options) {
		o.RetryMaxAttempts = 1
		if cfg.Endpoint != "" {
			o.BaseEndpoint = &cfg.Endpoint
		}
	})
	return WithClient(cfg, c), nil
}

// WithClient makes the provider on a given client.
func WithClient(cfg Config, c Client) *Provider {
	if cfg.EmbedModel == "" {
		cfg.EmbedModel = "amazon.titan-embed-text-v2:0"
	}
	if cfg.Prices == nil {
		cfg.Prices = adapter.ClaudePrices
	}
	return &Provider{cfg: cfg, client: c}
}

// Info describes the provider.
func (p *Provider) Info() *gatewayv1.ProviderInfo {
	return &gatewayv1.ProviderInfo{Name: Name, Models: append(adapter.SortedKeys(p.cfg.Models), p.cfg.EmbedModel),
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE,
			gatewayv1.Capability_CAPABILITY_EMBED,
			gatewayv1.Capability_CAPABILITY_DECIDE}}
}

// Price fills in the cost of a usage at the price of the model a request names.
func (p *Provider) Price(c gatewayv1.Capability, model string, u *gatewayv1.Usage) {
	id := p.modelID(model)
	if c == gatewayv1.Capability_CAPABILITY_EMBED {
		id = adapter.EmbedModel(model, p.cfg.EmbedModel, p.cfg.Models)
	}
	p.cfg.Prices.Cost(id, u, false)
}

// modelID maps a model to its Bedrock id: the model map first, else a bare Claude id gets the inference profile
// prefix.
func (p *Provider) modelID(model string) string {
	if v := p.cfg.Models.Lookup(model); v != model {
		return v
	}
	if v := adapter.ClaudeAliases.Lookup(model); v != model {
		model = v
	}
	if strings.HasPrefix(model, "claude-") {
		return p.cfg.ModelPrefix + model
	}
	return model
}

// Generate answers a chat request with Converse.
func (p *Provider) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	in := p.converse(req)
	out, err := p.client.Converse(ctx, in)
	if err != nil {
		return nil, classify(err)
	}
	var blocks []types.ContentBlock
	if m, ok := out.Output.(*types.ConverseOutputMemberMessage); ok {
		blocks = m.Value.Content
	}
	return p.response(req, aws.ToString(in.ModelId), blocks, out.StopReason, out.Usage), nil
}

// Decide picks one option through a structured generate call.
func (p *Provider) Decide(ctx context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	return adapter.DecideVia(ctx, p, req)
}

// converse builds the Converse input of a chat request.
func (p *Provider) converse(req *gatewayv1.GenerateRequest) *bedrockruntime.ConverseInput {
	spec := req.GetModel()
	id := p.modelID(spec.GetModel())
	anthropic := strings.Contains(id, "anthropic.")
	in := &bedrockruntime.ConverseInput{ModelId: aws.String(id), Messages: messages(req.GetMessages(), anthropic),
		InferenceConfig: inference(req)}
	if req.GetSystem() != "" {
		in.System = []types.SystemContentBlock{&types.SystemContentBlockMemberText{Value: req.GetSystem()}}
		if anthropic {
			in.System = append(in.System, &types.SystemContentBlockMemberCachePoint{
				Value: types.CachePointBlock{Type: types.CachePointTypeDefault}})
		}
	}
	if len(req.GetTools()) > 0 {
		in.ToolConfig = &types.ToolConfiguration{Tools: tools(req.GetTools())}
	}
	in.OutputConfig = outputConfig(spec, req)
	if anthropic && spec.GetThinkingBudgetTokens() > 0 {
		in.AdditionalModelRequestFields = document.NewLazyDocument(map[string]any{"thinking": map[string]any{
			"type": "enabled", "budget_tokens": spec.GetThinkingBudgetTokens()}})
	}
	return in
}

// inference carries the output cap, temperature and stop sequences.
func inference(req *gatewayv1.GenerateRequest) *types.InferenceConfiguration {
	ic := &types.InferenceConfiguration{StopSequences: req.GetStop()}
	if n := adapter.MaxTokens(req, 4096); n > 0 {
		ic.MaxTokens = aws.Int32(n)
	}
	if t, ok := adapter.Temperature(req); ok {
		ic.Temperature = aws.Float32(float32(t))
	}
	return ic
}

// outputConfig carries effort and the structured output schema.
func outputConfig(spec *commonv1.ModelSpec, req *gatewayv1.GenerateRequest) *types.OutputConfig {
	if spec.GetEffort() == "" && req.GetOutputSchema() == nil {
		return nil
	}
	oc := &types.OutputConfig{}
	if spec.GetEffort() != "" {
		oc.Effort = aws.String(spec.GetEffort())
	}
	if s := req.GetOutputSchema(); s != nil {
		raw, _ := json.Marshal(s.AsMap())
		oc.TextFormat = &types.OutputFormat{Type: types.OutputFormatTypeJsonSchema,
			Structure: &types.OutputFormatStructureMemberJsonSchema{Value: types.JsonSchemaDefinition{
				Name: aws.String("output"), Schema: aws.String(string(raw))}}}
	}
	return oc
}

// classify marks throttling, overload and timeouts as transient.
func classify(err error) error {
	var (
		throttle *types.ThrottlingException
		busy     *types.ServiceUnavailableException
		notReady *types.ModelNotReadyException
		internal *types.InternalServerException
		timeout  *types.ModelTimeoutException
	)
	if errors.As(err, &throttle) || errors.As(err, &busy) || errors.As(err, &notReady) ||
		errors.As(err, &internal) || errors.As(err, &timeout) {
		return &llmgateway.Transient{Err: err}
	}
	return err
}
