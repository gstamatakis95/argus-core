// What a stream that broke off has cost. The provider bills it all the same, but most of them say how many tokens were
// used only at the end. A provider that knows more than its caller puts it on the error, and the rest is estimated.

package llmgateway

import (
	"strings"
	"unicode/utf8"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// BrokenStream is the error of a stream that broke off after the provider had started to work, with what it used by
// then. A Streamer returns it so that the spend is recorded. It never sends a done event for such a stream, which
// would look like an answer. Any other call that was paid but gave no answer to use returns it too.
type BrokenStream struct {
	Err   error
	Usage *gatewayv1.Usage
}

// Error describes the cause.
func (b *BrokenStream) Error() string { return b.Err.Error() }

// Unwrap returns the cause.
func (b *BrokenStream) Unwrap() error { return b.Err }

// charsPerToken is how many characters a token has, roughly.
const charsPerToken = 4

// EstimateTokens says roughly how many tokens a text has.
func EstimateTokens(s string) int32 {
	return tokensIn(utf8.RuneCountInString(s))
}

// tokensIn says roughly how many tokens a number of characters has.
func tokensIn(chars int) int32 {
	return int32((chars + charsPerToken - 1) / charsPerToken)
}

// EstimatePrompt says roughly how many tokens the prompt of a request has: the system prompt and the text and tool
// results of its messages.
func EstimatePrompt(req *gatewayv1.GenerateRequest) int32 {
	var b strings.Builder
	b.WriteString(req.GetSystem())
	for _, m := range req.GetMessages() {
		for _, part := range m.GetContent() {
			b.WriteString(part.GetText())
			b.WriteString(part.GetToolResult().GetContent())
		}
	}
	return EstimateTokens(b.String())
}
