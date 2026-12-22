// What a stream that broke off has cost. The provider bills it all the same, but most of them say how many tokens were
// used only at the end.

package adapter

import (
	"strings"
	"unicode/utf8"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
)

// Interrupted is the stop reason of the last event of a stream that broke off. The stream's error follows it.
const Interrupted = "interrupted"

// charsPerToken is how many characters a token has, roughly.
const charsPerToken = 4

// tokensOf estimates the tokens of a text.
func tokensOf(s string) int32 {
	return int32((utf8.RuneCountInString(s) + charsPerToken - 1) / charsPerToken)
}

// EmitInterrupted sends the usage of a stream that broke off as a final event, so that the gateway records what it
// cost. The event has no content, so nobody takes it for an answer. soFar has the usage the provider has reported,
// uncounted is generated text which that usage leaves out, and price fills in the cost. Tokens the provider has not
// reported are estimated. Nothing is sent when nothing had come yet. The caller may be the one that went away, so what
// emit answers does not matter.
func EmitInterrupted(req *gatewayv1.GenerateRequest, soFar *gatewayv1.GenerateResponse, uncounted string,
	price func(*gatewayv1.Usage), emit func(*gatewayv1.StreamEvent) error) {
	u := soFar.GetUsage()
	in := u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens()
	if in+u.GetOutputTokens() == 0 && uncounted == "" {
		return
	}
	if in == 0 {
		u.InputTokens = tokensOf(prompt(req))
	}
	u.OutputTokens = max(u.GetOutputTokens(), tokensOf(uncounted))
	price(u)
	_ = emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: &gatewayv1.GenerateResponse{
		Model: soFar.GetModel(), Provider: soFar.GetProvider(), StopReason: Interrupted, Usage: u}}})
}

// prompt is the text of a request: the system prompt and the text and tool results of its messages.
func prompt(req *gatewayv1.GenerateRequest) string {
	var b strings.Builder
	b.WriteString(req.GetSystem())
	for _, m := range req.GetMessages() {
		for _, part := range m.GetContent() {
			b.WriteString(part.GetText())
			b.WriteString(part.GetToolResult().GetContent())
		}
	}
	return b.String()
}
