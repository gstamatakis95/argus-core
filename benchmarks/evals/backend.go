// What reads the documents of an evaluation: the rules, which cost nothing, or a model.

package evals

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gstamatakis95/argus-core/internal/extraction"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// ErrNoDatabase is returned when an evaluation needs Postgres and no URL was given.
var ErrNoDatabase = errors.New("this evaluation needs ARGUS_DATABASE_URL")

// ErrModelOff is returned when a model run was asked for and the settings turn model calls off.
var ErrModelOff = errors.New("the settings turn model calls for extraction off (ARGUS_LLM_OFF)")

// Rules makes the rules backend.
func Rules() extraction.Backend { return extraction.NewHeuristic() }

// ModelBackend is the model backend as the service configures it, over a generator, with a spend cap.
func ModelBackend(ctx context.Context, gen port.Generator, budget float64) (*extraction.Model, error) {
	s := &extraction.Service{Gen: gen}
	be, err := s.Backend(ctx, &extraction.RunParams{Backend: "model", BudgetUSD: budget}, "evals")
	if err != nil {
		return nil, err
	}
	m, ok := be.(*extraction.Model)
	if !ok {
		return nil, ErrModelOff
	}
	return m, nil
}

// Plain re-reads a result through JSON, so that it has the shapes of a decoded file.
func Plain(res any) (M, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var out M
	return out, json.Unmarshal(b, &out)
}
