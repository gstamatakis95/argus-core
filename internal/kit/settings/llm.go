// The settings' hold on model calls: they feed each step's model choice into ports/llm, and a hook refuses any
// call to a step the effective settings turn off, so an LLM-free namespace never reaches a provider.

package settings

import (
	"context"
	"errors"
	"fmt"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/ports/llm"
)

// ErrLLMOff is returned for a model call the effective settings turn off; callers fall back to rules.
var ErrLLMOff = errors.New("model calls are off for this namespace or request")

// InstallLLM makes ports/llm read each step's model choice from the effective settings.
func InstallLLM() {
	llm.SetScopeModels(func(ctx context.Context, _ scope.Scope, step string) *commonv1.ModelSpec {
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

// BeforeRequest refuses a call to a step that is off.
func (Guard) BeforeRequest(ctx context.Context, call *llm.Call) error {
	step := call.Context.GetStep()
	if !LLMOn(ctx, step) {
		return fmt.Errorf("%w (step %q)", ErrLLMOff, step)
	}
	return nil
}
