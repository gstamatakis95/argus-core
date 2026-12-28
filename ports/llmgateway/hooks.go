// The hook chain. A hook implements any of the hook interfaces, the service calls them in registration order.

package llmgateway

import (
	"cmp"
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// Call is one model call as the hooks see it.
type Call struct {
	Capability gatewayv1.Capability
	Context    *gatewayv1.CallContext
	Model      string
	Provider   string
	Request    proto.Message
	Response   proto.Message
	Usage      *gatewayv1.Usage
	Started    time.Time
	Attempt    int
	Err        error
	// Hold names what the ledger has set aside for this attempt, empty when it set nothing aside.
	Hold string
	// Turn is the turn that the limits gave this attempt, nil when it needed none.
	Turn *Turn
	// More says that the route has another provider after this one.
	More bool

	price PriceFunc
	named func(gatewayv1.Capability, string) string
	until time.Time
}

// ModelID is the name under which the provider knows the model of the call.
func (c *Call) ModelID() string {
	model := cmp.Or(specOf(c.Request).GetModel(), c.Model)
	if c.named == nil {
		return model
	}
	return c.named(c.Capability, model)
}

// Hook is anything in the chain, it implements one or more of the interfaces below.
type Hook interface {
	Name() string
}

// BeforeRequest runs before the provider is called. It may change call.Request, or set call.Response to answer
// without calling the provider. An error refuses the call (a budget cap, a policy).
type BeforeRequest interface {
	BeforeRequest(ctx context.Context, call *Call) error
}

// AfterResponse runs after a successful answer.
type AfterResponse interface {
	AfterResponse(ctx context.Context, call *Call) error
}

// AfterAttempt runs once at the end of every attempt that got as far as BeforeRequest, whether it was answered, refused
// by a hook or failed, and before a failed one is tried again. The call has its usage when it cost something, and its
// error when it failed. The context has not ended, also when the caller's has. An error fails the call.
type AfterAttempt interface {
	AfterAttempt(ctx context.Context, call *Call) error
}

// AfterBrokenStream runs after a stream that broke off once the provider had started to work, which costs money too.
// The call has its error and no response, and its usage as far as it is known, with an estimate for the rest. OnError
// runs after it, as for every failure.
type AfterBrokenStream interface {
	AfterBrokenStream(ctx context.Context, call *Call) error
}

// OnToolCall runs for each tool use in an answer. An error refuses the tool use, and the call fails.
type OnToolCall interface {
	OnToolCall(ctx context.Context, call *Call, use *gatewayv1.ToolUse) error
}

// Decision is what an error hook wants done after a failure.
type Decision int

const (
	// Fail returns the error to the caller.
	Fail Decision = iota
	// Retry calls the same provider again after the wait.
	Retry
	// Fallback moves on to the next provider of the route.
	Fallback
	// Again calls the same provider again and does not count the attempt. The hook that asks for it has to refuse the
	// call at some point, before the provider is asked.
	Again
)

// OnError runs after a failure and says what to do next, and how long to wait first.
type OnError interface {
	OnError(ctx context.Context, call *Call) (Decision, time.Duration)
}
