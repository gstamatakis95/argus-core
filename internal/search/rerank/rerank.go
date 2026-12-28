// Package rerank holds core's rerankers (ports/rerank), each an algorithm of the reranker stage and chosen by name.
// The standard one compares words and needs no model, no network and no key. Those that need something, a model or a
// service, give way to it when that is not set up, so a search always works.
package rerank

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
)

// Input is what a reranker is built from. Gen is nil when no model may be called, Service when none is plugged in.
type Input struct {
	Gen     llmgateway.Generator
	Service port.Reranker
}

// Stage are the algorithms that put search results in order.
var Stage = algo.NewStage[Input, port.Reranker]("reranker", "words")

// init registers the rerankers.
func init() {
	algo.Register(Stage, "words", "Puts first what holds the rare words of the question, close together and in its "+
		"name. Calls no model.", defaultWords(), func(_ Input, p Words) (port.Reranker, error) { return p, nil })
	algo.Register(Stage, "none", "Keeps the order of the search methods.", struct{}{},
		func(Input, struct{}) (port.Reranker, error) { return None{}, nil })
	algo.Register(Stage, "diverse", "Puts results that say something new before repeats. Calls no model.",
		Diverse{Lambda: 0.7}, func(_ Input, p Diverse) (port.Reranker, error) { return p, nil })
	algo.Register(Stage, "near", "Puts first what is few links away from what the question names. Calls no model.",
		struct{}{}, func(Input, struct{}) (port.Reranker, error) { return Near{}, nil })
	algo.Register(Stage, "model", "Has a language model order the best results.", Model{Top: 20, Chars: 4000},
		func(in Input, p Model) (port.Reranker, error) {
			if in.Gen == nil {
				return defaultWords(), nil
			}
			p.gen = in.Gen
			return p, nil
		})
	algo.Register(Stage, "service", "Asks a reranking service, such as a cross-encoder you host.", Service{Top: 150},
		func(in Input, p Service) (port.Reranker, error) {
			if in.Service == nil {
				return defaultWords(), nil
			}
			p.to = in.Service
			return p, nil
		})
}

// None keeps the order of the search methods.
type None struct{}

// Info names it.
func (None) Info() port.Info { return port.Info{Name: "none"} }

// Rerank scores nothing, so every candidate stays where it is.
func (None) Rerank(context.Context, port.Request) ([]port.Score, error) { return nil, nil }

// Near divides the score of a candidate by its distance from what the question names. One without a path keeps a
// quarter of its score.
type Near struct{}

// Info names it.
func (Near) Info() port.Info { return port.Info{Name: "near"} }

// Rerank scores every candidate, unless none has a path.
func (Near) Rerank(_ context.Context, r port.Request) ([]port.Score, error) {
	out, reached := make([]port.Score, len(r.Candidates)), false
	for i, c := range r.Candidates {
		f := 0.25
		if c.Hops >= 0 {
			f, reached = 1/(1+float64(c.Hops)), true
		}
		out[i] = port.Score{ID: c.ID, Relevance: c.Score * f}
	}
	if !reached {
		return nil, nil
	}
	return out, nil
}
