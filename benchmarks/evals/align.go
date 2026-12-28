// The alignment matcher scored on the labelled set of the two demo
// domains, whose ontologies are what the heuristic agents learn from each synthetic corpus.

package evals

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// alignDomains are the demo domains of the labelled set, in a fixed order.
var alignDomains = []string{"saas_support", "insurance_claims"}

// demoOntology is the ontology discovery learns from every document of a domain's synthetic corpus.
func demoOntology(ctx context.Context, pe *pipeline.Env, domain string) (*registry.Ontology, error) {
	g, err := LoadGold(domain, "")
	if err != nil {
		return nil, err
	}
	return pipeline.DemoOntology(ctx, pe, g, extraction.NewHeuristic())
}

// AlignResult is the labelled-set evaluation.
type AlignResult struct {
	Embedder     string                   `json:"embedder"`
	MissingTerms []string                 `json:"missing_terms"`
	Domains      map[string]align.Metrics `json:"domains"`
	All          align.Metrics            `json:"all"`
	Gates        []align.Gate             `json:"gates"`
	Rows         []align.EvalRow          `json:"-"`
}

// RunAlign scores the matcher on both demo domains.
func RunAlign(ctx context.Context, pe *pipeline.Env, embedder string) (*AlignResult, error) {
	ix, err := align.GetIndex(embedder)
	if err != nil {
		return nil, err
	}
	reg, err := align.Vocabularies()
	if err != nil {
		return nil, err
	}
	out := &AlignResult{Embedder: ix.Embedder.Name, MissingTerms: align.CheckGold(reg),
		Domains: map[string]align.Metrics{}}
	if out.MissingTerms == nil {
		out.MissingTerms = []string{}
	}
	for _, dom := range alignDomains {
		o, err := demoOntology(ctx, pe, dom)
		if err != nil {
			return nil, err
		}
		rows := align.EvalSlots(o, dom, ix)
		out.Rows = append(out.Rows, rows...)
		out.Domains[dom] = align.EvalMetrics(rows)
	}
	out.All = align.EvalMetrics(out.Rows)
	out.Gates = align.Gates(out.All)
	return out, nil
}
