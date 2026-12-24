// The prompts of all domains for the settings, which show people what a model is sent.

package core

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/ask"
	"github.com/gstamatakis95/argus-core/internal/kit/guidance"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// promptOf is the prompt of a step from the domain that does it.
func (d *Domains) promptOf(ctx context.Context, step string) (guidance.Prompt, error) {
	for _, of := range []func(context.Context, string) guidance.Prompt{ask.StepPrompt, knowledge.StepPrompt} {
		if p := of(ctx, step); p.System != "" {
			return p, nil
		}
	}
	return d.Extraction.Prompt(ctx, step)
}
