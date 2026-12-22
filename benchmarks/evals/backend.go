// The backends the evaluation commands run with: the rules, which cost nothing, or a model through the LLM domain.

package evals

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/llmgateway"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// errModelOff is returned when a model run was asked for and the settings turn model calls off.
var errModelOff = errors.New("the settings turn model calls for extraction off (ARGUS_LLM_OFF)")

// backendFlags are the flags that choose what reads the documents.
type backendFlags struct {
	name   *string
	budget *float64
}

// addBackendFlags adds --backend and --budget-usd to a command.
func addBackendFlags(fs *flag.FlagSet, def string) backendFlags {
	return backendFlags{
		name: fs.String("backend", def, "heuristic (rules, no model call) | model (costs money)"),
		budget: fs.Float64("budget-usd", 0,
			"stop a model run once it has spent this much; 0 takes ARGUS_BUDGET_USD"),
	}
}

// factory makes a fresh backend per run. Runs with a model share the answers to equal prompts and count their usage
// apart.
func (f backendFlags) factory(ctx context.Context, env Env) (pipeline.BackendFactory, error) {
	switch *f.name {
	case "heuristic":
		return rules, nil
	case "model", "llm", "claude":
	default:
		return nil, fmt.Errorf("unknown backend %q: heuristic or model", *f.name)
	}
	m, err := modelBackend(ctx, env.Gen, *f.budget)
	if err != nil {
		return nil, err
	}
	return func() extraction.Backend { return m.Again("") }, nil
}

// rules makes the heuristic backend.
func rules() extraction.Backend { return extraction.NewHeuristic() }

// modelBackend is the model backend as the service configures it; a nil generator takes the configured providers.
func modelBackend(ctx context.Context, gen port.Generator, budget float64) (*extraction.Model, error) {
	if gen == nil {
		d, err := llmgateway.Build(ctx, llmgateway.Options{})
		if err != nil {
			return nil, err
		}
		gen = d.Gateway
	}
	s := &extraction.Service{Gen: gen}
	m, ok := s.Backend(ctx, &extraction.RunParams{Backend: "model", BudgetUSD: budget}, "evals").(*extraction.Model)
	if !ok {
		return nil, errModelOff
	}
	return m, nil
}
