// ConverseStream: events are folded into the same answer Converse gives, with text deltas and finished tool uses
// passed on as they arrive.

package bedrock

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
)

// Stream answers a chat request with ConverseStream.
func (p *Provider) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	c := p.converse(req)
	in := &bedrockruntime.ConverseStreamInput{ModelId: c.ModelId, Messages: c.Messages, System: c.System,
		InferenceConfig: c.InferenceConfig, ToolConfig: c.ToolConfig, OutputConfig: c.OutputConfig,
		AdditionalModelRequestFields: c.AdditionalModelRequestFields}
	out, err := p.client.ConverseStream(ctx, in)
	if err != nil {
		return classify(err)
	}
	st := out.GetStream()
	defer func() { _ = st.Close() }()
	f := &folder{emit: emit, tools: map[int32]*types.ToolUseBlock{}, inputs: map[int32]string{}}
	for ev := range st.Events() {
		if err := f.event(ev); err != nil {
			return err
		}
	}
	if err := st.Err(); err != nil {
		return classify(err)
	}
	resp := p.response(req, aws.ToString(c.ModelId), f.blocks, f.stop, f.usage)
	return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: resp}})
}

// folder builds the answer from the events of a stream.
type folder struct {
	emit   func(*gatewayv1.StreamEvent) error
	text   map[int32]int
	blocks []types.ContentBlock
	tools  map[int32]*types.ToolUseBlock
	inputs map[int32]string
	stop   types.StopReason
	usage  *types.TokenUsage
}

// event folds one event in.
func (f *folder) event(ev types.ConverseStreamOutput) error {
	switch e := ev.(type) {
	case *types.ConverseStreamOutputMemberContentBlockStart:
		if t, ok := e.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
			f.tools[aws.ToInt32(e.Value.ContentBlockIndex)] = &types.ToolUseBlock{ToolUseId: t.Value.ToolUseId,
				Name: t.Value.Name}
		}
	case *types.ConverseStreamOutputMemberContentBlockDelta:
		return f.delta(aws.ToInt32(e.Value.ContentBlockIndex), e.Value.Delta)
	case *types.ConverseStreamOutputMemberContentBlockStop:
		return f.close(aws.ToInt32(e.Value.ContentBlockIndex))
	case *types.ConverseStreamOutputMemberMessageStop:
		f.stop = e.Value.StopReason
	case *types.ConverseStreamOutputMemberMetadata:
		f.usage = e.Value.Usage
	}
	return nil
}

// delta adds to an open block and passes text on.
func (f *folder) delta(i int32, d types.ContentBlockDelta) error {
	switch x := d.(type) {
	case *types.ContentBlockDeltaMemberText:
		if f.text == nil {
			f.text = map[int32]int{}
		}
		if at, ok := f.text[i]; ok {
			b := f.blocks[at].(*types.ContentBlockMemberText)
			b.Value += x.Value
		} else {
			f.text[i] = len(f.blocks)
			f.blocks = append(f.blocks, &types.ContentBlockMemberText{Value: x.Value})
		}
		return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_TextDelta{TextDelta: x.Value}})
	case *types.ContentBlockDeltaMemberToolUse:
		f.inputs[i] += aws.ToString(x.Value.Input)
	}
	return nil
}

// close ends a block; a finished tool use is kept and passed on.
func (f *folder) close(i int32) error {
	t, ok := f.tools[i]
	if !ok {
		return nil
	}
	input := map[string]any{}
	if raw := f.inputs[i]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			return fmt.Errorf("bedrock: unreadable tool input: %w", err)
		}
	}
	t.Input = document.NewLazyDocument(input)
	f.blocks = append(f.blocks, &types.ContentBlockMemberToolUse{Value: *t})
	use := &gatewayv1.ToolUse{Id: aws.ToString(t.ToolUseId), Name: aws.ToString(t.Name), Input: adapter.MapStruct(
		input)}
	return f.emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_ToolUse{ToolUse: use}})
}
