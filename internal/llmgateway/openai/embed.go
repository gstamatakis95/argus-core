// Embeddings and streaming for the OpenAI-compatible adapter.

package openai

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

// errNoChoice is returned for an answer without choices.
var errNoChoice = errors.New("openai: the answer has no choices")

// errCut is returned for a stream that ended before the answer was finished.
var errCut = errors.New("openai: the stream ended before the answer was finished")

// Embed turns texts into vectors with the embeddings endpoint.
func (p *Provider) Embed(ctx context.Context, req *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	model := adapter.EmbedModel(req.GetModel().GetModel(), p.cfg.EmbedModel, p.cfg.Models)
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
	p.cfg.Prices.Cost(out.Model, u, false)
	return &gatewayv1.EmbedResponse{Vectors: vecs, Model: out.Model, Provider: p.cfg.Name, Usage: u}, nil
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
func (p *Provider) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	r, err := p.http.PostStream(ctx, "/chat/completions", p.request(req, true))
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	acc := &accumulator{emit: emit}
	err = adapter.ReadSSE(r, acc.event)
	if err == nil && !acc.done && acc.finish == "" {
		err = &llmgateway.Transient{Err: errCut}
	}
	resp := p.response(req, acc.model, acc.text, acc.calls, acc.finish, acc.usage)
	if err == nil {
		err = emitToolUses(resp, emit)
	}
	if err != nil {
		return adapter.BrokenStream(req, resp.GetUsage(), acc.uncounted(), func(u *gatewayv1.Usage) {
			p.cfg.Prices.Cost(resp.GetModel(), u, false)
		}, err)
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
func (a *accumulator) event(ev adapter.Event) (bool, error) {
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
