// Conversions between the contract's messages and Bedrock's Converse shapes.

package bedrock

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"google.golang.org/protobuf/types/known/structpb"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
)

// messages turns the conversation into Converse messages. A part marked for caching is followed by a cache point
// on Anthropic models.
func messages(in []*gatewayv1.Message, anthropic bool) []types.Message {
	out := make([]types.Message, 0, len(in))
	for _, m := range in {
		var blocks []types.ContentBlock
		for _, part := range m.GetContent() {
			b := block(part)
			if b == nil {
				continue
			}
			blocks = append(blocks, b)
			if part.GetCache() && anthropic {
				blocks = append(blocks, &types.ContentBlockMemberCachePoint{
					Value: types.CachePointBlock{Type: types.CachePointTypeDefault}})
			}
		}
		out = append(out, types.Message{Role: types.ConversationRole(m.GetRole()), Content: blocks})
	}
	return out
}

// block turns one content part into a content block.
func block(part *gatewayv1.ContentPart) types.ContentBlock {
	switch x := part.GetPart().(type) {
	case *gatewayv1.ContentPart_Text:
		return &types.ContentBlockMemberText{Value: x.Text}
	case *gatewayv1.ContentPart_ToolUse:
		input := adapter.StructMap(x.ToolUse.GetInput())
		if input == nil {
			input = map[string]any{}
		}
		return &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{ToolUseId: aws.String(x.ToolUse.GetId()),
			Name: aws.String(x.ToolUse.GetName()), Input: document.NewLazyDocument(input)}}
	case *gatewayv1.ContentPart_ToolResult:
		r := types.ToolResultBlock{ToolUseId: aws.String(x.ToolResult.GetToolUseId()),
			Content: []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{
				Value: x.ToolResult.GetContent()}}}
		if x.ToolResult.GetIsError() {
			r.Status = types.ToolResultStatusError
		}
		return &types.ContentBlockMemberToolResult{Value: r}
	case *gatewayv1.ContentPart_ImagePng:
		return &types.ContentBlockMemberImage{Value: types.ImageBlock{Format: types.ImageFormatPng,
			Source: &types.ImageSourceMemberBytes{Value: x.ImagePng}}}
	}
	return nil
}

// tools turns tool definitions into tool specifications.
func tools(in []*gatewayv1.Tool) []types.Tool {
	out := make([]types.Tool, 0, len(in))
	for _, t := range in {
		schema := adapter.StructMap(t.GetInputSchema())
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		spec := types.ToolSpecification{Name: aws.String(t.GetName()),
			InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(schema)}}
		if t.GetDescription() != "" {
			spec.Description = aws.String(t.GetDescription())
		}
		out = append(out, &types.ToolMemberToolSpec{Value: spec})
	}
	return out
}

// stopReasons maps Bedrock's stop reasons onto the contract's.
var stopReasons = map[types.StopReason]string{types.StopReasonGuardrailIntervened: "refusal",
	types.StopReasonContentFiltered: "refusal", types.StopReasonModelContextWindowExceeded: "max_tokens"}

// response builds a GenerateResponse from an answer's blocks, stop reason and usage.
func (p *Provider) response(req *gatewayv1.GenerateRequest, model string, blocks []types.ContentBlock,
	stop types.StopReason, u *types.TokenUsage) *gatewayv1.GenerateResponse {
	out := &gatewayv1.GenerateResponse{Model: model, Provider: Name, StopReason: string(stop), Usage: usage(u)}
	if r, ok := stopReasons[stop]; ok {
		out.StopReason = r
	}
	p.cfg.Prices.Cost(model, out.Usage, false)
	var text strings.Builder
	for _, b := range blocks {
		switch x := b.(type) {
		case *types.ContentBlockMemberText:
			text.WriteString(x.Value)
			out.Content = append(out.Content, adapter.TextPart(x.Value))
		case *types.ContentBlockMemberToolUse:
			out.Content = append(out.Content, adapter.ToolUsePart(aws.ToString(x.Value.ToolUseId),
				aws.ToString(x.Value.Name), docStruct(x.Value.Input)))
		}
	}
	if req.GetOutputSchema() != nil && out.StopReason == "end_turn" {
		out.Structured = adapter.JSONStruct([]byte(text.String()))
	}
	return out
}

// usage converts Bedrock's token counts.
func usage(u *types.TokenUsage) *gatewayv1.Usage {
	if u == nil {
		return &gatewayv1.Usage{}
	}
	return &gatewayv1.Usage{InputTokens: aws.ToInt32(u.InputTokens), OutputTokens: aws.ToInt32(u.OutputTokens),
		CacheReadTokens: aws.ToInt32(u.CacheReadInputTokens), CacheWriteTokens: aws.ToInt32(u.CacheWriteInputTokens)}
}

// docStruct turns a document into a protobuf struct.
func docStruct(d document.Interface) *structpb.Struct {
	if d == nil {
		return &structpb.Struct{}
	}
	raw, err := d.MarshalSmithyDocument()
	if err != nil {
		return &structpb.Struct{}
	}
	if s := adapter.JSONStruct(raw); s != nil {
		return s
	}
	return &structpb.Struct{}
}
