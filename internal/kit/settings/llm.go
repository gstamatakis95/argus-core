// The settings' hold on model calls: they feed each step's model choice into ports/llm, and a hook refuses any
// call to a step the effective settings turn off, so an LLM-free namespace never reaches a provider.

package settings

import (
	"context"
	"errors"
	"fmt"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// ErrLLMOff is returned for a model call the effective settings turn off; callers fall back to rules.
var ErrLLMOff = errors.New("model calls are off for this namespace or request")

// InstallLLM makes ports/llm read each step's model choice from the effective settings.
func InstallLLM() {
	llmgateway.SetScopeModels(func(ctx context.Context, _ scope.Scope, step string) *commonv1.ModelSpec {
		m := Effective(ctx).GetLlm().GetModels()
		if m == nil {
			return nil
		}
		out := &commonv1.ModelSpec{}
		Merge(out, m.GetAll(), "", nil)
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
