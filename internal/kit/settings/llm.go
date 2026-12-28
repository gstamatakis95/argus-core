// The settings' hold on model calls: they feed each step's model choice into ports/llmgateway, they know whether any
// model is set up for a step, and a hook refuses any call to a step the effective settings turn off, so an LLM-free
// namespace never reaches a provider.

package settings

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// ErrLLMOff is returned for a model call the effective settings turn off. Callers fall back to rules.
var ErrLLMOff = errors.New("model calls are off for this namespace or request")

// serves is the installed answer to whether a model is set up for a step.
var serves atomic.Pointer[func(ctx context.Context, step string) bool]

// served tells whether a model is set up for a step. Without InstallLLM nothing is known against it.
func served(ctx context.Context, step string) bool {
	fn := serves.Load()
	return fn == nil || *fn == nil || (*fn)(ctx, step)
}

// InstallLLM makes ports/llmgateway read each step's model choice from the effective settings, and LLMOn ask can
// whether a model is set up for a step (nil: always).
func InstallLLM(can func(ctx context.Context, step string) bool) {
	serves.Store(&can)
	llmgateway.SetScopeModels(func(ctx context.Context, _ scope.Scope, step string) *commonv1.ModelSpec {
		m := Effective(ctx).GetLlm().GetModels()
		if m == nil {
			return nil
		}
		out := &commonv1.ModelSpec{}
		if step != llmgateway.EmbedStep {
			Merge(out, m.GetAll(), "", nil)
		}
		Merge(out, m.GetSteps()[step], "", nil)
		return out
	})
}

// Guard is the hook that refuses model calls the settings turn off.
type Guard struct{}

// Name names the hook.
func (Guard) Name() string { return "settings" }

// BeforeRequest refuses a call to a step that is off, and gives a call without its own budget the namespace's
// llm.budget_usd, which the budget hook after it enforces. It refuses every call while the stored settings are not
// known, since they may turn models off.
func (Guard) BeforeRequest(ctx context.Context, call *llmgateway.Call) error {
	step := call.Context.GetStep()
	st, _, err := Current().Resolve(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w (step %q): the settings cannot be read: %w", ErrLLMOff, step, err)
	}
	if !llmOn(st.GetLlm(), step) {
		return fmt.Errorf("%w (step %q)", ErrLLMOff, step)
	}
	if b := st.GetLlm().GetBudgetUsd(); b > 0 && call.Context.GetBudgetUsd() <= 0 {
		if call.Context == nil {
			call.Context = &gatewayv1.CallContext{}
		}
		call.Context.BudgetUsd = b
	}
	return nil
}
