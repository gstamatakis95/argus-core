// Streaming: the Messages API's server-sent events are folded into the same answer Generate returns, and text
// deltas and finished tool uses are passed on as they arrive.

package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/adapter"
)

// Stream answers a chat request as a stream of events. The last carries the whole answer.
func (p *Provider) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	body, betas := p.request(req, true)
	r, err := p.http.PostStream(context.WithValue(ctx, betaKey{}, betas), "/v1/messages", body)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	f := &folder{emit: emit}
	err = adapter.ReadSSE(r, f.event)
	if err == nil && !f.done {
		err = &llmgateway.Transient{Err: errors.New("the stream ended before message_stop")}
	}
	f.msg.Content = f.blocks
	resp := p.response(req, &f.msg)
	if err != nil {
		return adapter.BrokenStream(req, resp.GetUsage(), f.uncounted(), func(u *gatewayv1.Usage) {
			p.cfg.Prices.Cost(resp.GetModel(), u, true)
		}, err)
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
func (f *folder) event(ev adapter.Event) (bool, error) {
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
	use := &gatewayv1.ToolUse{Id: b.ID, Name: b.Name, Input: adapter.JSONStruct(b.Input)}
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
