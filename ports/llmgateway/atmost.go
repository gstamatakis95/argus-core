// The most a call can cost, worked out before it is made. The budget sets this much aside, so the figure errs on the
// high side: it counts more tokens than a text is likely to have, and an answer as long as the call allows.

package llmgateway

import (
	"math"

	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

const (
	// answerTokens is how long an answer may get when neither the request nor its model sets a limit.
	answerTokens = 4096
	// imageTokens is more than any provider counts for one image.
	imageTokens = 5000
	// hiddenTokens is what a provider adds to a prompt with tools or an output schema.
	hiddenTokens = 1000
	// turnTokens is what marks the start and end of one message, text or option.
	turnTokens = 10
)

// AtMost is the most the call can cost in USD. It is 0 when the price of its model is not known.
func (c *Call) AtMost() float64 {
	in, out := promptAtMost(c.Request), 0
	if c.Capability != gatewayv1.Capability_CAPABILITY_EMBED {
		out = answerAtMost(c.Request)
	}
	u := &gatewayv1.Usage{OutputTokens: tokens32(out)}
	if c.Capability == gatewayv1.Capability_CAPABILITY_EMBED {
		u.InputTokens = tokens32(in)
	} else {
		u.CacheWriteTokens = tokens32(in)
	}
	c.priced(u)
	return u.GetCostUsd()
}

// priced fills in the cost of a usage at the price of the model the request names now. A hook may have changed it.
func (c *Call) priced(u *gatewayv1.Usage) {
	if c.price == nil {
		return
	}
	model := c.Model
	if m := specOf(c.Request).GetModel(); m != "" {
		model = m
	}
	c.price(model, u)
}

// specOf returns the model settings any request carries.
func specOf(req proto.Message) *commonv1.ModelSpec {
	if r, ok := req.(interface{ GetModel() *commonv1.ModelSpec }); ok {
		return r.GetModel()
	}
	return nil
}

// tokens32 fits a count into a usage.
func tokens32(n int) int32 {
	return int32(min(n, math.MaxInt32))
}

// answerAtMost is the longest answer a request allows, in tokens.
func answerAtMost(req proto.Message) int {
	if g, ok := req.(*gatewayv1.GenerateRequest); ok && g.GetMaxTokens() > 0 {
		return int(g.GetMaxTokens())
	}
	if n := specOf(req).GetMaxTokens(); n > 0 {
		return int(n)
	}
	return answerTokens
}

// promptAtMost is more tokens than the prompt of a request is likely to have.
func promptAtMost(req proto.Message) int {
	switch r := req.(type) {
	case *gatewayv1.GenerateRequest:
		return chatAtMost(r)
	case *gatewayv1.EmbedRequest:
		n := 0
		for _, t := range r.GetTexts() {
			n += textAtMost(t)
		}
		return n
	case *gatewayv1.DecideRequest:
		n := hiddenTokens + textAtMost(r.GetQuestion()) + textAtMost(r.GetInput())
		for _, o := range r.GetOptions() {
			n += 2*textAtMost(o) + textAtMost(r.GetOptionsHelp()[o])
		}
		return n
	}
	return 0
}

// chatAtMost counts the system prompt, the messages, the tools and the output schema of a chat request.
func chatAtMost(r *gatewayv1.GenerateRequest) int {
	n := textAtMost(r.GetSystem())
	for _, m := range r.GetMessages() {
		n += turnTokens
		for _, part := range m.GetContent() {
			n += partAtMost(part)
		}
	}
	if r.GetOutputSchema() != nil || len(r.GetTools()) > 0 {
		n += hiddenTokens + proto.Size(r.GetOutputSchema())
	}
	for _, t := range r.GetTools() {
		n += proto.Size(t)
	}
	return n
}

// partAtMost counts one part of a message.
func partAtMost(part *gatewayv1.ContentPart) int {
	switch x := part.GetPart().(type) {
	case *gatewayv1.ContentPart_Text:
		return textAtMost(x.Text)
	case *gatewayv1.ContentPart_ToolUse:
		return turnTokens + proto.Size(x.ToolUse)
	case *gatewayv1.ContentPart_ToolResult:
		return textAtMost(x.ToolResult.GetToolUseId()) + textAtMost(x.ToolResult.GetContent())
	case *gatewayv1.ContentPart_ImagePng:
		return imageTokens
	}
	return 0
}

// textAtMost counts a token for every two ASCII characters and one for every byte of the others, about twice what
// English text has and as many as other scripts can have.
func textAtMost(s string) int {
	ascii := 0
	for i := range len(s) {
		if s[i] < 0x80 {
			ascii++
		}
	}
	return turnTokens + (ascii+1)/2 + len(s) - ascii
}
