// Hooks every binary installs: telemetry for each call, retries with backoff for errors a provider marks as
// transient, and a budget cap kept in a ledger.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/ports/telemetry"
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
	u := call.Usage
	return telemetry.LLMCall{Step: call.Context.GetStep(), Model: call.Model, Provider: call.Provider,
		LatencyS: time.Since(call.Started).Seconds(), Outcome: outcome, InputTokens: int(u.GetInputTokens()),
		CacheReadTokens: int(u.GetCacheReadTokens()), CacheWriteTokens: int(u.GetCacheWriteTokens()),
		OutputTokens: int(u.GetOutputTokens()), CostUSD: u.GetCostUsd(), Tenant: call.Context.GetScope().GetTenant()}
}

// Transient marks an error worth retrying (rate limits, overload, timeouts).
type Transient struct {
	Err        error
	RetryAfter time.Duration
}

// Error describes the error.
func (t *Transient) Error() string { return "transient: " + t.Err.Error() }

// Unwrap returns the cause.
func (t *Transient) Unwrap() error { return t.Err }

// Backoff retries transient errors with exponential backoff, then falls back to the next provider.
type Backoff struct {
	Base time.Duration
	Max  int
}

// Name names the hook.
func (Backoff) Name() string { return "retry" }

// OnError retries a transient error, waiting what the provider asked for or base * 2^(attempt-1).
func (r Backoff) OnError(_ context.Context, call *Call) (Decision, time.Duration) {
	var t *Transient
	if !errors.As(call.Err, &t) {
		return Fail, 0
	}
	if call.Attempt >= max(1, r.Max) {
		return Fallback, 0
	}
	if t.RetryAfter > 0 {
		return Retry, t.RetryAfter
	}
	return Retry, r.Base << (call.Attempt - 1)
}

// Ledger keeps model spend per run.
type Ledger interface {
	Spent(ctx context.Context, runID string) (float64, error)
	Add(ctx context.Context, call *Call) error
}

// ErrBudget is returned when a call would go over the run's budget.
var ErrBudget = errors.New("llm: the budget cap is reached")

// Budget refuses calls once a run has spent its cap, and adds the cost of every answer and of every broken
// stream to the ledger.
type Budget struct {
	Ledger     Ledger
	DefaultCap float64
}

// Name names the hook.
func (Budget) Name() string { return "budget" }

// BeforeRequest refuses a call when the run's spend has reached the cap.
func (b Budget) BeforeRequest(ctx context.Context, call *Call) error {
	limit := call.Context.GetBudgetUsd()
	if limit <= 0 {
		limit = b.DefaultCap
	}
	if limit <= 0 {
		return nil
	}
	spent, err := b.Ledger.Spent(ctx, call.Context.GetRunId())
	if err != nil {
		return err
	}
	if spent >= limit {
		telemetry.Count("argus.llm.budget_exceeded", 1, map[string]string{"step": call.Context.GetStep()})
		return fmt.Errorf("%w: spent $%.2f of $%.2f", ErrBudget, spent, limit)
	}
	return nil
}

// AfterResponse adds the call's cost to the ledger.
func (b Budget) AfterResponse(ctx context.Context, call *Call) error {
	return b.Ledger.Add(ctx, call)
}

// AfterBrokenStream adds what a stream had cost when it broke off.
func (b Budget) AfterBrokenStream(ctx context.Context, call *Call) error {
	return b.Ledger.Add(ctx, call)
}

// MemoryLedger is a ledger in memory, for tests and one-off runs.
type MemoryLedger struct {
	mu     sync.Mutex
	byRun  map[string]float64
	byStep map[string]float64
}

// Spent returns a run's spend.
func (m *MemoryLedger) Spent(_ context.Context, runID string) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byRun[runID], nil
}

// Add records a call's cost.
func (m *MemoryLedger) Add(_ context.Context, call *Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byRun == nil {
		m.byRun, m.byStep = map[string]float64{}, map[string]float64{}
	}
	cost := call.Usage.GetCostUsd()
	m.byRun[call.Context.GetRunId()] += cost
	m.byStep[call.Context.GetStep()] += cost
	return nil
}

// Totals returns the spend by step.
func (m *MemoryLedger) Totals() *gatewayv1.SpendResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &gatewayv1.SpendResponse{ByStep: map[string]float64{}}
	for k, v := range m.byStep {
		out.ByStep[k] = v
		out.TotalUsd += v
	}
	return out
}
