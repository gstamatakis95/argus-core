// Hooks every binary installs: telemetry for each call, and retries with backoff for errors a provider marks as
// transient. The third, the budget cap, is in budget.go.

package llmgateway

import (
	"context"
	"errors"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Telemetry reports every call to the telemetry port.
type Telemetry struct{}

// Name names the hook.
func (Telemetry) Name() string { return "telemetry" }

// AfterResponse records a successful call. OnError records the others.
func (Telemetry) AfterResponse(ctx context.Context, call *Call) error {
	telemetry.Call(ctx, record(call, "ok"))
	return nil
}

// OnError records a failed call and leaves the decision to other hooks.
func (Telemetry) OnError(ctx context.Context, call *Call) (Decision, time.Duration) {
	telemetry.Call(ctx, record(call, "error"))
	return Fail, 0
}

// record turns a call into a telemetry record.
func record(call *Call, outcome string) telemetry.LLMCall {
	u, op := call.Usage, ""
	if call.Capability == gatewayv1.Capability_CAPABILITY_EMBED {
		op = telemetry.Embed
	}
	return telemetry.LLMCall{Operation: op, Step: call.Context.GetStep(), Model: call.Model, Provider: call.Provider,
		LatencyS: time.Since(call.Started).Seconds(), Outcome: outcome, InputTokens: int(u.GetInputTokens()),
		CacheReadTokens: int(u.GetCacheReadTokens()), CacheWriteTokens: int(u.GetCacheWriteTokens()),
		OutputTokens: int(u.GetOutputTokens()), CostUSD: u.GetCostUsd(), Tenant: call.Context.GetScope().GetTenant()}
}

// Transient marks an error worth retrying (rate limits, overload, timeouts). Limited says that the provider refused the
// call because it gets too many, so others would be refused as well. Lost says that the provider got the request and no
// answer came back. It may have done the work, so the call is recorded at the price of its prompt.
type Transient struct {
	Err        error
	RetryAfter time.Duration
	Limited    bool
	Lost       bool
}

// Error describes the error.
func (t *Transient) Error() string { return "transient: " + t.Err.Error() }

// Unwrap returns the cause.
func (t *Transient) Unwrap() error { return t.Err }

// lost tells whether an error is a call that the provider got and did not answer.
func lost(err error) bool {
	var t *Transient
	return errors.As(err, &t) && t.Lost
}

// lostTries is how often a call is made when its answer gets lost, since each time may be paid.
const lostTries = 2

// Backoff retries transient errors with exponential backoff, then falls back to the next provider.
type Backoff struct {
	Base time.Duration
	Max  int
}

// Name names the hook.
func (Backoff) Name() string { return "retry" }

// OnError retries a transient error after base * 2^(attempt-1), or later when the provider asked for a longer wait. One
// that asks for a second each time would otherwise use up every attempt within a few seconds. A call whose answer got
// lost is tried once more at most.
func (r Backoff) OnError(_ context.Context, call *Call) (Decision, time.Duration) {
	var t *Transient
	if !errors.As(call.Err, &t) {
		return Fail, 0
	}
	most := max(1, r.Max)
	if t.Lost {
		most = min(most, lostTries)
	}
	if call.Attempt >= most {
		return Fallback, 0
	}
	return Retry, max(t.RetryAfter, r.Base<<(call.Attempt-1))
}
